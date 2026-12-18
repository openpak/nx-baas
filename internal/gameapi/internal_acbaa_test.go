package gameapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"nx-baas/internal/acbaa"
	"nx-baas/internal/core"
	"nx-baas/internal/store"
)

func TestAcbaaInternalAuthAndCatalog(t *testing.T) {
	dir := t.TempDir()
	a := &acbaa.Service{Core: &core.Core{Store: store.Load(filepath.Join(dir, "baas.json"))}}
	svc := &Service{Acbaa: a}
	h := http.HandlerFunc(svc.acbaaInternal)

	// No key configured -> 503.
	t.Setenv("NX_INTERNAL_KEY", "")
	t.Setenv("OPENPAK_INTERNAL_KEY", "")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/internal/acbaa/catalog", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no key = %d, want 503", w.Code)
	}

	// Wrong key -> 401.
	t.Setenv("NX_INTERNAL_KEY", "test-secret-key")
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/internal/acbaa/catalog", nil)
	req.Header.Set("X-Internal-Key", "wrong")
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong key = %d, want 401", w.Code)
	}

	// Valid key -> 200 JSON.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/internal/acbaa/catalog", nil)
	req.Header.Set("X-Internal-Key", "test-secret-key")
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("valid key = %d, want 200", w.Code)
	}
	var snap acbaa.CatalogSnapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode catalog: %v", err)
	}
	if snap.Designs == nil || snap.Dreams == nil || snap.Resorts == nil {
		t.Fatalf("expected non-nil empty slices: %#v", snap)
	}

	// Disallowed blob -> 404.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/internal/acbaa/blobs/design/1/body", nil)
	req.Header.Set("X-Internal-Key", "test-secret-key")
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("disallowed blob = %d, want 404", w.Code)
	}

	// Gift drop POST + GET status.
	payload, _ := json.Marshal(acbaa.GiftDropRequest{
		EventID:    "official:acnh-gift:test-1",
		Channel:    acbaa.GiftChannelMessageCards,
		Header:     "Hi!",
		Body:       "Weekend gift test",
		Footer:     "Pakka",
		ItemID:     0x1c2b,
		Targets:    []uint64{0x123456789abcdef0},
		TargetMode: "explicit",
	})
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/internal/acbaa/gift-drops", bytes.NewReader(payload))
	req.Header.Set("X-Internal-Key", "test-secret-key")
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("gift-drops POST = %d: %s", w.Code, w.Body.String())
	}
	var dropRes acbaa.GiftDropResult
	if err := json.Unmarshal(w.Body.Bytes(), &dropRes); err != nil {
		t.Fatalf("decode gift-drops response: %v", err)
	}
	if dropRes.DeliveredCount != 1 {
		t.Fatalf("delivered = %d, want 1", dropRes.DeliveredCount)
	}

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/internal/acbaa/gift-drops/official:acnh-gift:test-1", nil)
	req.Header.Set("X-Internal-Key", "test-secret-key")
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("gift-drops GET = %d: %s", w.Code, w.Body.String())
	}
	var statusView acbaa.GiftDropStatusView
	if err := json.Unmarshal(w.Body.Bytes(), &statusView); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if statusView.DeliveredCount != 1 || statusView.EventID != "official:acnh-gift:test-1" {
		t.Fatalf("unexpected status view: %+v", statusView)
	}
}
