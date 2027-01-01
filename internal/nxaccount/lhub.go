package nxaccount

import (
	"net/url"
	"strings"
	"sync"
	"time"

	"nx-baas/internal/core"
	"nx-baas/internal/httpx"
	"nx-baas/redact"
)

const LhubClient = "f4e5f2f3e022208b"

const homeStaticCheckTTL = 120 * time.Second

var (
	homeStaticMu    sync.Mutex
	homeStaticUntil time.Time
)

func homeStaticTagConfigured(tag string) bool {
	raw := strings.TrimSpace(httpx.Getenv("NX_HOME_CHAT_STATIC_TAGS", ""))
	if raw == "" || tag == "" {
		return false
	}
	for _, part := range strings.Split(raw, ",") {
		if strings.TrimSpace(part) == tag {
			return true
		}
	}
	return false
}

// NoteHomeStaticCheck arms a short-lived static diagnostic window on / when
// NX_HOME_CHAT_STATIC_TAGS lists the redacted NA tag of a silent Lhub launch.
func NoteHomeStaticCheck(naID string) {
	if !homeStaticTagConfigured(redact.Tag(naID)) {
		return
	}
	homeStaticMu.Lock()
	homeStaticUntil = time.Now().Add(homeStaticCheckTTL)
	homeStaticMu.Unlock()
}

// HomeStaticCheckActive reports whether a scoped static diagnostic window is active.
func HomeStaticCheckActive(now time.Time) bool {
	if strings.TrimSpace(httpx.Getenv("NX_HOME_CHAT_STATIC_TAGS", "")) == "" {
		return false
	}
	homeStaticMu.Lock()
	until := homeStaticUntil
	homeStaticMu.Unlock()
	return !until.IsZero() && now.Before(until)
}

func resetHomeStaticCheck() {
	homeStaticMu.Lock()
	homeStaticUntil = time.Time{}
	homeStaticMu.Unlock()
}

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
