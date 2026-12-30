package nxaccount

import (
	"net/url"
	"time"

	"nx-baas/internal/core"
	"nx-baas/internal/httpx"
)

const LhubClient = "f4e5f2f3e022208b"

// Only the silent HOME grant backed by a current NA access token can
// authorize Chat. Never promote a game ID token or a refresh grant.
func homeGrant(form url.Values, claims map[string]any, naID string) bool {
	now := float64(time.Now().Unix())
	issued, _ := claims["iat"].(float64)
	exp, _ := claims["exp"].(float64)
	return form.Get("client_id") == LhubClient && form.Get("redirect_uri") == "nintendo://lhub.nx.sys" &&
		form.Get("response_type") == "code id_token" &&
		claims["iss"] == core.NaIssuer && claims["typ"] == "token" && naID != "" && httpx.Str(claims, "sub") == naID &&
		issued > 0 && issued <= now && exp > now && exp-issued <= 900
}
