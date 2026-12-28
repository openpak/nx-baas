package baas

import (
	"crypto/rand"
	"crypto/rsa"
	"nx-baas/internal/core"
	"nx-baas/internal/token"
	"testing"
	"time"
)

func TestCommunityApplication(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{Core: &core.Core{Key: key}}
	now := time.Now().Unix()
	claims := map[string]any{"iss": "aauth-lp1.ndas.srv.nintendo.net", "typ": "application_auth_token", "sub": "0100000000001048", "nintendo": map[string]any{"ai": "0100000000001048"}, "iat": now - 600, "exp": now + 86400}
	sign := func() string { return token.SignJWT(map[string]any{"alg": "RS256"}, claims, key) }
	if !s.communityApplication(sign()) || s.communityApplication(sign()+"bad") {
		t.Fatal("application signature")
	}
	for k, v := range map[string]any{"iss": "other", "typ": "id_token", "sub": "other", "exp": now - 1, "iat": now + 1, "nintendo": nil} {
		old := claims[k]
		claims[k] = v
		if s.communityApplication(sign()) {
			t.Fatal(k)
		}
		claims[k] = old
	}
}
