package main

// Switch Online (Lhub page, the badge feed, capi contexts) and the News halves of this
// adapter (forwarding to the news service, the topic push).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	accountv1 "github.com/openpak/account-api/openpak/account/v1"
	"nx-baas/internal/httpx"
	"nx-baas/internal/penne"
	"strings"
	"testing"
)

// The HOME Menu's NSO button opens <env>.nso.nintendo.net/<any path>: every path, the
// paywall launch included, gets the landing page with a way out.
func TestLhubPageServesAnyPath(t *testing.T) {
	s := linkedServer(t)
	s.locks().Source = &fakeBans{}
	for _, path := range []string{"/", "/lhub?src_app_id=0100000000001000", "/launch?from=paywall&type=lex&app_id=0100000000010000&location=x"} {
		rec := hostReq(s, "lp1.nso.nintendo.net", "GET", path, "", "")
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, "Everything is included") || !strings.Contains(body, "setAssign") || !strings.Contains(body, "endApplet") {
			t.Errorf("lhub %s = %d", path, rec.Code)
		}
	}
	// The page learns whose membership it shows.
	rec := hostReq(s, "lp1.nso.nintendo.net", "GET", "/_openpak/membership", naIDTokenFor(s), "")
	d := decodeBody(t, rec)
	if d["membership"] != "active" || d["signed_in"] != true {
		t.Errorf("membership = %s", rec.Body.String())
	}
}

// The voice-chat lobby: /lobby/ with the shim's query renders the page that sends the player to
// the app and leaves through the Lobby callback URL; the rest of the znc host is a recorded 404.
func TestZncLobbyPageLeavesThroughTheCallback(t *testing.T) {
	s := linkedServer(t)
	for _, path := range []string{"/lobby/", "/lobby/?app_id=0100000000010000&param=abc", "/lobby"} {
		rec := hostReq(s, "web-lp1.znc.srv.nintendo.net", "GET", path, "", "")
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, "Voice chat is on your phone") ||
			!strings.Contains(body, "/_openpak/voice") || !strings.Contains(body, "https://localhost/lobby/") {
			t.Errorf("lobby %s = %d", path, rec.Code)
		}
	}
	if rec := hostReq(s, "web-lp1.znc.srv.nintendo.net", "GET", "/other", "", ""); rec.Code != 404 {
		t.Errorf("znc /other = %d, want 404", rec.Code)
	}
}

// The lobby's room lookup names the console's core account to the website and passes its
// answer through; a console it can't name gets 401.
func TestZncLobbyVoiceAsksTheWebsiteForTheRoom(t *testing.T) {
	s := linkedServer(t)
	s.locks().Source = &fakeBans{}
	var asked string
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			w.WriteHeader(401)
			return
		}
		asked = r.URL.RawQuery
		w.Write([]byte(`{"code":"KX7P2Q","in_voice":2}`))
	}))
	defer web.Close()
	t.Setenv("WEBSITE_INTERNAL_URL", web.URL)
	t.Setenv("WEBSITE_INTERNAL_KEY", "k")

	if rec := hostReq(s, "web-lp1.znc.srv.nintendo.net", "GET", "/_openpak/voice?app_id=01003BC0000A0000", "", ""); rec.Code != 401 {
		t.Errorf("no token = %d, want 401", rec.Code)
	}
	rec := hostReq(s, "web-lp1.znc.srv.nintendo.net", "GET", "/_openpak/voice?app_id=01003BC0000A0000", naIDTokenFor(s), "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "KX7P2Q") {
		t.Fatalf("voice = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(asked, "account_id=acc-") || !strings.Contains(asked, "app_id=01003BC0000A0000") {
		t.Errorf("website asked %q", asked)
	}

	// Switch LobbyApplet/ShareApplet deliver a BAAS NSA id_token via
	// window.nx.system.setNsaIdTokenAvailableCallback(err, token), including for users
	// with no NaID recorded. Both Authorization: Bearer and raw Nintendo-Nsa-Id-Token work.
	u := s.Store.UserByPID(7)
	u.NaID = ""
	nsaTok := s.baasSvc().IDToken(u, nil, "Kiiya", nil)
	rec = hostReq(s, "web-lp1.znc.srv.nintendo.net", "GET", "/_openpak/voice?app_id=0100F8F0000A2000", nsaTok, "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "KX7P2Q") {
		t.Fatalf("voice with BAAS NSA id_token (empty NaID) = %d %s", rec.Code, rec.Body.String())
	}

	rawReq := httptest.NewRequest("GET", "https://web-lp1.znc.srv.nintendo.net/_openpak/voice?app_id=0100F8F0000A2000", nil)
	rawReq.Host = "web-lp1.znc.srv.nintendo.net"
	rawReq.Header.Set("Nintendo-Nsa-Id-Token", nsaTok)
	rawRec := httptest.NewRecorder()
	s.ServeHTTP(rawRec, rawReq)
	if rawRec.Code != 200 || !strings.Contains(rawRec.Body.String(), "KX7P2Q") {
		t.Fatalf("voice with raw Nintendo-Nsa-Id-Token = %d %s", rawRec.Code, rawRec.Body.String())
	}

	// Lobby page probes window.nx.system.setNsaIdTokenAvailableCallback and reports bridge diagnostics.
	page := hostReq(s, "web-lp1.znc.srv.nintendo.net", "GET", "/lobby/?app_id=0100F8F0000A2000", "", "")
	for _, want := range []string{"setNsaIdTokenAvailableCallback", "'system'", "credentials: 'same-origin'", "cb_err", "token_timeout"} {
		if !strings.Contains(page.Body.String(), want) {
			t.Errorf("lobby page missing %q", want)
		}
	}
	if diagRec := hostReq(s, "web-lp1.znc.srv.nintendo.net", "POST", "/_openpak/voice_diag", "", `{"event":"load","nx":true}`); diagRec.Code != 204 {
		t.Errorf("voice_diag = %d, want 204", diagRec.Code)
	}
}

// TestZncLobbyCookieAndDownstreamErrors verifies that a token header on GET /lobby/
// mints a scoped HttpOnly session cookie usable on /_openpak/voice (but not on BAAS),
// that locked accounts are still refused when presenting the cookie, and that an internal
// 401 from the website maps to 503 rather than clearing the console UI as a console 401.
func TestZncLobbyCookieAndDownstreamErrors(t *testing.T) {
	s := linkedServer(t)
	fb := &fakeBans{status: map[string]accountv1.AccountStatus{}}
	s.locks().Source = fb
	webStatus := http.StatusOK
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if webStatus != http.StatusOK {
			w.WriteHeader(webStatus)
			return
		}
		w.Write([]byte(`{"code":"AAAH4H","in_voice":1}`))
	}))
	defer web.Close()
	t.Setenv("WEBSITE_INTERNAL_URL", web.URL)
	t.Setenv("WEBSITE_INTERNAL_KEY", "k")

	u := s.Store.UserByPID(7)
	nsaTok := s.baasSvc().IDToken(u, nil, "Kiiya", nil)

	// Initial navigation carrying Nintendo-Nsa-Id-Token sets a scoped HttpOnly lobby cookie.
	navReq := httptest.NewRequest("GET", "https://web-lp1.znc.srv.nintendo.net/lobby/?app_id=0100F8F0000A2000", nil)
	navReq.Host = "web-lp1.znc.srv.nintendo.net"
	navReq.Header.Set("Nintendo-Nsa-Id-Token", nsaTok)
	navRec := httptest.NewRecorder()
	s.ServeHTTP(navRec, navReq)
	if navRec.Code != 200 {
		t.Fatalf("GET /lobby/ = %d", navRec.Code)
	}
	var lobbyCookie *http.Cookie
	for _, c := range navRec.Result().Cookies() {
		if c.Name == "openpak_lobby" {
			lobbyCookie = c
			break
		}
	}
	if lobbyCookie == nil {
		t.Fatal("GET /lobby/ with NSA token did not set openpak_lobby cookie")
	}
	if !lobbyCookie.HttpOnly || !lobbyCookie.Secure || lobbyCookie.SameSite != http.SameSiteStrictMode || lobbyCookie.Path != "/_openpak/" {
		t.Errorf("unexpected cookie attributes: %+v", lobbyCookie)
	}

	// Subsequent /_openpak/voice with cookie only (no Authorization header) succeeds.
	voiceReq := httptest.NewRequest("GET", "https://web-lp1.znc.srv.nintendo.net/_openpak/voice?app_id=0100F8F0000A2000", nil)
	voiceReq.Host = "web-lp1.znc.srv.nintendo.net"
	voiceReq.AddCookie(lobbyCookie)
	voiceRec := httptest.NewRecorder()
	s.ServeHTTP(voiceRec, voiceReq)
	if voiceRec.Code != 200 || !strings.Contains(voiceRec.Body.String(), "AAAH4H") {
		t.Fatalf("voice with lobby cookie = %d %s", voiceRec.Code, voiceRec.Body.String())
	}

	// The lobby cookie JWT must never be spendable as a BAAS bearer, BAAS id_token, or ZNC token.
	if _, ok := s.PIDForIDToken(lobbyCookie.Value); ok {
		t.Fatal("lobby cookie JWT was accepted as a BAAS id_token")
	}
	baasReq := httptest.NewRequest("GET", "https://e0d67c509fb203858ebcb2fe3f88c2aa.baas.nintendo.com/1.0.0/users/me", nil)
	baasReq.Header.Set("Authorization", "Bearer "+lobbyCookie.Value)
	if s.BearerUser(baasReq) != nil {
		t.Fatal("lobby cookie JWT was accepted as a BAAS bearer token")
	}
	zncRec := hostReq(s, "api-lp1.znc.srv.nintendo.net", "POST", "/v1/NX/joinRoom", lobbyCookie.Value, `{"requestId":1,"parameter":{"sessionId":1}}`)
	if !strings.Contains(zncRec.Body.String(), `"status":9403`) {
		t.Fatalf("lobby cookie JWT accepted by ZNC API: %d %s", zncRec.Code, zncRec.Body.String())
	}

	// Internal 401 from the website maps to 503, not 401.
	webStatus = http.StatusUnauthorized
	misconfRec := httptest.NewRecorder()
	s.ServeHTTP(misconfRec, voiceReq)
	if misconfRec.Code != http.StatusServiceUnavailable {
		t.Errorf("website 401 mapped to %d, want 503", misconfRec.Code)
	}
	webStatus = http.StatusOK

	// Banning the account immediately revokes an already-issued lobby cookie.
	fb.set(7, accountv1.AccountStatus_ACCOUNT_STATUS_BANNED)
	s.locks().Forget(fb.AccountFor(7))
	banRec := httptest.NewRecorder()
	s.ServeHTTP(banRec, voiceReq)
	if banRec.Code != http.StatusUnauthorized {
		t.Errorf("banned account with lobby cookie = %d, want 401", banRec.Code)
	}
}

// The Switch Online pages' feature icons are served from the binary.
func TestLhubIconsAreServed(t *testing.T) {
	s := linkedServer(t)
	for _, n := range []string{"online", "cloud", "app", "consoles", "faq", "help"} {
		rec := hostReq(s, "lp1.nso.nintendo.net", "GET", "/_openpak/icon/"+n+".png", "", "")
		if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" {
			t.Errorf("icon %s = %d", n, rec.Code)
		}
	}
	if rec := hostReq(s, "lp1.nso.nintendo.net", "GET", "/_openpak/icon/../../main.go", "", ""); rec.Code != 404 {
		t.Errorf("path escape = %d, want 404", rec.Code)
	}
}

// The badge feed answers an empty collection rather than the catch-all 404.
func TestNsoEventsFeedAnswersEmpty(t *testing.T) {
	s := linkedServer(t)
	rec := hostReq(s, "fw-api.lp1.nso.nintendo.net", "POST", "/v1/events", "", `{"country_codes":["GB"]}`)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Errorf("events = %d %s", rec.Code, rec.Body.String())
	}
}

// OpenPak sells no tiers: the Expansion Pack context is active like the base plan.
func TestCapiMembershipsAnswerExpansionPackActive(t *testing.T) {
	s := dauthServer(t)
	rec := hostReq(s, "capi.lp1.op2.nintendo.net", "GET", "/v1/users/0123456789abcdef/memberships", "", "")
	var got struct {
		Items []struct {
			Context    string `json:"context"`
			Membership struct {
				Active bool `json:"active"`
			} `json:"membership"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Items) != 2 {
		t.Fatalf("memberships = %s", rec.Body.String())
	}
	for _, it := range got.Items {
		if !it.Membership.Active {
			t.Errorf("context %q is inactive", it.Context)
		}
	}
}

// ---------- news ----------

// The push is an internal route: without the key it is refused; with it, nx-penne gets one
// topic message for the subscribed topic, carrying the revision as a string (bcat ignores a
// bare number), and the console-facing counts are nx-penne's.
func TestNewsPushNeedsTheKeyAndGoesToPenne(t *testing.T) {
	t.Setenv("NX_INTERNAL_KEY", "test-internal-key")
	srv, got := fakeNxPenne(t)
	s := testServer(t)
	s.Penne = penne.NewRemote(srv.URL)

	body := `{"topic_id":"OpenPak_News","revision":7,"wait_range":600}`
	if w := do(t, s, "POST", "/internal/news/push", "", body); w.Code != http.StatusUnauthorized {
		t.Fatalf("push without the key = %d, want 401", w.Code)
	}
	w := identityDo(t, s, "POST", "/internal/news/push", body)
	if w.Code != 200 {
		t.Fatalf("push = %d %s", w.Code, w.Body.String())
	}
	if d := decodeBody(t, w); d["topic"] != "OpenPak_News" || d["subscribers"] != float64(2) || d["delivered"] != float64(1) {
		t.Errorf("push reply = %s", w.Body.String())
	}
	c := expectCall(t, got, "/internal/penne/topic-messages")
	if httpx.Str(c.body, "topic") != "openpak_news" || httpx.Str(c.body, "name") != "news" || httpx.Str(c.body, "receivers") != penne.NewsReceiverToken {
		t.Fatalf("topic message = %v", c.body)
	}
	msg := httpx.Str(c.body, "body")
	for _, want := range []string{`"type":"news"`, `"topic_id":"OpenPak_News"`, `"revision":"7"`, `"wait_range":600`} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %s lacks %s", msg, want)
		}
	}

	// "subscription" names the Penne topic when it differs from the News topic id.
	identityDo(t, s, "POST", "/internal/news/push", `{"topic_id":"openpak_news","revision":8,"subscription":"nx_data_0100000000010000"}`)
	if c := expectCall(t, got, "/internal/penne/topic-messages"); httpx.Str(c.body, "topic") != "nx_data_0100000000010000" {
		t.Fatalf("subscription override = %v", c.body)
	}
}
