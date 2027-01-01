package services

// Nintendo Switch Online on the console's own terms: the HOME Menu button and its badge.
//
// The button is Lhub. qlaunch's launch sequence (StPrefetchEPrivacy, StPrefetchNaIdToken,
// StPsel, StLhub) ends in systemWeb, whose Lhub usage opens https://<env>.nso.nintendo.net/
// <path>?src_app_id=… with a referer and tags the session NsoApplet [firmware, systemWeb
// ShimUsageLhub::overwriteInternalArgs]. playerSelect's paywall opens the same host at
// launch?from=paywall&type=lex|basic&app_id=…&location=… [firmware, playerSelect
// StCheckPaywall]. Before this file every one of those requests hit the catch-all 404, so
// the button opened an error page.
//
// OpenPak sells nothing: every account has the base plan and the Expansion Pack (main.go's
// capi answers), so this page says that and closes. The Lhub start path is still a hardware
// question, so any path renders the page and the request is logged in full.
//
// The badge: bcat's NxLHub client POSTs fw-api.<env>.nso.nintendo.net/v1/events for the red
// dot's events [firmware, bcat]. Its body and reply are built and read without string
// literals, so neither is recovered. The reply here is an empty collection — "you have no
// events" is true — and the full request is logged so a console writes the specification.
// This is unconfirmed: if the console rejects it, the badge simply stays off.
//
// The voice-chat lobby is a third web page. systemWeb's Lobby usage opens
// https://web-<env>.znc.srv.nintendo.net/lobby/ with the calling title's app_id (and a
// "param" when the caller passed one), tags the session LobbyApplet, sets
// https://localhost/lobby/ as the callback URL and https://web-<env>.znc.srv.nintendo.net/
// as the only prefix allowed to reach it [firmware, systemWeb ShimUsageLobby::
// overwriteInternalArgs, 0x85c65c; the shop shim passes eshop:// through the same two
// setters]. So the page ends the applet by navigating to the callback URL. OpenPak has no
// voice chat, so the page says so and offers that way out.

import (
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"nx-baas/internal/core"
	"nx-baas/internal/httpx"
	"nx-baas/internal/nxaccount"
	"nx-baas/internal/token"
	"nx-baas/redact"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	lobbyCookieName   = "openpak_lobby"
	lobbyCookieIssuer = "https://web-lp1.znc.srv.nintendo.net"
	lobbyCookieType   = "lobby_session"
	lobbyCookieTTL    = 15 * time.Minute
)

func (s *Service) NSO(w http.ResponseWriter, r *http.Request, body []byte) {
	host, p := httpx.HostOf(r), r.URL.Path
	if strings.HasPrefix(host, "fw-api.") {
		// Logged in full whatever the path: the body is the unrecovered half.
		httpx.Dump(r, body, "!! NSO fw-api (events shape unrecovered; answering an empty collection)")
		if p == "/v1/events" {
			writeJSONValue(w, 200, []any{})
			return
		}
		httpx.WriteJSON(w, 404, map[string]any{"status": 404, "title": "not found"})
		return
	}
	if strings.HasPrefix(p, "/_openpak/icon/") {
		// The feature icons of the Switch Online pages (assets/nso).
		b, err := nsoIcons.ReadFile("assets/nso/" + path.Base(p))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Write(b)
		return
	}
	if p == "/_openpak/membership" {
		s.nsoMembership(w, r)
		return
	}
	if p == "/_openpak/chat" || strings.HasPrefix(p, "/_openpak/chat/") {
		s.nsoChat(w, r, body)
		return
	}
	if p == "/_openpak/rewards" || strings.HasPrefix(p, "/_openpak/rewards/") {
		s.nsoRewards(w, r, body)
		return
	}
	if p == "/_openpak/diag" && r.Method == http.MethodPost {
		// What the page saw (the keys L and R send, gamepad buttons): logged, nothing kept.
		log.Printf("[nso] page diag: %d bytes", len(body))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if p == "/favicon.ico" {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	s.tryMintLobbyCookie(w, r)
	log.Printf("[nso] lhub %s %s%s src_app_id=%q from=%q type=%q app_id=%q referer=%q ua=%q",
		r.Method, host, redact.Path(p), redact.IDs(q.Get("src_app_id")), redact.IDs(q.Get("from")), redact.IDs(q.Get("type")), redact.IDs(q.Get("app_id")),
		redact.Link(r.Referer()), redact.IDs(r.UserAgent()))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, lhubPage)
}

// zncLobby answers web-<env>.znc.srv.nintendo.net: the voice-chat lobby page under
// /lobby/, a recorded 404 for anything else on the host.
func (s *Service) ZncLobby(w http.ResponseWriter, r *http.Request, body []byte) {
	p := r.URL.Path
	if p == "/_openpak/voice" {
		s.lobbyVoice(w, r)
		return
	}
	if p == "/_openpak/voice_diag" && r.Method == http.MethodPost {
		// Bridge diagnostics from lobby.html (namespace keys and status only, never tokens).
		if len(body) > 2048 {
			body = body[:2048]
		}
		log.Printf("[nso] znc lobby diag: %s", redact.IDs(string(body)))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if p != "/lobby" && !strings.HasPrefix(p, "/lobby/") {
		httpx.Dump(r, body, "!! UNHANDLED znc (only /lobby/ is known)")
		httpx.WriteJSON(w, 404, map[string]any{"status": 404, "title": "not found"})
		return
	}
	q := r.URL.Query()
	hasAuth := r.Header.Get("Authorization") != ""
	hasNSA := r.Header.Get("Nintendo-Nsa-Id-Token") != ""
	cookieSet := s.tryMintLobbyCookie(w, r)
	log.Printf("[nso] znc lobby %s %s%s app_id=%q param=%q ua=%q auth=%t nsa_hdr=%t cookie_set=%t -> OpenPak voice chat lobby",
		r.Method, httpx.HostOf(r), redact.Path(p), redact.IDs(q.Get("app_id")), redact.IDs(q.Get("param")), redact.IDs(r.UserAgent()),
		hasAuth, hasNSA, cookieSet)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, lobbyPage)
}

// lobbyVoice is the lobby page's room lookup: the console's account from its NA or NSA id token
// (or the short-lived lobby session cookie minted from GET /lobby/), then the website's answer
// for that account's game room, passed through unchanged (200 room, 404 in no room). 401 when
// the console can't be named; 503 when the website is not configured, unreachable, or rejects
// our internal key.
func (s *Service) lobbyVoice(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	account, _, reason := s.lobbyIdentity(r)
	if account == "" {
		_, cookieErr := r.Cookie(lobbyCookieName)
		log.Printf("[nso] lobby voice: 401 %s (auth=%t nsa_hdr=%t cookie=%t)",
			reason, r.Header.Get("Authorization") != "", r.Header.Get("Nintendo-Nsa-Id-Token") != "", cookieErr == nil)
		httpx.WriteJSON(w, 401, map[string]any{"status": 401, "title": "who is this console?"})
		return
	}
	base, key := strings.TrimRight(httpx.Getenv("WEBSITE_INTERNAL_URL", ""), "/"), httpx.Getenv("WEBSITE_INTERNAL_KEY", "")
	if base == "" || key == "" {
		httpx.WriteJSON(w, 503, map[string]any{"status": 503, "title": "voice chat is not configured"})
		return
	}
	u := base + "/internal/voice/room?" + url.Values{"account_id": {account}, "app_id": {r.URL.Query().Get("app_id")}}.Encode()
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u, nil)
	if err != nil {
		httpx.WriteJSON(w, 503, map[string]any{"status": 503, "title": "voice chat unavailable"})
		return
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		log.Printf("[nso] lobby voice: website unreachable: %v", redact.Err(err))
		httpx.WriteJSON(w, 503, map[string]any{"status": 503, "title": "voice chat unavailable"})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		log.Printf("[nso] lobby voice: website rejected internal request (status=%d)", resp.StatusCode)
		httpx.WriteJSON(w, 503, map[string]any{"status": 503, "title": "voice chat unavailable"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, io.LimitReader(resp.Body, 64<<10))
}

func hasLobbyCredential(r *http.Request) bool {
	return r.Header.Get("Authorization") != "" || r.Header.Get("Nintendo-Nsa-Id-Token") != ""
}

func (s *Service) tryMintLobbyCookie(w http.ResponseWriter, r *http.Request) bool {
	if !hasLobbyCredential(r) && r.Header.Get("Nintendo-Account-Id") == "" {
		return false
	}
	account, pid, _ := s.lobbyIdentity(r)
	return s.updateLobbyCookie(w, r, account, pid)
}

// Clear the previous player's cookie on rejection so a later request without
// a credential cannot silently restore that player's membership.
func (s *Service) updateLobbyCookie(w http.ResponseWriter, r *http.Request, account string, pid uint64) bool {
	cookie := &http.Cookie{
		Name:     lobbyCookieName,
		Path:     "/_openpak/",
		HttpOnly: true,
		Secure:   r.TLS != nil || strings.EqualFold(r.URL.Scheme, "https"),
		SameSite: http.SameSiteStrictMode,
	}
	if account != "" && pid != 0 {
		if !hasLobbyCredential(r) {
			return false
		}
		if tok := s.mintLobbyCookie(pid); tok != "" {
			cookie.Value = tok
			cookie.MaxAge = int(lobbyCookieTTL.Seconds())
			http.SetCookie(w, cookie)
			return true
		}
	}
	if _, err := r.Cookie(lobbyCookieName); err == nil {
		cookie.MaxAge = -1
		http.SetCookie(w, cookie)
	}
	return false
}

func (s *Service) mintLobbyCookie(pid uint64) string {
	if s.Key == nil || pid == 0 {
		return ""
	}
	now := time.Now().Unix()
	return token.SignJWT(
		map[string]any{"alg": "RS256", "typ": "JWT", "kid": s.AccKid},
		map[string]any{
			"iss": lobbyCookieIssuer,
			"sub": strconv.FormatUint(pid, 10),
			"typ": lobbyCookieType,
			"iat": now,
			"exp": now + int64(lobbyCookieTTL.Seconds()),
		},
		s.Key,
	)
}

// lobbyAccount resolves the core account id for /_openpak/voice from an NA id token,
// a BAAS NSA id token, or the scoped lobby session cookie minted on GET /lobby/.
// Locked accounts are refused.
func (s *Service) lobbyAccount(r *http.Request) string {
	account, _, _ := s.lobbyIdentity(r)
	return account
}

func (s *Service) lobbyIdentity(r *http.Request) (account string, pid uint64, reason string) {
	var baasUID string
	sawCred := hasLobbyCredential(r)
	if s.Key != nil && s.Store != nil {
		headerID := r.Header.Get("Nintendo-Account-Id")
		for _, h := range []string{"Authorization", "Nintendo-Nsa-Id-Token"} {
			raw := strings.TrimSpace(r.Header.Get(h))
			raw = strings.TrimPrefix(raw, "Bearer ")
			if raw == "" {
				continue
			}
			claims, err := token.ParseJWT(raw, &s.Key.PublicKey)
			if err != nil {
				continue
			}
			exp, ok := claims["exp"].(float64)
			if !ok || int64(exp) <= time.Now().Unix() {
				continue
			}
			iss := httpx.Str(claims, "iss")
			typ := httpx.Str(claims, "typ")
			sub := httpx.Str(claims, "sub")
			switch {
			case iss == core.BaasIssuer && typ == "id_token":
				if u := s.Store.User(sub); u != nil && u.PID != 0 {
					if headerID != "" && u.NaID != "" && headerID != u.NaID {
						return "", 0, "header_mismatch"
					}
					pid = u.PID
					baasUID = u.ID
				}
			case iss == core.NaIssuer && typ == "" && sub != "":
				if headerID != "" && headerID != sub {
					return "", 0, "header_mismatch"
				}
				if p := s.Store.PIDForNA(sub); p != 0 {
					pid = p
					if u := s.Store.UserByPID(p); u != nil {
						baasUID = u.ID
					}
				}
			}
			if pid != 0 {
				break
			}
		}
	}
	// An explicit credential takes precedence over a previous player's cookie,
	// including when that credential is expired or invalid.
	if pid == 0 && !sawCred && s.Key != nil {
		if c, err := r.Cookie(lobbyCookieName); err == nil && c.Value != "" {
			sawCred = true
			if claims, err := token.ParseJWT(c.Value, &s.Key.PublicKey); err == nil {
				exp, ok := claims["exp"].(float64)
				if ok && int64(exp) > time.Now().Unix() &&
					httpx.Str(claims, "iss") == lobbyCookieIssuer &&
					httpx.Str(claims, "typ") == lobbyCookieType {
					if p, err := strconv.ParseUint(httpx.Str(claims, "sub"), 10, 64); err == nil && p != 0 {
						if requested := r.Header.Get("Nintendo-Account-Id"); requested != "" && (s.Store == nil || s.Store.PIDForNA(requested) != p) {
							return "", 0, "header_mismatch"
						}
						pid = p
						if s.Store != nil {
							if u := s.Store.UserByPID(p); u != nil {
								baasUID = u.ID
							}
						}
					}
				}
			}
		}
	}
	if pid == 0 {
		if !sawCred {
			return "", 0, "no_token"
		}
		return "", 0, "bad_token"
	}
	if s.Locks != nil && s.Locks.Src() != nil {
		account = s.Locks.Src().AccountFor(pid)
	}
	if account == "" {
		if b, ok := s.Acct.(interface{ AccountFor(uint64) string }); ok {
			account = b.AccountFor(pid)
		}
	}
	if account == "" && baasUID != "" {
		if b, ok := s.Acct.(interface{ AccountForBaas(string) (string, bool) }); ok {
			if a, ok := b.AccountForBaas(baasUID); ok {
				account = a
			}
		}
	}
	if account == "" {
		return "", 0, "no_account"
	}
	if s.Locks != nil && s.Locks.AccountLock(account) != "" {
		return "", 0, "locked"
	}
	return account, pid, ""
}

// nsoMembership tells the page whose membership it is showing. The status itself is the
// same for everyone; the name is what makes the page answer "am I covered?".
func (s *Service) nsoMembership(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"membership": "active", "plans": []string{"default", "ex"}}
	account, pid, _ := s.lobbyIdentity(r)
	out["signed_in"] = account != ""
	s.updateLobbyCookie(w, r, account, pid)
	if account != "" {
		if s.Store != nil {
			if u := s.Store.UserByPID(pid); u != nil {
				out["nickname"] = u.Nickname
			}
		}
	}
	httpx.WriteJSON(w, 200, out)
}

// writeJSONValue is writeJSON for a reply whose top level is not an object.
func writeJSONValue(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprint(w, mustJSON(v))
}

//go:embed assets/nso/*.png
var nsoIcons embed.FS

// lhubPage is the Switch Online landing page, laid out like Nintendo's: an all-blue page
// with the OpenPak Online mark on the left, the page's content on the right, dots between
// L and R, and one wide button at the bottom. L and R move between the pages. The console
// draws the button hints itself (footerJS keeps them to Confirm and Back).
var lhubPage = `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8">` +
	`<meta name="viewport" content="width=1280,initial-scale=1,maximum-scale=1,user-scalable=no"><title>OpenPak Online</title>` +
	`<style>` + lhubCSS + `</style></head><body>` +
	`<button class="side l" id="prev" tabindex="-1">‹</button><button class="side r" id="next" tabindex="-1">›</button>` +
	`<div class="wrap"><div class="left" id="left"><p class="tag" id="tag">Everything is included</p>` +
	`<div class="mark"><img src="` + nxaccount.LogoDataURI + `" alt=""><span>ONLINE</span></div>` +
	`<p class="sub">OpenPak Online</p><div class="actions"><button class="guide" id="guide">Complete Guide</button>` +
	`<button class="guide alt" id="messages">Messages</button></div>` +
	`<p class="who" id="status">Membership active · included</p></div>` +
	`<div class="right" id="page"></div></div>` +
	`<div class="dots"><span class="lr">‹ <b>L</b></span><span id="dots"></span><span class="lr"><b>R</b> ›</span></div>` +
	`<button class="cta" id="cta">Membership active — nothing to buy</button>` +
	`<script>` + shopBridgeJS + footerJS + lhubJS + `</script></body></html>`

const lhubCSS = `
/* Relay tokens shared with the website. Viewport units adapt to the console browser. */
:root{color-scheme:light dark;--paper:#f5f7f9;--paper-2:#e7ecf3;--raised:#ffffff;--sunk:#dde4ee;--ink:#142938;--ink-2:#334155;--muted:#506374;--faint:#8c99ad;
--line:#dce3ed;--line-2:#c2ccdb;--cursor:#007d79;--cursor-2:#53d3c4;
--accent:#006e6a;--accent-2:#007d79;--accent-weak:#e0f5f1;--accent-line:#a6dcd5;--on-accent:#fff;
--ok:#0d8a4b;--ok-weak:#e3f7ec;--ok-line:#a7e3c3;--bad:#dc2626;--bad-weak:#feecec;--bad-line:#f7bcbc;
--warn:#b45309;--warn-weak:#fef5e1;--warn-line:#f5d694;
--shadow-sm:0 1px 2px rgba(15,23,42,.05);--shadow:0 1px 2px rgba(15,23,42,.05),0 8px 20px -10px rgba(15,23,42,.18)}
@media (prefers-color-scheme:dark){:root{--paper:#0b1c29;--paper-2:#151c28;--raised:#142938;--sunk:#0a0e15;--ink:#f1f5f9;--ink-2:#cbd5e1;--muted:#8b9bb2;--faint:#5f6f86;
--line:#243044;--line-2:#33435d;--cursor:#53d3c4;--cursor-2:#92ebdc;
--accent:#53d3c4;--accent-2:#92ebdc;--accent-weak:#103635;--accent-line:#24635f;--on-accent:#0b1c29;
--ok:#34d399;--ok-weak:#0f2c23;--ok-line:#1d5744;--bad:#fb7185;--bad-weak:#331620;--bad-line:#6b2638;
--warn:#fbbf24;--warn-weak:#33260f;--warn-line:#694c1a;
--shadow-sm:0 1px 2px rgba(0,0,0,.35);--shadow:0 2px 4px rgba(0,0,0,.32),0 10px 24px -10px rgba(0,0,0,.65)}}
*{box-sizing:border-box;-webkit-tap-highlight-color:transparent}
[hidden]{display:none!important}
html,body{margin:0;height:100%;overflow:hidden;background:var(--paper);color:var(--ink);-webkit-font-smoothing:antialiased;
font:2.9vh/1.5 "Inter",ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
body{display:flex;flex-direction:column}
button{font:inherit;color:inherit;cursor:pointer;touch-action:manipulation}
.wrap{flex:1;min-height:0;display:flex;align-items:center;padding:0 9vw}
.left{width:30vw;display:flex;flex-direction:column}
.tag{margin:0 0 1vh;font-size:2.2vh;font-weight:700;color:var(--muted)}
.mark{display:flex;align-items:center;gap:1.4vw}
.mark img{width:8vh;height:8vh;padding:1vh;border-radius:12px;background:var(--raised);box-shadow:var(--shadow)}
.mark span{font-size:9vh;font-weight:800;letter-spacing:-.035em;line-height:1;color:var(--accent)}
.sub{margin:1vh 0 3vh;font-weight:650;font-size:2.6vh;color:var(--ink-2)}
.actions{display:flex;flex-wrap:wrap;gap:1.2vw;align-items:center}
.guide{align-self:flex-start;min-height:8.4vh;padding:0 2.4vw;border-radius:999px;font-weight:650;font-size:2.7vh;color:var(--on-accent);
border:1px solid var(--accent);background:var(--accent);display:inline-flex;align-items:center;gap:.7vw}
.guide.alt{background:var(--raised);color:var(--ink);border:1px solid var(--line-2);box-shadow:var(--shadow-sm)}
.who{display:inline-flex;align-self:flex-start;align-items:center;gap:.6vw;margin:2.4vh 0 0;padding:.4vh 1vw;border-radius:999px;font-size:2vh;font-weight:650;
background:var(--ok-weak);border:1px solid var(--ok-line);color:var(--ok)}
.who::before{content:"";width:.9vh;height:.9vh;border-radius:50%;background:currentColor}
.right{flex:1;min-width:0;display:flex;flex-direction:column;justify-content:center;padding-left:2vw}
.right.full{padding:0 1vw}
.right.full.chat{height:100%;justify-content:flex-start;padding:3vh 1vw 1vh}
.grid{display:grid;grid-template-columns:repeat(3,1fr);gap:2.4vh 1.6vw}
.it{display:block;width:100%;min-height:26vh;background:var(--raised);border:1px solid var(--line);border-radius:20px;padding:2.4vh .6vw 2vh;text-align:center;box-shadow:var(--shadow-sm)}
.it .ico{display:block;width:12vh;height:12vh;margin:0 auto 1.4vh}
.it .t{font-size:2.7vh;font-weight:650;letter-spacing:-.01em}
h1{font-size:5vh;font-weight:750;letter-spacing:-.03em;line-height:1.1;margin:0 0 1.2vh;display:flex;align-items:center}
h1 .ico{width:6.4vh;height:6.4vh;margin-right:1.2vw}
.lead{margin:0 0 2.6vh;font-size:2.7vh;color:var(--ink-2)}
.rows{display:grid;grid-template-columns:1fr 1fr;gap:2.2vh 1.6vw}
.rows.one{grid-template-columns:1fr}
.row{background:var(--raised);border:1px solid var(--line);border-radius:16px;padding:1.8vh 1.6vw;text-align:left;box-shadow:var(--shadow-sm)}
.row b{display:block;font-size:2.8vh;font-weight:650;letter-spacing:-.01em;margin-bottom:.3vh}
.row span{font-size:2.4vh;color:var(--ink-2)}
.back{display:inline-flex;align-items:center;align-self:flex-start;min-height:8vh;margin:0 0 2vh;padding:0 2.4vw;border-radius:999px;font-weight:650;font-size:2.8vh;
background:var(--raised);color:var(--ink);border:1px solid var(--line-2);box-shadow:var(--shadow-sm)}
.url{font-weight:650;color:var(--accent)}
.dots{flex:none;display:flex;justify-content:center;align-items:center;gap:1.6vw;font-size:2.2vh;color:var(--muted);margin:0 0 1.8vh}
.dots b{display:inline-flex;align-items:center;justify-content:center;width:3.6vh;height:3vh;border:1px solid var(--line-2);border-radius:.8vh;font-size:1.7vh;color:var(--ink);background:var(--raised)}
/* A dot is a 6vh tap target around a 1.1vh mark: touch jumps straight to a page. */
#dots .d{display:inline-flex;align-items:center;justify-content:center;width:6vh;height:6vh;padding:0;border:0;background:none}
#dots i{display:block;width:1.1vh;height:1.1vh;border-radius:50%;background:var(--line-2)}
#dots .on i{width:3vh;border-radius:999px;background:var(--cursor)}
.cta{flex:none;align-self:center;width:62vw;min-height:9.4vh;margin:0 0 3vh;border-radius:999px;font-size:2.9vh;font-weight:600;
background:var(--accent);color:var(--on-accent);border:1px solid var(--accent)}
.side{position:absolute;top:40%;width:9vh;height:9vh;border-radius:50%;border:1px solid var(--line-2);background:var(--raised);font-size:5vh;line-height:1;box-shadow:var(--shadow-sm)}
.side:active,.it:active,.guide:active,.cta:active,.back:active,.msg-item:active,.msg-send:active,.msg-ref:active{background:var(--accent-weak)}
.side.l{left:2vw}.side.r{right:2vw}
/* Direct messages inbox and thread view (Relay tokens, D-pad + swkbd). */
.msg-wrap{flex:1;min-height:0;display:flex;flex-direction:column}
.msg-head{display:flex;align-items:center;justify-content:space-between;gap:1.5vw;margin:0 0 1.6vh}
.msg-head h1{margin:0;font-size:4.4vh;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.msg-ref{min-height:7vh;padding:0 2vw;border-radius:999px;font-size:2.4vh;font-weight:650;background:var(--raised);color:var(--ink);border:1px solid var(--line-2);box-shadow:var(--shadow-sm);flex:none}
.msg-hint{margin:0 0 1.4vh;font-size:2.1vh;color:var(--muted)}
.msg-state{background:var(--raised);border:1px solid var(--line);border-radius:16px;padding:3vh 2vw;font-size:2.6vh;color:var(--ink-2);box-shadow:var(--shadow-sm)}
.msg-state.err{background:var(--bad-weak);border-color:var(--bad-line);color:var(--bad)}
.msg-list{flex:1;min-height:0;overflow-y:auto;display:flex;flex-direction:column;gap:1.4vh;padding:4px 6px}
.msg-item{display:flex;align-items:center;gap:1.4vw;width:100%;background:var(--raised);border:1px solid var(--line);border-radius:16px;padding:1.8vh 1.8vw;text-align:left;box-shadow:var(--shadow-sm)}
.msg-dot{width:1.4vh;height:1.4vh;border-radius:50%;background:var(--cursor);flex:none}
.msg-dot.off{visibility:hidden}
.msg-meta{flex:1;min-width:0}
.msg-top{display:flex;align-items:baseline;justify-content:space-between;gap:1vw}
.msg-name{font-size:2.7vh;font-weight:700;color:var(--ink);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.msg-time{font-size:2vh;color:var(--muted);flex:none}
.msg-prev{font-size:2.3vh;color:var(--ink-2);overflow:hidden;text-overflow:ellipsis;white-space:nowrap;margin-top:.2vh}
.msg-log{flex:1;min-height:0;overflow-y:auto;display:flex;flex-direction:column;gap:1.4vh;padding:1vh .6vw}
.msg-bub{max-width:74%;background:var(--raised);border:1px solid var(--line);border-radius:18px;padding:1.4vh 1.6vw;align-self:flex-start;box-shadow:var(--shadow-sm);word-break:break-word}
.msg-bub.mine{align-self:flex-end;background:var(--accent-weak);border-color:var(--accent-line)}
.msg-txt{font-size:2.5vh;line-height:1.35;color:var(--ink);white-space:pre-wrap}
.msg-at{font-size:1.8vh;color:var(--muted);margin-top:.4vh;text-align:right}
.msg-err{margin:0 0 1vh;padding:1vh 1.4vw;border-radius:12px;font-size:2.2vh;background:var(--bad-weak);border:1px solid var(--bad-line);color:var(--bad)}
.msg-form{flex:none;display:flex;gap:1.2vw;align-items:center;padding:1.2vh 0 0}
.msg-in{flex:1;min-width:0;min-height:8vh;padding:0 1.8vw;border-radius:999px;font:inherit;font-size:2.6vh;color:var(--ink);background:var(--raised);border:1px solid var(--line-2)}
.msg-send{flex:none;min-height:8vh;padding:0 2.8vw;border-radius:999px;font-size:2.6vh;font-weight:700;background:var(--accent);color:var(--on-accent);border:1px solid var(--accent)}
.msg-send:disabled{opacity:.55}
/* The selection cursor: a gap in the page's own colour, then the cyan ring. The D-pad moves focus, so
   :focus is what the player sees as the cursor; hover selects for a pointer. It breathes between two
   cyans where motion is welcome, and is a static ring where the browser cannot say. */
.it:hover,.it:focus,.row:hover,.row:focus,.guide:hover,.guide:focus,.cta:hover,.cta:focus,.back:hover,.back:focus,.msg-item:hover,.msg-item:focus,.msg-in:focus,.msg-send:hover,.msg-send:focus,.msg-ref:hover,.msg-ref:focus{outline:none;box-shadow:0 0 0 3px var(--paper),0 0 0 7px var(--cursor)}
@keyframes breathe{50%{box-shadow:0 0 0 3px var(--paper),0 0 0 7px var(--cursor-2)}}
@media (prefers-reduced-motion:no-preference){.it:hover,.it:focus,.row:hover,.row:focus,.guide:hover,.guide:focus,.cta:hover,.cta:focus,.back:hover,.back:focus,.msg-item:hover,.msg-item:focus,.msg-in:focus,.msg-send:hover,.msg-send:focus,.msg-ref:hover,.msg-ref:focus{animation:breathe 1.6s ease-in-out infinite}}
@media (prefers-color-scheme:dark){.it,.row,.msg-item,.msg-state,.msg-bub{border-color:transparent}}
`

const lhubJS = `
(function(){
function param(k){var m=location.search.match(new RegExp('[?&]'+k+'=([^&]*)'));return m?decodeURIComponent(m[1]):'';}
function $(id){return document.getElementById(id);}
function ic(name){return '<img class="ico" src="/_openpak/icon/'+name+'.png" alt="">';}
function it(name,t,go){return '<button class="it" data-go="'+go+'">'+ic(name)+'<span class="t">'+t+'</span></button>';}
function row(h,p){return '<div class="row" tabindex="0"><b>'+h+'</b><span>'+p+'</span></div>';}
var PAGES=[
 {tag:'Everything is included',h:'<div class="grid">'+
  it('online','Online Play',1)+it('cloud','Save Data Cloud',2)+it('app','Smartphone App',3)+
  it('consoles','Across Consoles',4)+it('faq','Questions',5)+it('help','Help &amp; Guides',6)+'</div>'},
 {tag:'Play together',h:'<h1>'+ic('online')+'Online Play</h1><p class="lead">OpenPak runs its own servers for the games it supports.</p><div class="rows">'+
  row('Matchmaking and rooms','Random matches, private rooms and invites, as the game offers them.')+
  row('Rankings and events','Leaderboards and events where the game has them.')+
  row('Supported games','The list and what works in each: <span class="url">openpak.org/titles</span>')+
  row('Fair play','Reports and bans apply across the whole network.')+'</div>'},
 {tag:'Never lose progress',h:'<h1>'+ic('cloud')+'Save Data Cloud</h1><p class="lead">Your saves, kept safe on the OpenPak servers.</p><div class="rows">'+
  row('Automatic backup','Saves of supported games go to your OpenPak account.')+
  row('Restore anywhere','Download a save to another console on the same account.')+
  row('See them on your phone','The OpenPak app and openpak.org list your saves.')+
  row('Only yours','Saves belong to your account and are never shared.')+'</div>'},
 {tag:'OpenPak in your pocket',h:'<h1>'+ic('app')+'Smartphone App</h1><p class="lead">Get it at <span class="url">openpak.org/app</span> and sign in with your OpenPak account.</p><div class="rows">'+
  row('Voice chat','Talk with the players in your game room, or friends by room code.')+
  row('Friends','Requests, invitations and who is playing what, on every console.')+
  row('Messages','Chat with friends from your phone.')+
  row('Help','Open a ticket and read the replies.')+'</div>'},
 {tag:'One network',h:'<h1>'+ic('consoles')+'Across Consoles</h1><p class="lead">One account and one friend list for Nintendo consoles old and new.</p><div class="rows">'+
  row('Nintendo Switch','Online play, friends, eShop, News and Save Data Cloud.')+
  row('Wii U and 3DS','Online play, friends, posts and chat.')+
  row('Wii and DS','Nintendo Wi-Fi Connection games online again.')+
  row('Emulators','Supported emulators join the same network as consoles.')+'</div>'},
 {tag:'Good to know',h:'<h1>'+ic('faq')+'Questions</h1><div class="rows one">'+
  row('Does it cost anything?','No. Everything is included with a free OpenPak account.')+
  row('Is OpenPak made by Nintendo?','No. OpenPak is independent and not affiliated with Nintendo.')+
  row('Which games work online?','See openpak.org/titles for the list and what works in each.')+
  row('Can I use my Nintendo Account?','OpenPak uses its own accounts. Link your console to yours to play.')+'</div>'},
 {tag:'We are here to help',h:'<h1>'+ic('help')+'Help &amp; Guides</h1><p class="lead">Guides and support live on openpak.org.</p><div class="rows">'+
  row('Guides','Setting up a console and getting online: <span class="url">openpak.org/help</span>')+
  row('Contact support','Open a ticket at openpak.org/help or in the app.')+
  row('Service status','Is something down? <span class="url">status.openpak.org</span>')+
  row('About OpenPak','Rules and privacy: <span class="url">openpak.org</span>')+'</div>'},
 {tag:'Direct messages',chat:true,h:''}
];
var MSG_PAGE=PAGES.length-1;
var cur=0;
var authTok='';
var chatPeer=null;
var chatConvs=[];
var chatTimer=null;
function esc(s){return String(s==null?'':s).replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;').replace(/"/g,'&quot;');}
function fmtTime(iso){
 if(!iso){return '';}
 var d=new Date(iso); if(isNaN(d.getTime())){return '';}
 var now=new Date();
 if(d.toDateString()===now.toDateString()){
  var hh=d.getHours(),mm=d.getMinutes();
  return (hh<10?'0':'')+hh+':'+(mm<10?'0':'')+mm;
 }
 return (d.getMonth()+1)+'/'+(d.getDate());
}
function chatHeaders(json){
 var h={};
 if(authTok){h['Authorization']='Bearer '+authTok;}
 if(json){h['Content-Type']='application/json';}
 return h;
}
function chatStop(){if(chatTimer){clearInterval(chatTimer);chatTimer=null;}}
function chatBack(){
 if(cur===MSG_PAGE&&chatPeer){chatPeer=null;renderChat();return true;}
 if(cur){go(0);return true;}
 return false;
}
function renderChat(){
 chatStop();
 if(cur!==MSG_PAGE){return;}
 var p=$('page');
 if(!chatPeer){
  p.innerHTML='<button class="back" id="back" type="button">‹ OpenPak Online</button>'+
   '<div class="msg-wrap"><div class="msg-head"><h1>Messages</h1><button class="msg-ref" id="msg-ref" type="button">Refresh</button></div>'+
   '<p class="msg-hint">Tip: Enable openpak-msgd in Switch Patcher for mid-game message popups.</p>'+
   '<div id="msg-body" class="msg-state">Loading messages…</div></div>';
  $('back').addEventListener('click',function(){go(0);});
  $('msg-ref').addEventListener('click',loadConvs);
  $('msg-ref').focus();
  loadConvs();
  chatTimer=setInterval(function(){if(cur===MSG_PAGE&&!chatPeer){loadConvs(true);}},10000);
 } else {
  var title=chatPeer.username||chatPeer.peer_id;
  p.innerHTML='<button class="back" id="back" type="button">‹ Messages</button>'+
   '<div class="msg-wrap"><div class="msg-head"><h1>'+esc(title)+'</h1><button class="msg-ref" id="msg-ref" type="button">Refresh</button></div>'+
   '<div id="msg-err" class="msg-err" hidden></div>'+
   '<div id="msg-log" class="msg-log"><div class="msg-state">Loading conversation…</div></div>'+
   '<form class="msg-form" id="msg-form"><input class="msg-in" id="msg-input" type="text" maxlength="500" autocomplete="off" placeholder="Write a message…">'+
   '<button class="msg-send" id="msg-send" type="submit">Send</button></form></div>';
  $('back').addEventListener('click',function(){chatPeer=null;renderChat();});
  $('msg-ref').addEventListener('click',function(){loadThread(false);});
  $('msg-form').addEventListener('submit',sendReply);
  var inp=$('msg-input'); if(inp){inp.focus();}
  loadThread(true);
  chatTimer=setInterval(function(){if(cur===MSG_PAGE&&chatPeer){loadThread(false);}},5000);
 }
}
function loadConvs(silent){
 var box=$('msg-body'); if(!box){return;}
 if(!silent){box.className='msg-state';box.textContent='Loading messages…';}
 fetch('/_openpak/chat/conversations',{headers:chatHeaders(false),credentials:'same-origin',cache:'no-store'})
  .then(function(r){
   if(cur!==MSG_PAGE||chatPeer){return null;}
   if(r.status===503){box.className='msg-state err';box.textContent='Messages unavailable';chatStop();return null;}
   if(r.status===401){box.className='msg-state';box.textContent='Sign in on this console to read and send messages.';return null;}
   if(r.status===403){box.className='msg-state err';box.textContent='Messaging is unavailable for this account.';return null;}
   if(!r.ok){box.className='msg-state err';box.textContent='Could not load messages.';return null;}
   return r.json();
  })
  .then(function(list){
   if(!list||cur!==MSG_PAGE||chatPeer){return;}
   chatConvs=list;
   if(!list.length){
    box.className='msg-state';
    box.textContent='No direct messages yet. Start a conversation from the OpenPak app or website.';
    return;
   }
   box.className='msg-list';
   var html='';
   for(var i=0;i<list.length;i++){
    var c=list[i];
    html+='<button class="msg-item" type="button" data-idx="'+i+'">'+
     '<span class="msg-dot'+(c.unread?'':' off')+'"></span>'+
     '<div class="msg-meta"><div class="msg-top"><span class="msg-name">'+esc(c.username||c.peer_id)+'</span>'+
     '<span class="msg-time">'+esc(fmtTime(c.last_sent_at))+'</span></div>'+
     '<div class="msg-prev">'+esc(c.last_message||'')+'</div></div></button>';
   }
   box.innerHTML=html;
   var items=box.querySelectorAll('.msg-item');
   for(var j=0;j<items.length;j++){
    items[j].addEventListener('click',function(){
     var idx=+this.getAttribute('data-idx');
     if(chatConvs[idx]){chatPeer=chatConvs[idx];renderChat();}
    });
   }
   if(!silent&&items.length){items[0].focus();}
  })
  .catch(function(){
   if(cur===MSG_PAGE&&!chatPeer&&$('msg-body')&&!silent){
    $('msg-body').className='msg-state err';
    $('msg-body').textContent='Could not load messages.';
   }
  });
}
function loadThread(scrollEnd){
 var peer=chatPeer; var log=$('msg-log'); if(!peer||!log){return;}
 fetch('/_openpak/chat/conversations/'+encodeURIComponent(peer.peer_id)+'/messages?limit=30',{headers:chatHeaders(false),credentials:'same-origin',cache:'no-store'})
  .then(function(r){
   if(cur!==MSG_PAGE||!chatPeer||chatPeer.peer_id!==peer.peer_id){return null;}
   if(r.status===503){log.innerHTML='<div class="msg-state err">Messages unavailable</div>';chatStop();return null;}
   if(!r.ok){return null;}
   return r.json();
  })
  .then(function(msgs){
   if(!msgs||cur!==MSG_PAGE||!chatPeer||chatPeer.peer_id!==peer.peer_id){return;}
   var atBottom=scrollEnd||(log.scrollHeight-log.scrollTop-log.clientHeight<40);
   if(!msgs.length){
    log.innerHTML='<div class="msg-state">No messages yet. Say hello below!</div>';
    return;
   }
   var html='';
   for(var i=0;i<msgs.length;i++){
    var m=msgs[i];
    html+='<div class="msg-bub'+(m.mine?' mine':'')+'"><div class="msg-txt">'+esc(m.body)+'</div>'+
     '<div class="msg-at">'+esc(fmtTime(m.sent_at))+'</div></div>';
   }
   log.innerHTML=html;
   if(atBottom){log.scrollTop=log.scrollHeight;}
  })
  .catch(function(){});
}
function sendReply(e){
 e.preventDefault();
 var peer=chatPeer; var inp=$('msg-input'); var btn=$('msg-send'); var err=$('msg-err');
 if(!peer||!inp||!btn){return;}
 var text=(inp.value||'').replace(/^\s+|\s+$/g,'');
 if(!text){return;}
 if(err){err.hidden=true;err.textContent='';}
 btn.disabled=true;
 var h=chatHeaders(true);
 h['Idempotency-Key']='lhub-'+Date.now()+'-'+Math.random().toString(16).slice(2,10);
 fetch('/_openpak/chat/conversations/'+encodeURIComponent(peer.peer_id)+'/messages',{
  method:'POST',headers:h,credentials:'same-origin',body:JSON.stringify({body:text})
 })
  .then(function(r){
   btn.disabled=false;
   if(r.ok){inp.value='';loadThread(true);return;}
   return r.json().catch(function(){return {};}).then(function(d){
    if(err){err.textContent=(r.status===503?'Messages unavailable':(d&&d.error?d.error:'Could not send message.'));err.hidden=false;}
   });
  })
  .catch(function(){
   btn.disabled=false;
   if(err){err.textContent='Could not send message.';err.hidden=false;}
  });
}
function isTyping(){
 var a=document.activeElement;
 if(!a||!a.tagName){return false;}
 var t=a.tagName.toUpperCase();
 return t==='INPUT'||t==='TEXTAREA';
}
function report(o){try{fetch('/_openpak/diag',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(o)});}catch(e){}}
var last=0;
// One press can arrive twice (the footer's L/R and a key or gamepad event): the second is dropped.
function flip(d){var now=Date.now();if(now-last<250){return;}last=now;go(cur+d);}
function go(i){
 chatStop();
 cur=(i+PAGES.length)%PAGES.length;
 if(cur!==MSG_PAGE){chatPeer=null;}
 $('tag').textContent=PAGES[cur].tag;
 // The mark, the guide button and the wide button belong to the main page; a topic page gets the whole width.
 $('left').style.display=cur?'none':''; $('cta').style.display=cur?'none':'';
 $('page').className='right'+(cur?' full':'')+(cur===MSG_PAGE?' chat':'');
 var d='';for(var k=0;k<PAGES.length;k++){d+='<button class="d'+(k===cur?' on':'')+'" data-i="'+k+'" tabindex="-1" aria-label="Page '+(k+1)+'"><i></i></button>';} $('dots').innerHTML=d;
 if(cur===MSG_PAGE){renderChat();return;}
 $('page').innerHTML=(cur?'<button class="back" id="back" type="button">‹ OpenPak Online</button>':'')+PAGES[cur].h;
 var bk=$('back'); if(bk){bk.addEventListener('click',function(){go(0);});}
 var b=$('page').querySelectorAll('.it');
 for(var j=0;j<b.length;j++){b[j].addEventListener('click',function(){go(+this.getAttribute('data-go'));});}
 var f=$('page').querySelector('.it,.row'); if(f){f.focus();}
}
function leave(){
 if(nxCall('endApplet',[],null)){return;}
 try{window.close();}catch(e){}
 try{history.back();}catch(e){}
}
$('dots').addEventListener('click',function(e){var t=e.target;while(t&&t!==this&&!t.getAttribute('data-i')){t=t.parentNode;}if(t&&t!==this){go(+t.getAttribute('data-i'));}});
// Touch: swipe sideways to turn the page, like L and R.
var sx=0,sy=0;
document.addEventListener('touchstart',function(e){var t=e.touches[0];sx=t.clientX;sy=t.clientY;});
document.addEventListener('touchend',function(e){var t=e.changedTouches[0],dx=t.clientX-sx,dy=t.clientY-sy;
 if(Math.abs(dx)>60&&Math.abs(dx)>Math.abs(dy)*1.5){flip(dx<0?1:-1);}});
$('prev').addEventListener('click',function(){go(cur-1);});
$('next').addEventListener('click',function(){go(cur+1);});
$('guide').addEventListener('click',function(){go(6);});
$('messages').addEventListener('click',function(){chatPeer=null;go(MSG_PAGE);});
$('cta').addEventListener('click',leave);
// L and R through the console footer when it offers them; keys and gamepad as a fallback,
// each key reported once so a console run names what arrives.
nxFooterSetup({B:function(){if(!chatBack()){leave();}}, L:function(){flip(-1);}, R:function(){flip(1);}}, report);
var seen={};
document.addEventListener('keydown',function(e){
 var k=e.key||'', c=e.keyCode;
 if(!seen[k+c]){seen[k+c]=1;report({event:'key',key:k,code:e.code||'',keyCode:c});}
 if(isTyping()){
  if(k==='Escape'||c===27){e.preventDefault();if(document.activeElement){document.activeElement.blur();}}
  return;
 }
 if(k==='PageUp'||k==='q'||k==='Q'||c===33){e.preventDefault();flip(-1);}
 else if(k==='PageDown'||k==='e'||k==='E'||c===34){e.preventDefault();flip(1);}
 else if(k==='Escape'||k==='Backspace'||c===27||c===8){e.preventDefault();if(!chatBack()){leave();}}
});
var held={};
function poll(){
 var pads=navigator.getGamepads?navigator.getGamepads():[];
 for(var i=0;i<pads.length;i++){var p=pads[i];if(!p){continue;}
  for(var b=4;b<=5;b++){var d=p.buttons[b]&&p.buttons[b].pressed;
   if(d&&!held[b]){flip(b===4?-1:1);report({event:'pad',button:b,id:p.id});}
   held[b]=d;}}
 window.requestAnimationFrame(poll);
}
if(window.requestAnimationFrame){window.requestAnimationFrame(poll);}
if(param('from')==='paywall'){
 $('cta').textContent=(param('type')==='lex'?'Expansion Pack included':'Nintendo Switch Online included')+' — back to the game';
}
function show(t){
 var h={};if(t){h['Authorization']='Bearer '+t;}
 fetch('/_openpak/membership',{headers:h,credentials:'same-origin'}).then(function(r){return r.json();}).then(function(m){
  $('status').textContent=(m.nickname?m.nickname+' · ':'')+'Membership active · included';
 }).catch(function(){});
}
var asked=false;
function take(r){
 var t=nxToken(r&&(r.value!==undefined?r.value:r));
 if(t&&!asked){
  asked=true;authTok=t;show(t);
  if(cur===MSG_PAGE){renderChat();}
 }
}
try{
 var sys=window.nx&&window.nx.system;
 if(sys&&typeof(sys.setNsaIdTokenAvailableCallback)==='function'){
  sys.setNsaIdTokenAvailableCallback(function(a,b){take(b||a);});
 }
}catch(e){}
// The Lhub bridge takes two numeric arguments and returns a promise.
var lhub=window.nx&&window.nx.lhub;
if(lhub&&typeof lhub.requestNaIdToken==='function'){
 try{Promise.resolve(lhub.requestNaIdToken(600,15000)).then(take,function(){});}catch(e){}
}else if(!nxCall('requestNaIdToken',[],take)){
 if(!nxCall('ensureNaIdToken',[],take)){nxCall('loadCachedNaIdToken',[],take);}
}
go(0);
})();
`

// footerJS drives the console's own button bar through window.nx.footer (the web applet's
// footer API: setAssign(button, label, callback) and unsetAssign(button)). Only Confirm and
// Back are shown, as on Nintendo's pages: the browser's End (X) and zoom (R/L) assignments are
// removed, and L/R are given to the page when it wants them. Nothing here is confirmed on
// 22.5.0 hardware, so what the footer object offers and every call's outcome are reported.
const footerJS = `
function nxFooterSetup(handlers,rep){
 var f=window.nx&&window.nx.footer;
 var out={event:'footer',present:!!f,keys:[],calls:{}};
 if(!f){rep(out);return;}
 try{for(var k in f){out.keys.push(k);}}catch(e){}
 function call(name,args){try{var r=f[name].apply(f,args);out.calls[name+'('+args[0]+')']=String(r);}catch(e){out.calls[name+'('+args[0]+')']='!'+String(e);}}
 var drop=['X','Y','L','R','ZL','ZR','Plus','Minus'];
 for(var i=0;i<drop.length;i++){if(!handlers[drop[i]]&&typeof(f.unsetAssign)==='function'){call('unsetAssign',[drop[i]]);}}
 if(typeof(f.setAssign)==='function'){
  call('setAssign',['A','Confirm',function(){var e=document.activeElement;if(e&&e.click){e.click();}}]);
  for(var b in handlers){call('setAssign',[b,b==='B'?'Back':'',handlers[b]]);}
 }
 rep(out);
}
`

// lobbyPage is the voice-chat lobby (assets/lobby.html): it sends the player to the
// OpenPak app's voice chat and shows their room from /_openpak/voice. Leaving navigates
// to the Lobby shim's callback URL, https://localhost/lobby/; endApplet and window.close are fallbacks.
//
//go:embed assets/lobby.html
var lobbyPage string

// shopPrincipal resolves the account acting on a shop request: a verified NA id token (or
// our own BAAS-issued NSA id token) in Authorization or Nintendo-Nsa-Id-Token, corroborated
// by the Nintendo-Account-Id header when present. A header id without a token is not trusted (principal binding).
func (s *Service) shopPrincipal(r *http.Request) (accountID, baasUserID string) {
	accountID, baasUserID = s.shopPrincipalUnchecked(r)
	// A banned account is nobody to the store: no acquisition, no tasks, no ownership.
	if accountID != "" && s.Locks.NALock(accountID) != "" {
		log.Printf("[shop] principal: account %s is locked; refusing", redact.Tag(accountID))
		return "", ""
	}
	return accountID, baasUserID
}

func (s *Service) shopPrincipalUnchecked(r *http.Request) (accountID, baasUserID string) {
	headerID := r.Header.Get("Nintendo-Account-Id")
	for _, h := range []string{"Authorization", "Nintendo-Nsa-Id-Token"} {
		claims := s.BearerHeader(r, h)
		if claims == nil {
			continue
		}
		sub := httpx.Str(claims, "sub")
		iss := httpx.Str(claims, "iss")
		// The shop page may hold the network service account's id token instead
		// (systemWeb's setNsaIdTokenAvailableCallback): our BAAS signs it, its subject
		// is the BAAS user, and that user carries the Nintendo Account id.
		if iss == core.BaasIssuer && httpx.Str(claims, "typ") == "id_token" && s.Store != nil {
			if u := s.Store.User(sub); u != nil && u.NaID != "" {
				if headerID != "" && headerID != u.NaID {
					log.Printf("[shop] principal: header %s disagrees with nsa token's account %s; refusing", redact.Tag(headerID), redact.Tag(u.NaID))
					return "", ""
				}
				return u.NaID, u.ID
			}
			continue
		}
		// NA id tokens come from our accounts.nintendo.com surface; a token from anywhere
		// else does not name an account here.
		if sub == "" || iss != core.NaIssuer {
			continue
		}
		if headerID != "" && headerID != sub {
			log.Printf("[shop] principal: header %s disagrees with token sub %s; refusing", redact.Tag(headerID), redact.Tag(sub))
			return "", ""
		}
		// Map the NA id to this adapter's BAAS user so entitlement rows carry both.
		if pid := s.Store.PIDForNA(sub); pid != 0 {
			if u := s.Store.UserByPID(pid); u != nil {
				return sub, u.ID
			}
		}
		return sub, ""
	}
	return "", ""
}

// shopBridgeJS is shared by every shop page. The 22.5.0 systemWeb binary names the bridge
// functions but not the object carrying each one, nor how results come back, so a call
// looks the name up across the candidate objects and accepts a callback, a promise or a
// plain return value — whichever the console uses is what the diagnostics then record.
// Leaving the shop navigates to eshop://success, the callback URL qlaunch checks.
const shopBridgeJS = `
var NX_SPACES=['shop','ec','account','lhub'];
function nxFind(name){
 var nx=window.nx; if(!nx){return null;}
 for(var i=0;i<NX_SPACES.length;i++){var o=nx[NX_SPACES[i]];
  if(o&&typeof(o[name])==='function'){return {fn:o[name],self:o,where:'nx.'+NX_SPACES[i]+'.'+name};}}
 if(typeof(nx[name])==='function'){return {fn:nx[name],self:nx,where:'nx.'+name};}
 return null;
}
function nxCall(name,args,cb){
 var f=nxFind(name);
 if(!f){if(cb){cb({absent:true,name:name});}return false;}
 function got(v){if(cb){cb({where:f.where,value:v});}}
 try{
  var r=f.fn.apply(f.self,(args||[]).concat([got]));
  if(r&&typeof(r.then)==='function'){r.then(got,function(e){got({error:String(e)});});}
  else if(r!==undefined){got(r);}
 }catch(e){got({error:String(e)});}
 return true;
}
function nxToken(v){
 if(!v){return null;}
 if(typeof(v)==='string'){return v.split('.').length===3?v:null;}
 return nxToken(v.idToken||v.id_token||v.naIdToken||v.nsaIdToken||v.token||null);
}
function brief(v){try{return String(JSON.stringify(v)).slice(0,400);}catch(e){return String(v).slice(0,400);}}
function report(o){try{fetch('/ashigaru/api/v1/diag',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(o)});}catch(e){}}
// Leave the way Nintendo's shop does: the applet's own endApplet, which ends it at once; the
// eshop:// scheme (a navigation the applet then acts on) only when the bridge lacks it.
function closeShop(){report({event:'close'});
 if(nxCall('endApplet',[],null)){setTimeout(function(){location.href='eshop://success';},300);return;}
 location.href='eshop://success';}
(function(){var c=document.getElementById('close');if(c){c.addEventListener('click',closeShop);}})();
`

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
