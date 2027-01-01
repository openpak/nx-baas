package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"nx-baas/internal/core"
	"nx-baas/internal/identity"
	"nx-baas/internal/nxaccount"
	"nx-baas/internal/token"
)

type chatTransport func(*http.Request) (*http.Response, error)

func (f chatTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHomeRoutes(t *testing.T) {
	inlineClient := &http.Client{Transport: chatTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/chat-lite/":
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": {"text/html; charset=utf-8"}},
				Body:       io.NopCloser(strings.NewReader(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"></head><body><script async src="chat.js"></script></body></html>`)),
			}, nil
		case "/chat-lite/chat.css":
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": {"text/css; charset=utf-8"}},
				Body:       io.NopCloser(strings.NewReader(`body{margin:0}`)),
			}, nil
		case "/chat-lite/chat.js":
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": {"application/javascript; charset=utf-8"}},
				Body:       io.NopCloser(strings.NewReader(`console.log("ok");`)),
			}, nil
		default:
			t.Fatalf("unexpected inline fetch %s", r.URL.Path)
			return nil, nil
		}
	})}
	for _, c := range []struct {
		url  string
		home bool
	}{
		{homeOrigin + "/", true}, {homeOrigin + "/?src_app_id=0100000000001000", true}, {homeOrigin + "/?from=paywall", false}, {homeOrigin + "/launch?from=paywall", false}, {"https://fw-api.lp1.nso.nintendo.net/", false}, {homeOrigin + "/_openpak/rewards", false},
	} {
		r := httptest.NewRequest("GET", c.url, nil)
		r.Header.Set("User-Agent", "Switch NsoApplet")
		w := httptest.NewRecorder()
		got := false
		if strings.HasPrefix(c.url, homeOrigin) {
			got = serveHomeChat(w, r, inlineClient)
		} else {
			got = HomeChat(w, r)
		}
		if got != c.home {
			t.Errorf("%s: got %v want %v", c.url, got, c.home)
			continue
		}
		if c.home {
			if w.Code != http.StatusOK {
				t.Errorf("%s: status = %d want 200", c.url, w.Code)
			}
			if w.Header().Get("Location") != "" {
				t.Errorf("%s: unexpected redirect %q", c.url, w.Header().Get("Location"))
			}
			if w.Header().Get("Content-Length") == "" {
				t.Errorf("%s: missing Content-Length", c.url)
			}
			body := w.Body.String()
			if !strings.Contains(body, `<style id="chat-css" nonce="`) || !strings.Contains(body, `body{margin:0}</style>`) {
				t.Errorf("%s: missing inlined chat.css", c.url)
			}
			if !strings.Contains(body, `<script nonce="`) || !strings.Contains(body, `console.log("ok");</script>`) {
				t.Errorf("%s: missing inlined chat.js", c.url)
			}
			if strings.Contains(body, `src="chat.js"`) {
				t.Errorf("%s: external chat.js tag still present", c.url)
			}
			if !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'nonce-") {
				t.Errorf("%s: missing CSP nonce: %q", c.url, w.Header().Get("Content-Security-Policy"))
			}
		}
	}
	t.Setenv("NX_HOME_CHAT", "0")
	r := httptest.NewRequest("GET", homeOrigin+"/", nil)
	r.Header.Set("User-Agent", "NsoApplet")
	if HomeChat(httptest.NewRecorder(), r) {
		t.Fatal("disabled route")
	}
}

func TestHomeInlineRejectsClosingTags(t *testing.T) {
	badClient := &http.Client{Transport: chatTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/chat-lite/":
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(`<html><head></head><body><script async src="chat.js"></script></body></html>`))}, nil
		case "/chat-lite/chat.css":
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/css"}}, Body: io.NopCloser(strings.NewReader(`</style><script>bad</script>`))}, nil
		case "/chat-lite/chat.js":
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/javascript"}}, Body: io.NopCloser(strings.NewReader(`ok()`))}, nil
		default:
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
	})}
	r := httptest.NewRequest("GET", homeOrigin+"/", nil)
	r.Header.Set("User-Agent", "Switch NsoApplet")
	w := httptest.NewRecorder()
	if !serveHomeChat(w, r, badClient) || w.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on malformed CSS closing tag, got %d", w.Code)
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
	if got := w.Header().Get("Content-Length"); got == "" {
		t.Fatalf("missing Content-Length on static check")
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
		{"POST", "/api/v1/users/@me/openpak/switch-home-alerts", true},
		{"GET", "/api/v1/users/@me/openpak/switch-home-alerts", false},
		{"POST", "/api/v1/users/@me/openpak/switch-home-alerts?enable=1", false},
		{"GET", "/api/v1/users/@me/openpak/read-states", true},
		{"POST", "/api/v1/users/@me/openpak/read-states", false},
		{"GET", "/api/v1/users/@me/openpak/read-states?all=1", false},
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

type homeLoginBackend struct{ *fakeChatBackend }

func (b homeLoginBackend) Identity(pid uint64) (*identity.Identity, error) {
	return &identity.Identity{PID: pid, NaID: "na-alice", Nickname: "Alice"}, nil
}

func TestHomeSilentGrantResolvesPlayer(t *testing.T) {
	t.Setenv("NX_HOME_CHAT", "1")
	e := newChatTestEnv(t)
	e.svc.Acct = homeLoginBackend{e.acct}
	na := nxaccount.New(e.svc.Core, e.svc.Locks)
	access := na.NAAccessToken(nxaccount.Code{PID: 42, NaID: "na-alice", ClientID: nxaccount.LhubClient})
	form := url.Values{"prompt": {"none"}, "response_type": {"code id_token"},
		"client_id": {nxaccount.LhubClient}, "redirect_uri": {"nintendo://lhub.nx.sys"}}
	r := httptest.NewRequest("POST", "https://accounts.nintendo.com/connect/1.0.0/authorize", nil)
	r.Header.Set("Authorization", "Bearer "+access)
	w := httptest.NewRecorder()
	na.Handle(w, r, []byte(form.Encode()))
	loc, err := w.Result().Location()
	if err != nil || w.Code != http.StatusFound {
		t.Fatalf("silent sign-in status %d", w.Code)
	}
	fields, err := url.ParseQuery(loc.Fragment)
	if err != nil || fields.Get("id_token") == "" {
		t.Fatal("missing HOME ID token")
	}
	profile, ok := e.svc.communityIdentity(t.Context(), fields.Get("id_token"))
	if !ok || profile.account != "acc-alice" {
		t.Fatal("issued HOME token did not resolve the selected player")
	}
}
