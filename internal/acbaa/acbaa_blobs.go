package acbaa

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"nx-baas/internal/pgdoc"
	"nx-baas/redact"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// maxAcbaaAPIBody covers POST /api/v1/resorts, which bundles body, meta,
	// image1, image2, web_image1 and web_image2 inside a single msgpack body.
	maxAcbaaAPIBody = 16 << 20
	// maxAcbaaResourceBody covers PUT /resources/dreams/upload/<token> chunks
	// uploaded by nn::ens::detail::common::task::TaskUploadFile.
	maxAcbaaResourceBody = 32 << 20
	defaultAcbaaHost     = "api.hac.lp1.acbaa.srv.nintendo.net"
	uploadTicketTTL      = 2 * time.Hour
	maxPublicID          = 999_999_999_999
	minPublicID          = 100_000_000_000
)

// acbaaUploadTicket authorizes one PUT to /resources/dreams/upload/<token>.
// TaskUploadFile sends no Authorization header, so the random token is the
// upload credential.
type acbaaUploadTicket struct {
	Owner    uint64 `json:"owner"`
	DreamID  uint64 `json:"dream_id"`
	IssuedAt int64  `json:"issued_at"`
	Uploaded bool   `json:"uploaded"`
	Size     uint64 `json:"size"`
}

// HandleStream serves api.hac.<env>.acbaa.srv.nintendo.net before nx-baas's
// shared 1 MiB body read so dream island uploads and HHN resort payloads are
// not truncated.
func (s *Service) HandleStream(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/resources/") {
		s.acbaaHandleResource(w, r)
		return
	}
	body, err := readBoundedBody(r.Body, maxAcbaaAPIBody)
	if errors.Is(err, errBodyTooLarge) {
		acbaaError(w, http.StatusRequestEntityTooLarge, "3000")
		return
	}
	if err != nil {
		acbaaError(w, http.StatusBadRequest, "3000")
		return
	}
	s.Handle(w, r, body)
}

var errBodyTooLarge = errors.New("body too large")

func readBoundedBody(rc io.ReadCloser, limit int64) ([]byte, error) {
	if rc == nil {
		return nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errBodyTooLarge
	}
	return b, nil
}

func acbaaResourceBase(r *http.Request) string {
	host := strings.ToLower(strings.TrimSpace(r.Host))
	if h, _, ok := strings.Cut(host, ":"); ok {
		host = h
	}
	if host == "" || !strings.Contains(host, ".acbaa.srv.nintendo.net") {
		host = defaultAcbaaHost
	}
	// TaskIssueDreamLandUploadUrlList (0x6a79e8) rejects any URL that does not
	// begin with "https://".
	return "https://" + host
}

func acbaaRandomToken(nBytes int) string {
	var b [32]byte
	if nBytes > len(b) {
		nBytes = len(b)
	}
	if _, err := rand.Read(b[:nBytes]); err != nil {
		binary.BigEndian.PutUint64(b[:8], uint64(time.Now().UnixNano()))
	}
	return hex.EncodeToString(b[:nBytes])
}

// acbaaRandomIDLocked generates a unique 12-digit numeric ID (100000000000..
// 999999999999) so Dream Addresses (DA-XXXX-XXXX-XXXX) and Happy Home Network
// planner IDs (RA-XXXX-XXXX-XXXX) always fit ACNH's 12-digit display format.
func acbaaRandomIDLocked(exists func(uint64) bool) uint64 {
	const span = maxPublicID - minPublicID + 1
	for range 64 {
		var buf [8]byte
		_, _ = rand.Read(buf[:])
		id := minPublicID + (binary.BigEndian.Uint64(buf[:]) % span)
		if !exists(id) {
			return id
		}
	}
	// Deterministic fallback if rand were ever degenerate.
	id := minPublicID + (uint64(time.Now().UnixNano()) % span)
	for exists(id) {
		id++
		if id > maxPublicID {
			id = minPublicID
		}
	}
	return id
}

func (s *Service) acbaaCallerUID(r *http.Request) uint64 {
	return s.acbaaResolveUID(acbaaBearerID(r.Header.Get("Authorization")))
}

func (s *Service) blobKey(rel string) string {
	return "acbaa/" + strings.TrimPrefix(path.Clean("/"+rel), "/")
}

func ownerKey(uid uint64) string {
	if uid == 0 {
		return ""
	}
	return "acbaa:" + strconv.FormatUint(uid, 10)
}

func (s *Service) blobFilePath(key string) string {
	return filepath.Join(filepath.Dir(s.acbaaPath), "acbaa-blobs", filepath.FromSlash(key))
}

func (s *Service) putBlob(rel string, owner uint64, data []byte) error {
	key := s.blobKey(rel)
	if pgdoc.Default != nil {
		return pgdoc.PutBlob(key, ownerKey(owner), data)
	}
	if s.acbaaPath != "" {
		p := s.blobFilePath(key)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			return err
		}
		return os.Rename(tmp, p)
	}
	s.mu.Lock()
	if s.memBlobs == nil {
		s.memBlobs = map[string][]byte{}
	}
	s.memBlobs[key] = bytes.Clone(data)
	s.mu.Unlock()
	return nil
}

func (s *Service) getBlob(rel string) ([]byte, bool, error) {
	key := s.blobKey(rel)
	if pgdoc.Default != nil {
		return pgdoc.GetBlob(key)
	}
	if s.acbaaPath != "" {
		b, err := os.ReadFile(s.blobFilePath(key))
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return b, err == nil, err
	}
	s.mu.Lock()
	b, ok := s.memBlobs[key]
	if ok {
		b = bytes.Clone(b)
	}
	s.mu.Unlock()
	return b, ok, nil
}

func (s *Service) deleteBlob(rel string) {
	key := s.blobKey(rel)
	if pgdoc.Default != nil {
		_ = pgdoc.DeleteBlob(key)
		return
	}
	if s.acbaaPath != "" {
		_ = os.Remove(s.blobFilePath(key))
		return
	}
	s.mu.Lock()
	delete(s.memBlobs, key)
	s.mu.Unlock()
}

func (s *Service) renameBlob(oldRel, newRel string, owner uint64) (bool, error) {
	oldKey := s.blobKey(oldRel)
	newKey := s.blobKey(newRel)
	if pgdoc.Default != nil {
		return pgdoc.RenameBlob(oldKey, newKey, ownerKey(owner))
	}
	if s.acbaaPath != "" {
		src := s.blobFilePath(oldKey)
		dst := s.blobFilePath(newKey)
		if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return false, err
		}
		if err := os.Rename(src, dst); err != nil {
			return false, err
		}
		return true, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.memBlobs[oldKey]
	if !ok {
		return false, nil
	}
	s.memBlobs[newKey] = b
	delete(s.memBlobs, oldKey)
	return true, nil
}

func (s *Service) deleteBlobsByOwner(uid uint64) {
	if pgdoc.Default != nil {
		_, _ = pgdoc.DeleteBlobsByOwner(ownerKey(uid))
	}
}

// acbaaHandleResource serves PUT /resources/dreams/upload/<token> (TaskUploadFile)
// and GET /resources/<dreams|resorts>/... (TaskDownloadFile). Neither carries an
// Authorization header on the wire.
func (s *Service) acbaaHandleResource(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/resources/dreams/upload/") {
		tok := strings.TrimPrefix(r.URL.Path, "/resources/dreams/upload/")
		if tok == "" || strings.Contains(tok, "/") || !isHexString(tok) {
			http.NotFound(w, r)
			return
		}
		now := time.Now().Unix()
		s.mu.Lock()
		ticket, ok := s.acbaaUploadTickets[tok]
		s.mu.Unlock()
		if !ok || now-ticket.IssuedAt > int64(uploadTicketTTL.Seconds()) {
			http.Error(w, "invalid or expired upload url", http.StatusForbidden)
			return
		}
		data, err := readBoundedBody(r.Body, maxAcbaaResourceBody)
		if errors.Is(err, errBodyTooLarge) {
			http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
			return
		}
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		if err := s.putBlob("dream/staging/"+tok, ticket.Owner, data); err != nil {
			log.Printf("[acbaa] dream upload store failed: %v", redact.Err(err))
			http.Error(w, "storage error", http.StatusInternalServerError)
			return
		}
		s.mu.Lock()
		if cur, still := s.acbaaUploadTickets[tok]; still {
			cur.Uploaded = true
			cur.Size = uint64(len(data))
			s.acbaaUploadTickets[tok] = cur
			s.acbaaSaveLocked()
		}
		s.mu.Unlock()
		log.Printf("[acbaa] dream upload staged dream=%s %dB", redact.Tag(ticket.DreamID), len(data))
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		rel := strings.TrimPrefix(r.URL.Path, "/resources/")
		if rel == "" || strings.Contains(rel, "..") || strings.Contains(rel, "\\") {
			http.NotFound(w, r)
			return
		}
		cleaned := strings.TrimPrefix(path.Clean("/"+rel), "/")
		var blobRel string
		switch {
		case strings.HasPrefix(cleaned, "dreams/") && !strings.HasPrefix(cleaned, "dreams/upload/"):
			blobRel = "dream/" + strings.TrimPrefix(cleaned, "dreams/")
		case strings.HasPrefix(cleaned, "resorts/"):
			blobRel = "resort/" + strings.TrimPrefix(cleaned, "resorts/")
		case strings.HasPrefix(cleaned, "designs/"):
			blobRel = "design/" + strings.TrimPrefix(cleaned, "designs/")
		default:
			http.NotFound(w, r)
			return
		}
		data, ok, err := s.getBlob(blobRel)
		if err != nil {
			log.Printf("[acbaa] resource read failed: %v", redact.Err(err))
			http.Error(w, "storage error", http.StatusInternalServerError)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
		return
	}
	http.NotFound(w, r)
}

func isHexString(s string) bool {
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return len(s) > 0
}

func sanitizeSegment(s string) string {
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "chunk"
	}
	return b.String()
}

func parsePage(r *http.Request, defaultLimit, maxLimit int) (int, int) {
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	return offset, limit
}

func sha1Hex(parts ...[]byte) string {
	h := newSHA1()
	for _, p := range parts {
		_, _ = h.Write(p)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}
