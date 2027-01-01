package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nx-baas/internal/core"
	"nx-baas/internal/nxaccount"
	"nx-baas/internal/token"
)

type chatTransport func(*http.Request) (*http.Response, error)

func (f chatTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHomeRoutes(t *testing.T) {
	for _, c := range []struct {
		url  string
		home bool
	}{
		{homeOrigin + "/", true}, {homeOrigin + "/?src_app_id=0100000000001000", true}, {homeOrigin + "/?from=paywall", false}, {homeOrigin + "/launch?from=paywall", false}, {"https://fw-api.lp1.nso.nintendo.net/", false}, {homeOrigin + "/_openpak/rewards", false},
	} {
		r := httptest.NewRequest("GET", c.url, nil)
		r.Header.Set("User-Agent", "Switch NsoApplet")
		w := httptest.NewRecorder()
		if HomeChat(w, r) != c.home || c.home && w.Header().Get("Location") != "/chat-lite/" {
			t.Error(c.url)
		}
	}
	t.Setenv("NX_HOME_CHAT", "0")
	r := httptest.NewRequest("GET", homeOrigin+"/", nil)
	r.Header.Set("User-Agent", "NsoApplet")
	if HomeChat(httptest.NewRecorder(), r) {
		t.Fatal("disabled route")
	}
}

func TestHomeStaticDiagnosticPage(t *testing.T) {
	sum := sha256.Sum256([]byte("na-diag"))
	t.Setenv("NX_HOME_CHAT_STATIC_SHA256", hex.EncodeToString(sum[:])[:16])
	nxaccount.NoteHomeStaticCheck("na-diag")

	r := httptest.NewRequest("GET", homeOrigin+"/?src_app_id=0100000000001000", nil)
	r.Header.Set("User-Agent", "Switch NsoApplet")
	w := httptest.NewRecorder()
	if !HomeChat(w, r) {
		t.Fatal("expected HomeChat to handle static diagnostic request")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Header().Get("Location"); got != "" {
		t.Fatalf("unexpected redirect Location %q", got)
	}
	if got := w.Header().Get("Connection"); got != "close" {
		t.Fatalf("Connection = %q, want close", got)
	}
	if got := w.Header().Get("Content-Security-Policy"); got != "" {
		t.Fatalf("unexpected CSP %q on static check", got)
	}
	body := w.Body.String()
	if strings.Contains(body, "<script") || strings.Contains(body, "<link") {
		t.Fatalf("static check must not include script or link tags")
	}
	if !strings.Contains(body, "Static Check") {
		t.Fatalf("missing static check marker in body")
	}
}
func TestHomeProxy(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: chatTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "community.openpak.org" || r.URL.Scheme != "https" || r.Header.Get("Cookie") != "" || r.Header.Get("Nintendo-Account-Id") != "" {
			t.Fatal("leaked metadata")
		}
		ct := "application/json"
		switch r.URL.Path {
		case "/chat-lite/":
			ct = "text/html"
			fallthrough
		case "/api/v1/auth/openpak/switch-login":
			if r.Header.Get("Authorization") != "" {
				t.Fatal("forwarded ambient auth")
			}
		default:
			if r.Header.Get("Authorization") != "fixture" {
				t.Fatal("missing chat auth")
			}
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ct}, "Set-Cookie": {"secret"}}, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})}
	for _, c := range []struct {
		method, path string
		ok           bool
	}{
		{"POST", "/api/v1/users/@me/openpak/home-alerts", false},
		{"GET", "/api/v1/users/@me/openpak/home-alerts", false},
		{"POST", "/api/v1/users/@me/openpak/home-alerts?enable=1", false},
		{"GET", "/chat-lite/", true}, {"GET", "/api/v1/users/@me", true}, {"GET", "/api/v1/channels/123/messages?limit=25", true}, {"POST", "/api/v1/channels/2/messages", true}, {"POST", "/api/v1/channels/2/messages/3/ack", true}, {"POST", "/api/v1/auth/openpak/switch-login", true}, {"GET", "/api/v1/users/@me?x=3", false}, {"POST", "/api/v1/auth/login", false}, {"GET", "/api/v1/channels/1/messages?limit=50", false}, {"DELETE", "/api/v1/channels/1/messages", false}, {"GET", "/chat-lite/../../admin", false},
	} {
		r := httptest.NewRequest(c.method, homeOrigin+c.path, strings.NewReader("{}"))
		r.Header.Set("Authorization", "fixture")
		r.Header.Set("X-Fluxer-Features", "channel_threads")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Cookie", "private")
		r.Header.Set("Nintendo-Account-Id", "private")
		w := httptest.NewRecorder()
		before := calls
		if !serveHomeChat(w, r, client) || (calls != before) != c.ok || (w.Code == 200) != c.ok || w.Header().Get("Set-Cookie") != "" {
			t.Error(c.path)
		}
	}
}
func TestHomePlayer(t *testing.T) {
	e := newChatTestEnv(t)
	now := time.Now().Unix()
	claims := map[string]any{"iss": core.NaIssuer, "aud": nxaccount.LhubClient, "openpak:community": "lhub-login-v1", "sub": "na-alice", "c_hash": "fixture", "iat": now - 1, "exp": now + 899}
	check := func(want bool) {
		t.Helper()
		raw := token.SignJWT(map[string]any{"alg": "RS256"}, claims, e.svc.Key)
		p, ok := e.svc.communityIdentity(context.Background(), raw)
		if ok != want || ok && p.account != "acc-alice" {
			t.Fatal("wrong HOME identity")
		}
	}
	check(true)
	for k, v := range map[string]any{"iss": core.BaasIssuer, "aud": "shop", "openpak:community": "device-login-v1", "typ": "refresh", "sub": "na-me", "c_hash": "", "exp": now - 1, "iat": now - 1000} {
		old, had := claims[k]
		claims[k] = v
		check(false)
		if had {
			claims[k] = old
		} else {
			delete(claims, k)
		}
	}
	t.Setenv("NX_HOME_CHAT", "0")
	check(false)
}
