package gameapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"nx-baas/internal/bans"
	"nx-baas/internal/core"
	"nx-baas/internal/identity"
	"nx-baas/internal/store"
)

type fakeBlockBackend struct {
	identity.Backend
	id *identity.Identity
}

func (f fakeBlockBackend) Identity(pid uint64) (*identity.Identity, error) { return f.id, nil }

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
