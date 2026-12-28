// Package pgdoc keeps nx-baas's player state in Postgres: one row per
// document plus small per-user presence patches, saved where the JSON file used to
// be written. Owner rule 2026-11-03: Postgres is the store so one database backup
// covers everything.
//
// Default is set once by main (NX_BAAS_DATABASE_URL is required there). While it is
// nil the helpers fall back to the old atomic file write, which is how unit tests
// that only need a temp directory keep running.
//
// On the first read of a key the DB does not have yet, the legacy file (when it
// exists) is imported. The file is never changed or removed.
package pgdoc

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type DB struct{ pool *pgxpool.Pool }

// Default is the process-wide store; nil means file mode.
var Default *DB

const schema = `CREATE TABLE IF NOT EXISTS nxbaas_docs (
  key        text PRIMARY KEY,
  doc        jsonb NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS nxbaas_presence (
  document text NOT NULL REFERENCES nxbaas_docs(key) ON DELETE CASCADE,
  user_id text NOT NULL,
  base_version timestamptz NOT NULL,
  patch jsonb NOT NULL,
  PRIMARY KEY(document,user_id)
);
CREATE TABLE IF NOT EXISTS nxbaas_blobs (
  key        text PRIMARY KEY,
  owner_id   text NOT NULL DEFAULT '',
  data       bytea NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS nxbaas_blobs_owner_idx ON nxbaas_blobs (owner_id) WHERE owner_id <> ''`

// Open connects (small pool) and creates the table.
func Open(ctx context.Context, url string) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	cfg.MaxConns = 3
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := pool.Exec(c, schema); err != nil {
		pool.Close()
		return nil, fmt.Errorf("create schema: %w", err)
	}
	return &DB{pool: pool}, nil
}

func (d *DB) Close() { d.pool.Close() }

func (d *DB) get(key string) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var b []byte
	err := d.pool.QueryRow(ctx, `SELECT CASE WHEN patches IS NULL THEN doc ELSE
            jsonb_set(doc,'{users}',(doc->'users') || patches) END::text
        FROM nxbaas_docs d LEFT JOIN LATERAL (
          -- Expand the large, compressed users object once. Looking up
          -- doc->'users' per patch repeatedly decompresses the whole store.
          WITH current_patches AS MATERIALIZED (
            SELECT user_id,patch FROM nxbaas_presence
            WHERE document=d.key AND base_version=d.updated_at
          )
          SELECT jsonb_object_agg(u.key,u.value || p.patch) AS patches
          FROM jsonb_each(CASE WHEN EXISTS (SELECT FROM current_patches)
                              AND jsonb_typeof(doc->'users')='object'
                              THEN doc->'users' END) u
          JOIN current_patches p ON p.user_id=u.key
        ) p ON true WHERE d.key=$1`, key).Scan(&b)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return b, true, nil
}

func (d *DB) put(key string, b []byte, overwrite bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	q := `INSERT INTO nxbaas_docs(key,doc) VALUES($1,$2::jsonb) ON CONFLICT (key) DO NOTHING`
	if overwrite {
		// Full snapshots include all current presence. Discard old patches even
		// when the new snapshot equals the base (e.g. a reverted change).
		q = `WITH cleared AS (DELETE FROM nxbaas_presence WHERE document=$1)
             INSERT INTO nxbaas_docs(key,doc) VALUES($1,$2::jsonb)
             ON CONFLICT (key) DO UPDATE SET doc=EXCLUDED.doc, updated_at=now()
             WHERE nxbaas_docs.doc IS DISTINCT FROM EXCLUDED.doc`
	}
	_, err := d.pool.Exec(ctx, q, key, string(b))
	return err
}

// Key names the document for a legacy file path.
func Key(path string) string { return filepath.Base(path) }

// Read returns the stored document for the file at path. In DB mode a missing row is
// filled from the legacy file (idempotent, the file stays). ok is false when neither
// exists. A database error is fatal in DB mode: starting empty would overwrite state.
func Read(path string) (b []byte, ok bool) {
	if Default == nil {
		b, err := os.ReadFile(path)
		return b, err == nil
	}
	key := Key(path)
	b, ok, err := Default.get(key)
	if err != nil {
		log.Fatalf("[nx-baas] postgres read %s: %v", key, err)
	}
	if ok {
		return b, true
	}
	fb, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	if err := Default.put(key, fb, false); err != nil {
		log.Fatalf("[nx-baas] postgres import %s: %v", key, err)
	}
	b, ok, err = Default.get(key)
	if err != nil || !ok {
		log.Fatalf("[nx-baas] postgres import %s: not readable back: %v", key, err)
	}
	log.Printf("[nx-baas] imported %s into postgres (%d bytes; file kept)", key, len(fb))
	return b, true
}

// Write stores the document: a transactional upsert in DB mode, the old atomic file
// write otherwise.
func Write(path string, b []byte) error {
	if Default == nil {
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, b, 0o600); err != nil {
			return err
		}
		return os.Rename(tmp, path)
	}
	return Default.put(Key(path), b, true)
}

// WritePresence stores only volatile fields. Store.Mu serializes these writes
// with full snapshots. A legacy writer changes updated_at, invalidating patches.
func WritePresence(path, userID string, patch []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tag, err := Default.pool.Exec(ctx, `INSERT INTO nxbaas_presence(document,user_id,base_version,patch)
 SELECT key,$2,updated_at,$3::jsonb FROM nxbaas_docs WHERE key=$1
 ON CONFLICT(document,user_id) DO UPDATE SET base_version=EXCLUDED.base_version,patch=EXCLUDED.patch`,
		Key(path), userID, string(patch))
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("presence snapshot missing")
	}
	return err
}

// PutBlob stores a binary object in Postgres (nxbaas_blobs). Caller must check Default != nil.
func PutBlob(key, ownerID string, data []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, err := Default.pool.Exec(ctx, `INSERT INTO nxbaas_blobs(key,owner_id,data,updated_at)
 VALUES($1,$2,$3,now())
 ON CONFLICT(key) DO UPDATE SET owner_id=EXCLUDED.owner_id,data=EXCLUDED.data,updated_at=now()`,
		key, ownerID, data)
	return err
}

// GetBlob reads a binary object from Postgres (nxbaas_blobs). Returns (nil, false, nil) when missing.
func GetBlob(key string) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var data []byte
	err := Default.pool.QueryRow(ctx, `SELECT data FROM nxbaas_blobs WHERE key=$1`, key).Scan(&data)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return data, true, nil
}

// DeleteBlob removes a single binary object from Postgres (nxbaas_blobs).
func DeleteBlob(key string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err := Default.pool.Exec(ctx, `DELETE FROM nxbaas_blobs WHERE key=$1`, key)
	return err
}

// RenameBlob moves a binary object from oldKey to newKey within Postgres, replacing newKey if present.
// Returns (false, nil) when oldKey does not exist.
func RenameBlob(oldKey, newKey, ownerID string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := Default.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `DELETE FROM nxbaas_blobs WHERE key=$1`, newKey); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `UPDATE nxbaas_blobs SET key=$2, owner_id=$3, updated_at=now() WHERE key=$1`, oldKey, newKey, ownerID)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// DeleteBlobsByOwner removes every binary object owned by ownerID and returns the count deleted.
func DeleteBlobsByOwner(ownerID string) (int64, error) {
	if ownerID == "" {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tag, err := Default.pool.Exec(ctx, `DELETE FROM nxbaas_blobs WHERE owner_id=$1`, ownerID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
