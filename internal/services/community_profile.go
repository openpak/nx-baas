package services

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"nx-baas/internal/core"
	"nx-baas/internal/httpx"
	"nx-baas/internal/nxaccount"
	"nx-baas/internal/token"
)

type communityProfile struct{ account, link string }

// Require a signed GameShare grant or the selected HOME player grant.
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
	if err != nil {
		return none, false
	}
	now := float64(time.Now().Unix())
	issued, _ := claims["iat"].(float64)
	expires, _ := claims["exp"].(float64)
	if issued <= 0 || issued > now || expires <= now || issued >= expires || expires-issued > 10800 {
		return none, false
	}
	subject := httpx.Str(claims, "sub")
	switch claims["openpak:community"] {
	case "lhub-login-v1":
		if httpx.Getenv("NX_HOME_CHAT", "1") != "1" {
			return none, false
		}
		if claims["iss"] != core.NaIssuer || claims["aud"] != nxaccount.LhubClient || claims["typ"] != nil || expires-issued > 900 || subject == "" || httpx.Str(claims, "c_hash") == "" {
			return none, false
		}
		pid := s.Store.PIDForNA(subject)
		user := s.Store.UserByPID(pid)
		if pid == 0 || user == nil || user.NaID != subject || s.Locks.PIDLock(pid) != "" {
			return none, false
		}
		subject = user.ID
	case "device-login-v1":
		app, _ := claims["nintendo"].(map[string]any)
		if claims["iss"] != core.BaasIssuer || claims["aud"] != core.BaasAudience || claims["typ"] != "id_token" || httpx.Str(app, "ai") != "0100000000001048" {
			return none, false
		}
	default:
		return none, false
	}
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
