package services

import (
	"context"
	"time"

	"nx-baas/internal/core"
	"nx-baas/internal/httpx"
	"nx-baas/internal/token"
)

type communityProfile struct{ account, link string }

// The app field is a routing hint, not proof of the calling app. The
// resulting pair still needs Community approval before session issuance.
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
	if httpx.Str(app, "ai") != "0100000000001048" {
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
