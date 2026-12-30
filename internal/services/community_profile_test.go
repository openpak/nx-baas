package services

import (
	"context"
	"net/http/httptest"
	"nx-baas/internal/core"
	"nx-baas/internal/token"
	"strings"
	"testing"
	"time"
)

func (b *fakeChatBackend) CommunityLink(_ context.Context, account, subject string) string {
	if account == "acc-me" && subject == "0123456789abcdef" && b.alertLink != nil {
		return b.alertLink()
	}
	if account == "acc-alice" && subject == "000000000000002a" {
		return "current-link"
	}
	return ""
}

func TestCommunityIdentity(t *testing.T) {
	e := newChatTestEnv(t)
	now := time.Now().Unix()
	claims := map[string]any{"openpak:community": "device-login-v1", "iss": core.BaasIssuer, "aud": core.BaasAudience, "typ": "id_token", "sub": "000000000000002a", "iat": now - 5, "exp": now + 300, "nintendo": map[string]any{"ai": "0100000000001048"}}
	sign := func() string { return token.SignJWT(map[string]any{"alg": "RS256", "typ": "JWT"}, claims, e.svc.Key) }
	check := func(raw string, want bool) {
		t.Helper()
		got, ok := e.svc.communityIdentity(context.Background(), raw)
		if ok != want || ok && got != (communityProfile{"acc-alice", "current-link"}) || !ok && got != (communityProfile{}) {
			t.Fatal("unexpected profile resolution")
		}
	}
	good := sign()
	check(good, true)
	check(good+"x", false)
	check(e.naToken("na-alice"), false)
	chat, _ := e.svc.mintChatDeviceToken(t.Context(), "acc-alice", 42)
	check(chat, false)
	for k, v := range map[string]any{"openpak:community": "other", "sub": "0123456789abcdef", "aud": "other", "iss": "other", "typ": "access_token", "iat": now + 30, "exp": now - 1, "nintendo": map[string]any{"ai": "0100000000001000"}} {
		old := claims[k]
		claims[k] = v
		check(sign(), false)
		delete(claims, k)
		check(sign(), false)
		claims[k] = old
	}
	e.acct.byPID[42] = "acc-me"
	check(good, false)
	delete(e.acct.byPID, 42)
	check(good, false)
}

func TestInternalProfile(t *testing.T) {
	e := newChatTestEnv(t)
	now := time.Now().Unix()
	raw := token.SignJWT(map[string]any{"alg": "RS256", "typ": "JWT"}, map[string]any{"openpak:community": "device-login-v1", "iss": core.BaasIssuer, "aud": core.BaasAudience, "typ": "id_token", "sub": "000000000000002a", "iat": now - 5, "exp": now + 300, "nintendo": map[string]any{"ai": "0100000000001048"}}, e.svc.Key)
	t.Setenv("NX_INTERNAL_KEY", "unit")
	check := func(method, path, key, body string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, "/internal/switch/community-profile"+path, strings.NewReader(body))
		r.Header.Set("X-Internal-Key", key)
		w := httptest.NewRecorder()
		e.svc.CommunityProfile(w, r)
		if w.Code != want || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") || (want == 200 && strings.TrimSpace(w.Body.String()) != "{\"account\":\"acc-alice\",\"link\":\"current-link\"}") || (want != 200 && w.Body.Len() != 0) {
			t.Fatalf("unexpected result %d", w.Code)
		}
	}
	check("POST", "", "unit", raw, 200)
	check("POST", "", "", raw, 403)
	check("GET", "", "unit", raw, 403)
	check("POST", "?user=42", "unit", raw, 403)
	check("POST", "", "unit", strings.Repeat("x", 16385), 400)
	check("POST", "", "unit", e.naToken("na-alice"), 403)
	t.Setenv("NX_INTERNAL_KEY", "")
	t.Setenv("OPENPAK_INTERNAL_KEY", "")
	t.Setenv("NX_INTERNAL_INSECURE", "1")
	check("POST", "", "", raw, 403)
}
