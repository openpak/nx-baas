package services

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"nx-baas/internal/httpx"
	"nx-baas/internal/nxaccount"
)

const homeOrigin = "https://lp1.nso.nintendo.net"
const communityOrigin = "https://community.openpak.org"
const chatScriptTag = `<script async src="chat.js"></script>`
const chatViewportOrig = `<meta name="viewport" content="width=device-width,initial-scale=1">`
const chatViewportHome = `<meta name="viewport" content="width=1280,initial-scale=1,maximum-scale=1,user-scalable=no">`

const homeChatStaticHTML = `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8">` +
	`<meta name="viewport" content="width=1280,initial-scale=1,maximum-scale=1,user-scalable=no">` +
	`<title>OpenPak Chat — Static Check</title>` +
	`<style>body{margin:0;padding:48px;background:#1e1e23;color:#f4f4f6;font-family:sans-serif;line-height:1.5}` +
	`h1{margin:0 0 12px;font-size:32px}p{margin:0 0 12px;font-size:22px;max-width:860px;color:#d0d4dc}</style>` +
	`</head><body><h1>OpenPak Chat — Static Check</h1>` +
	`<p>Minimal static HTML served directly on / with no scripts, external stylesheets, profile calls, timers, or HTTP keep-alive.</p>` +
	`<p>Wait about 30 seconds here, then press B or HOME to close and verify the suspended game resumes.</p>` +
	`</body></html>`

var chatMessages = regexp.MustCompile("^/api/v1/channels/[1-9][0-9]{0,19}/messages$")
var chatAck = regexp.MustCompile("^/api/v1/channels/[1-9][0-9]{0,19}/messages/[1-9][0-9]{0,19}/ack$")
var chatHTTP = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// HOME systemWeb stays on its launch origin. Forward only the three static
// assets and the calls used by Chat. Do not copy console cookies, device
// identifiers, referer, arbitrary query strings or upstream redirects.
func HomeChat(w http.ResponseWriter, r *http.Request) bool {
	if httpx.HostOf(r) != "lp1.nso.nintendo.net" || httpx.Getenv("NX_HOME_CHAT", "1") != "1" {
		return false
	}
	return serveHomeChat(w, r, chatHTTP)
}

func fetchChatAsset(r *http.Request, client *http.Client, path, wantCT string) ([]byte, int) {
	up, err := http.NewRequestWithContext(r.Context(), http.MethodGet, communityOrigin+path, nil)
	if err != nil {
		return nil, http.StatusInternalServerError
	}
	resp, err := client.Do(up)
	if err != nil {
		return nil, http.StatusBadGateway
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, http.StatusBadGateway
	}
	if resp.StatusCode >= 400 {
		return nil, resp.StatusCode
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), wantCT) {
		return nil, http.StatusBadGateway
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil || len(data) > 4<<20 {
		return nil, http.StatusBadGateway
	}
	return data, resp.StatusCode
}

func serveInlineHomeChat(w http.ResponseWriter, r *http.Request, client *http.Client) {
	h := w.Header()
	h.Set("Cache-Control", "private, no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")

	htmlBytes, status := fetchChatAsset(r, client, "/chat-lite/", "text/html")
	if status != http.StatusOK {
		log.Printf("[nso] HOME Chat inline html status=%d", status)
		w.WriteHeader(status)
		return
	}
	cssBytes, status := fetchChatAsset(r, client, "/chat-lite/chat.css", "text/css")
	if status != http.StatusOK {
		log.Printf("[nso] HOME Chat inline css status=%d", status)
		w.WriteHeader(status)
		return
	}
	jsBytes, status := fetchChatAsset(r, client, "/chat-lite/chat.js", "application/javascript")
	if status != http.StatusOK {
		log.Printf("[nso] HOME Chat inline js status=%d", status)
		w.WriteHeader(status)
		return
	}

	htmlStr := string(htmlBytes)
	cssStr := string(cssBytes)
	jsStr := string(jsBytes)
	if !strings.Contains(htmlStr, "</head>") || !strings.Contains(htmlStr, chatScriptTag) ||
		strings.Contains(strings.ToLower(cssStr), "</style") ||
		strings.Contains(strings.ToLower(jsStr), "</script") {
		log.Printf("[nso] HOME Chat inline reject malformed asset")
		w.WriteHeader(http.StatusBadGateway)
		return
	}

	var rawNonce [16]byte
	if _, err := rand.Read(rawNonce[:]); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	nonce := hex.EncodeToString(rawNonce[:])

	doc := strings.Replace(htmlStr, chatViewportOrig, chatViewportHome, 1)
	doc = strings.Replace(doc, "</head>", `<style id="chat-css" nonce="`+nonce+`">`+cssStr+`</style></head>`, 1)
	doc = strings.Replace(doc, chatScriptTag, `<script nonce="`+nonce+`">`+jsStr+`</script>`, 1)

	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(doc)))
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, doc)
	log.Printf("[nso] HOME Chat inline status=200")
}

func serveHomeChat(w http.ResponseWriter, r *http.Request, client *http.Client) bool {
	path := r.URL.Path
	if path == "/" && r.Method == "GET" && r.URL.Query().Get("from") != "paywall" && strings.Contains(r.UserAgent(), "NsoApplet") {
		if nxaccount.HomeStaticCheckActive(time.Now()) {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Length", strconv.Itoa(len(homeChatStaticHTML)))
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, homeChatStaticHTML)
			log.Printf("[nso] HOME Chat static-check status=200")
			return true
		}
		serveInlineHomeChat(w, r, client)
		return true
	}
	if !strings.HasPrefix(path, "/chat-lite/") && !strings.HasPrefix(path, "/api/v1/") {
		return false
	}
	h := w.Header()
	h.Set("Cache-Control", "private, no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	asset := map[string]string{"/chat-lite/": "text/html", "/chat-lite/chat.css": "text/css", "/chat-lite/chat.js": "application/javascript"}[path]
	login := path == "/api/v1/auth/openpak/switch-login"
	query := r.URL.RawQuery
	allowed := false
	switch r.Method {
	case "GET":
		allowed = query == "" && (asset != "" || path == "/api/v1/users/@me" || path == "/api/v1/users/@me/channels" || path == "/api/v1/users/@me/openpak/read-states" || path == "/api/v1/guilds/1582520607717720065/channels") || query == "limit=25" && chatMessages.MatchString(path)
	case "POST":
		allowed = query == "" && r.Header.Get("Content-Type") == "application/json" && (login || path == "/api/v1/auth/logout" || path == "/api/v1/users/@me/openpak/switch-home-alerts" || chatMessages.MatchString(path) || chatAck.MatchString(path))
	}
	if !allowed || r.URL.RawPath != "" {
		http.NotFound(w, r)
		return true
	}
	if origin := r.Header.Get("Origin"); origin != "" && origin != homeOrigin {
		w.WriteHeader(403)
		return true
	}
	var body []byte
	if r.Method == "POST" {
		var err error
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 17408))
		if err != nil {
			w.WriteHeader(413)
			return true
		}
	}
	if query != "" {
		path += "?" + query
	}
	up, err := http.NewRequestWithContext(r.Context(), r.Method, communityOrigin+path, bytes.NewReader(body))
	if err != nil {
		w.WriteHeader(500)
		return true
	}
	if asset == "" {
		if r.Header.Get("X-Fluxer-Features") != "channel_threads" {
			w.WriteHeader(403)
			return true
		}
		up.Header.Set("X-Fluxer-Features", "channel_threads")
		if !login {
			auth := r.Header.Get("Authorization")
			if auth == "" || strings.ContainsAny(auth, " \t") {
				w.WriteHeader(401)
				return true
			}
			up.Header.Set("Authorization", auth)
		}
		if r.Method == "POST" {
			up.Header.Set("Content-Type", "application/json")
		}
	}
	resp, err := client.Do(up)
	if err != nil {
		w.WriteHeader(502)
		return true
	}
	defer resp.Body.Close()
	if login || asset == "text/html" {
		log.Printf("[nso] HOME Chat login=%t status=%d", login, resp.StatusCode)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		w.WriteHeader(502)
		return true
	}
	if resp.StatusCode >= 400 {
		w.WriteHeader(resp.StatusCode)
		return true
	}
	if asset == "" {
		asset = "application/json"
	}
	if resp.StatusCode != 204 && !strings.HasPrefix(resp.Header.Get("Content-Type"), asset) {
		w.WriteHeader(502)
		return true
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil || len(data) > 4<<20 {
		w.WriteHeader(502)
		return true
	}
	h.Set("Content-Type", asset+"; charset=utf-8")
	w.WriteHeader(resp.StatusCode)
	if len(data) > 0 {
		w.Write(data)
	}
	return true
}
