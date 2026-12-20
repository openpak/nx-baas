package gameapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"nx-baas/internal/bans"
	"nx-baas/internal/core"
	"nx-baas/internal/identity"
	"nx-baas/internal/store"
)

type fakeBlockBackend struct {
	identity.Backend
	id     *identity.Identity
	byBaas map[string]*identity.Friend
}

func (f fakeBlockBackend) Identity(pid uint64) (*identity.Identity, error) {
	if f.id != nil && f.id.PID == pid {
		return f.id, nil
	}
	return nil, errors.New("unknown pid")
}

func (f fakeBlockBackend) Resolve(q url.Values) (*identity.Friend, error) {
	if fr, ok := f.byBaas[q.Get("baas")]; ok {
		return fr, nil
	}
	return nil, errors.New("not found")
}

func TestSwitchIdentityIncludesBlocks(t *testing.T) {
	t.Setenv("NX_INTERNAL_KEY", "test-key")
	st := store.Load(filepath.Join(t.TempDir(), "store.json"))
	st.Mu.Lock()
	st.Users["baas-alice"] = &store.User{
		ID:       "baas-alice",
		PID:      1800000101,
		Nickname: "Alice",
		Blocks:   []string{"baas-blocked-1", "baas-blocked-2"},
	}
	st.Mu.Unlock()

	c := &core.Core{
		Store: st,
		Acct: fakeBlockBackend{id: &identity.Identity{
			PID:        1800000101,
			BaasUserID: "baas-alice",
			Nickname:   "Alice",
		}},
	}
	svc := &Service{Core: c, Locks: bans.New(c)}

	req := httptest.NewRequest(http.MethodPost, "/internal/switch/identity", bytes.NewBufferString(`{"pid":1800000101}`))
	req.Header.Set("X-Internal-Key", "test-key")
	rec := httptest.NewRecorder()
	svc.switchIdentity(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		PID    uint64   `json:"pid"`
		Blocks []string `json:"blocks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.PID != 1800000101 || len(out.Blocks) != 2 || out.Blocks[0] != "baas-blocked-1" || out.Blocks[1] != "baas-blocked-2" {
		t.Fatalf("unexpected identity response: %+v", out)
	}
}

func TestSwitchIdentityByBaasUserID(t *testing.T) {
	t.Setenv("NX_INTERNAL_KEY", "test-key")
	st := store.Load(filepath.Join(t.TempDir(), "store.json"))
	c := &core.Core{
		Store: st,
		Acct: fakeBlockBackend{
			id: &identity.Identity{
				PID:        1800000202,
				BaasUserID: "fedcba9876543210",
				Nickname:   "Squid",
			},
			byBaas: map[string]*identity.Friend{
				"fedcba9876543210": {PID: 1800000202, BaasUserID: "fedcba9876543210", Nickname: "Squid"},
			},
		},
	}
	svc := &Service{Core: c, Locks: bans.New(c)}

	// Valid baas_user_id (case-insensitive) resolves to the player's identity.
	req := httptest.NewRequest(http.MethodPost, "/internal/switch/identity", bytes.NewBufferString(`{"baas_user_id":"FEDCBA9876543210"}`))
	req.Header.Set("X-Internal-Key", "test-key")
	rec := httptest.NewRecorder()
	svc.switchIdentity(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		PID        uint64 `json:"pid"`
		BaasUserID string `json:"baas_user_id"`
		Nickname   string `json:"nickname"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.PID != 1800000202 || out.BaasUserID != "fedcba9876543210" || out.Nickname != "Squid" {
		t.Fatalf("unexpected identity response: %+v", out)
	}

	// Unknown baas_user_id returns 404.
	req2 := httptest.NewRequest(http.MethodPost, "/internal/switch/identity", bytes.NewBufferString(`{"baas_user_id":"0000000000009999"}`))
	req2.Header.Set("X-Internal-Key", "test-key")
	rec2 := httptest.NewRecorder()
	svc.switchIdentity(rec2, req2)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("unknown baas_user_id: got %d want 404 (%s)", rec2.Code, rec2.Body.String())
	}
}
