package services

import (
	"context"
	"nx-baas/internal/core"
	"nx-baas/internal/token"
	"testing"
	"time"
)

func (b *fakeChatBackend) CommunityLink(_ context.Context, account, subject string) string {
	if account == "acc-alice" && subject == "000000000000002a" {
		return "current-link"
	}
	return ""
}

func TestCommunityIdentity(t *testing.T) {
	e := newChatTestEnv(t)
	now := time.Now().Unix()
	claims := map[string]any{"iss": core.BaasIssuer, "aud": core.BaasAudience, "typ": "id_token", "sub": "000000000000002a", "iat": now - 5, "exp": now + 300, "nintendo": map[string]any{"ai": "0100000000001048"}}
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
	chat, _ := e.svc.mintChatDeviceToken("acc-alice", 42)
	check(chat, false)
	for k, v := range map[string]any{"sub": "0123456789abcdef", "aud": "other", "iss": "other", "typ": "access_token", "iat": now + 30, "exp": now - 1, "nintendo": map[string]any{"ai": "0100000000001000"}} {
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
