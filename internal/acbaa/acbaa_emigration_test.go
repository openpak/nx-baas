package acbaa

import (
	"crypto/rand"
	"crypto/rsa"
	"net/http/httptest"
	"nx-baas/internal/core"
	"nx-baas/internal/msgpack"
	"nx-baas/internal/store"
	"nx-baas/internal/token"
	"testing"
	"time"
)

func TestAcbaaEmigrationRecoveredContract(t *testing.T) {
	s := testServer(t)
	s.acbaaUserLand = map[uint64]uint64{42: 99, 43: 99, 44: 100}
	request := map[string]any{"land_id": uint64(99), "my_user_id": uint64(42), "user_ids": []any{uint64(42), uint64(43), uint64(44)}}
	r := httptest.NewRequest("POST", "https://api.hac.lp1.acbaa.srv.nintendo.net/api/v1/emigrations", nil)
	r.Header.Set("Authorization", "Bearer "+acbaaMintToken(42))
	w := httptest.NewRecorder()
	s.Handle(w, r, msgpack.Encode(request))
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	v, err := msgpack.Decode(w.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	doc := v.(map[string]any)
	land := doc["land"].(map[string]any)
	if msgpack.UintOf(land["id"]) != 99 || land["password"] != acbaaLandPassword(99) {
		t.Fatal("island credentials mismatch")
	}
	users := doc["users"].([]any)
	if len(users) != 3 || users[0].(map[string]any)["password"] != acbaaUserPassword(42) {
		t.Fatal("missing caller credential")
	}
	for _, user := range users[1:] {
		if user.(map[string]any)["password"] != nil {
			t.Fatal("another account's credential disclosed")
		}
	}
	if s.acbaaUserLand[42] != 99 || s.acbaaUserLand[44] != 100 {
		t.Fatal("credential exchange changed ownership")
	}
}

func TestAcbaaEmigrationRejectsInvalidOwnershipAndShapes(t *testing.T) {
	s := testServer(t)
	s.acbaaUserLand = map[uint64]uint64{42: 99}
	for _, tc := range []struct {
		name   string
		body   map[string]any
		status int
	}{
		{"wrong user", map[string]any{"land_id": uint64(99), "my_user_id": uint64(43), "user_ids": []any{uint64(43)}}, 403},
		{"negative island", map[string]any{"land_id": int64(-1), "my_user_id": uint64(42), "user_ids": []any{uint64(42)}}, 400},
		{"missing caller", map[string]any{"land_id": uint64(99), "my_user_id": uint64(42), "user_ids": []any{uint64(43)}}, 400},
		{"duplicate users", map[string]any{"land_id": uint64(99), "my_user_id": uint64(42), "user_ids": []any{uint64(42), uint64(42)}}, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/api/v1/emigrations", nil)
			r.Header.Set("Authorization", "Bearer "+acbaaMintToken(42))
			w := httptest.NewRecorder()
			s.Handle(w, r, msgpack.Encode(tc.body))
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d", w.Code, tc.status)
			}
		})
	}
}

func TestAcbaaDepartureMigratedPlayerWithoutIslandBinding(t *testing.T) {
	s := testServer(t)
	s.acbaaUIDMap = map[uint64]uint64{43: 42}
	r := httptest.NewRequest("POST", "/api/v1/emigrations", nil)
	r.Header.Set("Authorization", "Bearer "+acbaaMintToken(42))
	w := httptest.NewRecorder()
	s.Handle(w, r, msgpack.Encode(map[string]any{"land_id": uint64(99), "my_user_id": uint64(43), "user_ids": []any{uint64(43)}}))
	if w.Code != 200 {
		t.Fatalf("migrated player with no cached binding refused: %d", w.Code)
	}
	v, err := msgpack.Decode(w.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	user := v.(map[string]any)["users"].([]any)[0].(map[string]any)
	if msgpack.UintOf(user["id"]) != 43 || user["password"] != acbaaUserPassword(43) {
		t.Fatal("saved identity's credentials changed")
	}
	if len(s.acbaaUserLand) != 0 {
		t.Fatal("departure created an island binding")
	}
}

// A transferred retail/external save triggers POST /api/v1/emigrations with
// its old resident id and a live BAAS id_token. Adopting an unowned external
// resident id reissues OpenPak credentials for the caller (leaving other
// residents nil) while blocking another account from claiming the same id or
// any existing OpenPak account's id.
func TestAcbaaEmigrationAdoptsExternalSaveAndBlocksHijack(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	st := store.Load(t.TempDir() + "/baas.json")
	const (
		nsaA      = uint64(0xaaaaaaaaaaaa0001)
		nsaB      = uint64(0xaaaaaaaaaaaa0002)
		retailUID = uint64(987654321012345)
		otherRes  = uint64(987654321012346)
		retailLnd = uint64(555444333222111)
	)
	st.Users["aaaaaaaaaaaa0001"] = &store.User{ID: "aaaaaaaaaaaa0001", PID: 1800000001}
	st.Users["aaaaaaaaaaaa0002"] = &store.User{ID: "aaaaaaaaaaaa0002", PID: 1800000002}
	s := &Service{Core: &core.Core{Key: key, Store: st}, acbaaPath: t.TempDir() + "/acbaa.json"}
	now := time.Now().Unix()
	mint := func(sub string) string {
		return token.SignJWT(map[string]any{"alg": "RS256", "kid": "x", "typ": "JWT"}, map[string]any{
			"typ": "id_token", "iss": core.BaasIssuer, "sub": sub, "exp": now + 3600, "iat": now,
		}, key)
	}

	// Player A adopts unowned retailUID via /emigrations.
	req := httptest.NewRequest("POST", "https://api.hac.lp1.acbaa.srv.nintendo.net/api/v1/emigrations", nil)
	req.Header.Set("Authorization", "Bearer "+mint("aaaaaaaaaaaa0001"))
	w := httptest.NewRecorder()
	s.Handle(w, req, msgpack.Encode(map[string]any{
		"land_id":    retailLnd,
		"my_user_id": retailUID,
		"user_ids":   []any{retailUID, otherRes},
	}))
	if w.Code != 200 {
		t.Fatalf("external save emigration status %d, want 200", w.Code)
	}
	v, err := msgpack.Decode(w.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	doc := v.(map[string]any)
	land := doc["land"].(map[string]any)
	if msgpack.UintOf(land["id"]) != retailLnd || land["password"] != acbaaLandPassword(retailLnd) {
		t.Fatalf("unexpected land credentials: %#v", land)
	}
	users := doc["users"].([]any)
	if len(users) != 2 || users[0].(map[string]any)["password"] != acbaaUserPassword(retailUID) || users[1].(map[string]any)["password"] != nil {
		t.Fatalf("unexpected users credentials: %#v", users)
	}
	if s.acbaaResolveUID(retailUID) != nsaA {
		t.Fatalf("retailUID resolved to %#x, want nsaA %#x", s.acbaaResolveUID(retailUID), nsaA)
	}

	// Player B cannot hijack retailUID after Player A claimed it, nor claim Player A's NSA id.
	for _, target := range []uint64{retailUID, nsaA} {
		reqB := httptest.NewRequest("POST", "https://api.hac.lp1.acbaa.srv.nintendo.net/api/v1/emigrations", nil)
		reqB.Header.Set("Authorization", "Bearer "+mint("aaaaaaaaaaaa0002"))
		wB := httptest.NewRecorder()
		s.Handle(wB, reqB, msgpack.Encode(map[string]any{
			"land_id":    retailLnd,
			"my_user_id": target,
			"user_ids":   []any{target},
		}))
		if wB.Code != 403 {
			t.Fatalf("hijack target=%d: status %d, want 403", target, wB.Code)
		}
	}
}
