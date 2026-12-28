package pgdoc

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Needs a Postgres: NX_BAAS_TEST_DATABASE_URL. Skipped without it.
func TestRestartSeesState(t *testing.T) {
	url := os.Getenv("NX_BAAS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("NX_BAAS_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	db, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	Default = db
	defer func() { Default = nil }()
	db.pool.Exec(ctx, `DELETE FROM nxbaas_docs WHERE key IN ('t-a.json','t-b.json')`)

	dir := t.TempDir()
	legacy := filepath.Join(dir, "t-a.json")
	os.WriteFile(legacy, []byte(`{"n":1}`), 0o600)
	b, ok := Read(legacy) // imports the file
	if !ok || string(b) != `{"n": 1}` {
		t.Fatalf("import: %q %v", b, ok)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatal("legacy file must stay")
	}
	os.WriteFile(legacy, []byte(`{"n":2}`), 0o600) // file changes are ignored once imported
	if b, _ := Read(legacy); string(b) != `{"n": 1}` {
		t.Fatalf("second read: %q", b)
	}
	p := filepath.Join(dir, "t-b.json")
	if _, ok := Read(p); ok {
		t.Fatal("missing doc must not exist")
	}
	if err := Write(p, []byte(`{"x":[1,2]}`)); err != nil {
		t.Fatal(err)
	}
	// a new instance on the same DB sees it
	db2, _ := Open(ctx, url)
	defer db2.Close()
	Default = db2
	if b, ok := Read(p); !ok || string(b) != `{"x": [1, 2]}` {
		t.Fatalf("restart: %q %v", b, ok)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("DB mode must not write the file")
	}
}

func TestPresenceSnapshot(t *testing.T) {
	url := os.Getenv("NX_BAAS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := context.Background()
	d, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	Default = d
	defer func() { Default = nil }()
	const k = "test-presence.json"
	defer d.pool.Exec(ctx, "DELETE FROM nxbaas_docs WHERE key=$1", k)
	base := []byte(`{"users":{"a":{"label":"keep","updatedAt":1},"b":{"updatedAt":7}}}`)
	if err := d.put(k, base, true); err != nil {
		t.Fatal(err)
	}
	version := func() string {
		var v string
		if err := d.pool.QueryRow(ctx, "SELECT xmin::text FROM nxbaas_docs WHERE key=$1", k).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	old := version()
	for _, id := range []string{"a", "gone"} {
		if err := WritePresence(k, id, []byte(`{"updatedAt":2}`)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		got, ok, err := d.get(k)
		var same bool
		if err != nil || !ok {
			t.Fatalf("read: %v %v", ok, err)
		}
		if err = d.pool.QueryRow(ctx, "SELECT $1::jsonb=$2::jsonb", string(got), want).Scan(&same); err != nil || !same {
			t.Fatalf("got %s, err %v", got, err)
		}
	}
	check(`{"users":{"a":{"label":"keep","updatedAt":2},"b":{"updatedAt":7}}}`)
	if err := d.put(k, base, true); err != nil {
		t.Fatal(err)
	}
	check(string(base))
	if version() != old {
		t.Fatal("heartbeat or unchanged save rewrote the snapshot")
	}
	if err := WritePresence(k, "a", []byte(`{"updatedAt":3}`)); err != nil {
		t.Fatal(err)
	}
	if err := d.put(k, []byte(`{"users":{}}`), true); err != nil {
		t.Fatal(err)
	}
	check(`{"users":{}}`)
	var n int
	if err := d.pool.QueryRow(ctx, "SELECT count(*) FROM nxbaas_presence WHERE document=$1", k).Scan(&n); err != nil || n != 0 {
		t.Fatalf("retained patches: %d %v", n, err)
	}
}

func TestRestartManyPresencePatches(t *testing.T) {
	url := os.Getenv("NX_BAAS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := context.Background()
	d, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	const k = "test-many-presence.json"
	defer d.pool.Exec(ctx, "DELETE FROM nxbaas_docs WHERE key=$1", k)
	_, err = d.pool.Exec(ctx, `INSERT INTO nxbaas_docs(key,doc)
 SELECT $1,jsonb_build_object('label','kept','users',jsonb_object_agg(i::text,
 jsonb_build_object('id',i,'info',repeat(md5(i::text),64))))
 FROM generate_series(1,3000) i`, k)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.pool.Exec(ctx, `INSERT INTO nxbaas_presence(document,user_id,base_version,patch)
 SELECT key,i::text,updated_at,jsonb_build_object('seq',i)
 FROM nxbaas_docs CROSS JOIN generate_series(0,167) i WHERE key=$1`, k)
	if err != nil {
		t.Fatal(err)
	}
	b, ok, err := d.get(k)
	if err != nil || !ok {
		t.Fatalf("restart read %v: %v", ok, err)
	}
	var valid bool
	err = d.pool.QueryRow(ctx, `SELECT count(*)=3000 AND count(value->'seq')=167 AND
 bool_and(value->>'id'=key AND value->>'info'=repeat(md5(key),64) AND
 CASE WHEN key::int<=167 THEN value->>'seq'=key ELSE NOT value ? 'seq' END)
 AND $1::jsonb->>'label'='kept' FROM jsonb_each($1::jsonb->'users')`, string(b)).Scan(&valid)
	if err != nil || !valid {
		t.Fatalf("presence merge failed: %v", err)
	}
}
