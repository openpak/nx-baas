package gameapi

// Internal endpoints for registered static recompilation / native-port clients
// (PRD prds/recomp-integration-prd.md). The website is the only caller: it has
// already validated the user's OpenPak OAuth token, registered client_id, email
// verification, and account status.

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"nx-baas/internal/bans"
	"nx-baas/internal/httpx"
	"nx-baas/internal/identity"
	"nx-baas/internal/presence"
	"os"
	"path/filepath"
	"strings"
)

func validSwitchTitleID(id string) bool {
	if len(id) != 16 {
		return false
	}
	for _, c := range id {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// switchRecompIDToken serves POST /internal/switch/recomp/id-token
// {"account_id":"...", "title_id":"01006f8002326000", "client":"recomp-horizons", "os":"android"}
// and returns a short-lived (1h) BAAS id_token signed with the BAAS RS256 key.
func (s *Service) switchRecompIDToken(w http.ResponseWriter, r *http.Request) {
	if !httpx.InternalOK(r) {
		httpx.APIErr(w, http.StatusUnauthorized, "internal")
		return
	}
	if r.Method != http.MethodPost {
		httpx.APIErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var in struct {
		AccountID string `json:"account_id"`
		TitleID   string `json:"title_id"`
		Client    string `json:"client"`
		OS        string `json:"os"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&in); err != nil || in.AccountID == "" {
		httpx.APIErr(w, http.StatusBadRequest, "account_id required")
		return
	}
	client := presence.ParseClient(in.Client)
	if !presence.IsRecompClient(client) {
		httpx.APIErr(w, http.StatusBadRequest, "recomp client slug required")
		return
	}
	clientOS := presence.ParseOS(in.OS)
	if in.OS != "" && clientOS == "" {
		httpx.APIErr(w, http.StatusBadRequest, "invalid os")
		return
	}
	titleID := strings.ToLower(strings.TrimSpace(in.TitleID))
	if titleID != "" && !validSwitchTitleID(titleID) {
		httpx.APIErr(w, http.StatusBadRequest, "invalid title_id")
		return
	}
	if lock := s.Locks.AccountLock(in.AccountID); lock != "" {
		bans.InternalLocked(w, lock)
		return
	}
	b, ok := s.Acct.(*identity.OpenpakBackend)
	if !ok {
		httpx.APIErr(w, http.StatusNotImplemented, "openpak backend only")
		return
	}
	pr, err := b.Ensure(r.Context(), in.AccountID)
	if err != nil {
		identity.LogErr("recomp id-token ensure", err)
		httpx.APIErr(w, http.StatusBadGateway, "identity unavailable")
		return
	}
	if err := b.EnsureActiveLink(r.Context(), in.AccountID); err != nil {
		identity.LogErr("recomp id-token link", err)
		httpx.APIErr(w, http.StatusBadGateway, "identity unavailable")
		return
	}
	id, err := s.Acct.Identity(pr.PID)
	if err != nil {
		identity.LogErr("recomp id-token identity", err)
		httpx.APIErr(w, http.StatusNotFound, "unknown account")
		return
	}
	u := s.Store.EnsureLinkedUser(pr.BaasUserID, pr.NaID, pr.BsDid, id.Nickname, id.Country, pr.PID)
	if u == nil {
		httpx.APIErr(w, http.StatusInternalServerError, "could not provision switch user")
		return
	}
	tok := s.BAAS.RecompIDToken(u, id, id.Nickname, titleID)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"id_token":     tok,
		"expires_in":   3600,
		"pid":          pr.PID,
		"baas_user_id": pr.BaasUserID,
		"friend_code":  pr.FriendCode,
		"nickname":     id.Nickname,
	})
}

// switchRecompPresence serves POST /internal/switch/recomp/presence
// {"account_id":"...", "client":"recomp-horizons", "os":"android", "state":"ONLINE"|"PLAYING"|"OFFLINE", "app_id":"...", "app_field":"..."}
// recording the claim on a virtual device key so Switch friends, Harbor, and the
// account core session registry all reflect the recomp player and host OS.
func (s *Service) switchRecompPresence(w http.ResponseWriter, r *http.Request) {
	if !httpx.InternalOK(r) {
		httpx.APIErr(w, http.StatusUnauthorized, "internal")
		return
	}
	if r.Method != http.MethodPost {
		httpx.APIErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var in struct {
		AccountID string `json:"account_id"`
		Client    string `json:"client"`
		OS        string `json:"os"`
		State     string `json:"state"`
		AppID     string `json:"app_id"`
		AppField  string `json:"app_field"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&in); err != nil || in.AccountID == "" {
		httpx.APIErr(w, http.StatusBadRequest, "account_id required")
		return
	}
	client := presence.ParseClient(in.Client)
	if !presence.IsRecompClient(client) {
		httpx.APIErr(w, http.StatusBadRequest, "recomp client slug required")
		return
	}
	clientOS := presence.ParseOS(in.OS)
	if in.OS != "" && clientOS == "" {
		httpx.APIErr(w, http.StatusBadRequest, "invalid os")
		return
	}
	state := strings.ToUpper(strings.TrimSpace(in.State))
	switch state {
	case "ONLINE", "PLAYING", "OFFLINE":
	default:
		httpx.APIErr(w, http.StatusBadRequest, "state must be ONLINE, PLAYING, or OFFLINE")
		return
	}
	appID := strings.ToLower(strings.TrimSpace(in.AppID))
	if appID != "" && !validSwitchTitleID(appID) {
		httpx.APIErr(w, http.StatusBadRequest, "invalid app_id")
		return
	}
	if lock := s.Locks.AccountLock(in.AccountID); lock != "" {
		bans.InternalLocked(w, lock)
		return
	}
	b, ok := s.Acct.(*identity.OpenpakBackend)
	if !ok {
		httpx.APIErr(w, http.StatusNotImplemented, "openpak backend only")
		return
	}
	pr, err := b.Ensure(r.Context(), in.AccountID)
	if err != nil {
		identity.LogErr("recomp presence ensure", err)
		httpx.APIErr(w, http.StatusBadGateway, "identity unavailable")
		return
	}
	id, err := s.Acct.Identity(pr.PID)
	if err != nil {
		identity.LogErr("recomp presence identity", err)
		httpx.APIErr(w, http.StatusNotFound, "unknown account")
		return
	}
	u := s.Store.EnsureLinkedUser(pr.BaasUserID, pr.NaID, pr.BsDid, id.Nickname, id.Country, pr.PID)
	if u == nil {
		httpx.APIErr(w, http.StatusInternalServerError, "could not provision switch user")
		return
	}
	deviceID := "recomp:" + client
	if clientOS != "" {
		deviceID += ":" + clientOS
	}
	s.Presence.NoteClientPresence(u, deviceID, client, clientOS, state, appID, in.AppField, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

// switchTLSPins serves GET /internal/switch/tls-pins returning base64 SHA-256
// SubjectPublicKeyInfo (SPKI) pins for Switch game-server certificates so recomp
// TLS pinners survive cert rotation without shipping a new build.
func (s *Service) switchTLSPins(w http.ResponseWriter, r *http.Request) {
	if !httpx.InternalOK(r) {
		httpx.APIErr(w, http.StatusUnauthorized, "internal")
		return
	}
	if r.Method != http.MethodGet {
		httpx.APIErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	pins := collectTLSPins()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"pins": pins})
}

func collectTLSPins() []string {
	seen := map[string]bool{}
	var out []string
	add := func(pin string) {
		pin = strings.TrimSpace(pin)
		if pin == "" || seen[pin] {
			return
		}
		seen[pin] = true
		out = append(out, pin)
	}
	// Explicit operator-configured pins (comma-separated base64 SHA-256 SPKI).
	for _, raw := range strings.Split(os.Getenv("NX_TLS_PINS"), ",") {
		add(raw)
	}
	// Derive pins from any PEM certificate files in NX_CA_DIR / NX_TLS_CERT_FILES.
	var paths []string
	if envPaths := strings.TrimSpace(os.Getenv("NX_TLS_CERT_FILES")); envPaths != "" {
		for _, p := range strings.Split(envPaths, ",") {
			if p = strings.TrimSpace(p); p != "" {
				paths = append(paths, p)
			}
		}
	} else {
		caDir := httpx.Getenv("NX_CA_DIR", "/data/ca")
		paths = []string{
			filepath.Join(caDir, "server.pem"),
			filepath.Join(caDir, "cert.pem"),
			filepath.Join(caDir, "ca.pem"),
		}
	}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for len(raw) > 0 {
			var block *pem.Block
			block, raw = pem.Decode(raw)
			if block == nil {
				break
			}
			if block.Type != "CERTIFICATE" {
				continue
			}
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				continue
			}
			sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
			add(base64.StdEncoding.EncodeToString(sum[:]))
		}
	}
	if out == nil {
		out = []string{}
	}
	return out
}
