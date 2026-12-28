package services

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"nx-baas/internal/core"
	"nx-baas/internal/httpx"
	"nx-baas/internal/token"
)

type communityProfile struct{ account, link string }

// Require the device-login scope minted for a signed application token.
// The ordinary game token's application metadata alone is insufficient.
func (s *Service) communityIdentity(ctx context.Context, raw string) (communityProfile, bool) {
	var none communityProfile
	if s.Key == nil || s.Store == nil || s.Locks == nil || s.Locks.Src() == nil || len(raw) > 16384 || raw == "" {
		return none, false
	}
	links, ok := s.Acct.(interface {
		CommunityLink(context.Context, string, string) string
	})
	if !ok {
		return none, false
	}
	claims, err := token.ParseJWT(raw, &s.Key.PublicKey)
	if err != nil || httpx.Str(claims, "iss") != core.BaasIssuer || httpx.Str(claims, "aud") != core.BaasAudience || httpx.Str(claims, "typ") != "id_token" {
		return none, false
	}
	app, _ := claims["nintendo"].(map[string]any)
	if claims["openpak:community"] != "device-login-v1" || httpx.Str(app, "ai") != "0100000000001048" {
		return none, false
	}
	now := float64(time.Now().Unix())
	issued, _ := claims["iat"].(float64)
	expires, _ := claims["exp"].(float64)
	if issued > now || expires <= now || issued >= expires || expires-issued > 10800 {
		return none, false
	}
	subject := httpx.Str(claims, "sub")
	u := s.Store.User(subject)
	if subject == "" || u == nil || u.ID != subject || u.PID == 0 {
		return none, false
	}
	account := s.Locks.Src().AccountFor(u.PID)
	if account == "" {
		return none, false
	}
	link := links.CommunityLink(ctx, account, subject)
	if link == "" || ctx.Err() != nil || s.Locks.Src().AccountFor(u.PID) != account || float64(time.Now().Unix()) >= expires {
		return none, false
	}
	return communityProfile{account, link}, true
}

// CommunityProfile is only registered on the internal game API. Never
// accept a caller-supplied account ID, cookie or alert device token.
func (s *Service) CommunityProfile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != "POST" || r.URL.RawQuery != "" || httpx.Getenv("NX_INTERNAL_KEY", httpx.Getenv("OPENPAK_INTERNAL_KEY", "")) == "" || !httpx.InternalOK(r) {
		w.WriteHeader(403)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
	if err != nil || strings.ContainsAny(string(raw), " \t\r\n") {
		w.WriteHeader(400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	profile, ok := s.communityIdentity(ctx, string(raw))
	if !ok {
		w.WriteHeader(403)
		return
	}
	httpx.WriteJSON(w, 200, map[string]string{"account": profile.account, "link": profile.link})
}
