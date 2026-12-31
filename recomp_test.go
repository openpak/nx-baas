package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"nx-baas/internal/identity"
	"nx-baas/internal/presence"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecompClientLabels(t *testing.T) {
	for _, c := range []struct{ ns, client, want string }{
		{"switch", "recomp", "Recomp"},
		{"switch", "recomp-horizons", "Project Horizons"},
		{"switch", "recomp-nxnative", "nxnative"},
		{"switch", "recomp-droidplay", "DroidPlay"},
		{"switch", "recomp-opensmash", "OpenSmash"},
		{"switch", "recomp-custom-port", "Custom Port"},
	} {
		if got := presence.ClientLabel(c.ns, c.client); got != c.want {
			t.Errorf("ClientLabel(%q,%q) = %q, want %q", c.ns, c.client, got, c.want)
		}
	}
	if !presence.IsRecompClient("recomp-horizons") || !presence.IsRecompClient("recomp") {
		t.Fatalf("expected recomp clients to be recognised")
	}
	if presence.IsRecompClient("harbor") || presence.IsRecompClient("recomp-") || presence.IsRecompClient("") {
		t.Fatalf("non-recomp clients must be rejected")
	}
}

func TestRecompIDTokenAndPresence(t *testing.T) {
	s, sess, _, u := presenceFixture(t)
	b := s.Acct.(*identity.OpenpakBackend)
	accountID := b.AccountFor(u.PID)

	// Mint a BAAS id_token for a registered recomp client.
	api := s.gameAPI()
	req := httptest.NewRequest(http.MethodPost, "/internal/switch/recomp/id-token", strings.NewReader(
		`{"account_id":"`+accountID+`","title_id":"01006f8002326000","client":"recomp-horizons","os":"android"}`,
	))
	w := httptest.NewRecorder()
	api.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("recomp id-token: %d %s", w.Code, w.Body.String())
	}
	var tokResp struct {
		IDToken    string `json:"id_token"`
		ExpiresIn  int    `json:"expires_in"`
		PID        uint64 `json:"pid"`
		BaasUserID string `json:"baas_user_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &tokResp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if tokResp.IDToken == "" || tokResp.ExpiresIn != 3600 || tokResp.PID != u.PID || tokResp.BaasUserID == "" {
		t.Fatalf("unexpected token response: %+v", tokResp)
	}

	// Verify the minted id_token round-trips through /internal/switch/identity (the path switch-nex calls).
	idReq := httptest.NewRequest(http.MethodPost, "/internal/switch/identity", strings.NewReader(`{"id_token":"`+tokResp.IDToken+`"}`))
	idW := httptest.NewRecorder()
	api.ServeHTTP(idW, idReq)
	if idW.Code != http.StatusOK {
		t.Fatalf("switch identity rejected recomp id_token: %d %s", idW.Code, idW.Body.String())
	}
	var idResp struct {
		PID uint64 `json:"pid"`
	}
	_ = json.Unmarshal(idW.Body.Bytes(), &idResp)
	if idResp.PID != u.PID {
		t.Fatalf("identity pid = %d, want %d", idResp.PID, u.PID)
	}

	// Non-recomp client and invalid OS are rejected.
	badClient := httptest.NewRequest(http.MethodPost, "/internal/switch/recomp/id-token", strings.NewReader(
		`{"account_id":"`+accountID+`","client":"harbor","os":"android"}`,
	))
	badW := httptest.NewRecorder()
	api.ServeHTTP(badW, badClient)
	if badW.Code != http.StatusBadRequest {
		t.Fatalf("non-recomp client: got %d, want 400", badW.Code)
	}

	badOS := httptest.NewRequest(http.MethodPost, "/internal/switch/recomp/id-token", strings.NewReader(
		`{"account_id":"`+accountID+`","client":"recomp-horizons","os":"templeos"}`,
	))
	badOSW := httptest.NewRecorder()
	api.ServeHTTP(badOSW, badOS)
	if badOSW.Code != http.StatusBadRequest {
		t.Fatalf("bad os: got %d, want 400", badOSW.Code)
	}

	// Publish recomp presence and verify it lands on the BAAS user's DevicePresence + core session.
	pReq := httptest.NewRequest(http.MethodPost, "/internal/switch/recomp/presence", strings.NewReader(
		`{"account_id":"`+accountID+`","client":"recomp-horizons","os":"android","state":"PLAYING","app_id":"01006f8002326000"}`,
	))
	pW := httptest.NewRecorder()
	api.ServeHTTP(pW, pReq)
	if pW.Code != http.StatusNoContent {
		t.Fatalf("recomp presence: %d %s", pW.Code, pW.Body.String())
	}
	agg := presence.Aggregate(s.Store.User(u.ID), time.Now().Unix(), presence.Lease())
	if agg.State != "PLAYING" || agg.Client != "recomp-horizons" || agg.OS != "android" || agg.AppID != "01006f8002326000" {
		t.Fatalf("unexpected aggregated presence: %+v", agg)
	}
	s.presenceSvc().ReconcileOnce(time.Now(), presence.Lease())
	sess.mu.Lock()
	sawClient := sess.clients[accountID]
	sawOS := sess.oses[accountID]
	sawTitle := sess.titles[accountID]
	sess.mu.Unlock()
	if sawClient != "recomp-horizons" || sawOS != "android" || sawTitle != "01006f8002326000" {
		t.Fatalf("core session = (%q,%q,%q), want (recomp-horizons,android,01006f8002326000)", sawClient, sawOS, sawTitle)
	}
}

func TestSwitchTLSPins(t *testing.T) {
	s, _, _, _ := presenceFixture(t)
	dir := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test.openpak.org"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("cert: %v", err)
	}
	cert, _ := x509.ParseCertificate(der)
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	wantPin := base64.StdEncoding.EncodeToString(sum[:])

	pemPath := filepath.Join(dir, "server.pem")
	if err := os.WriteFile(pemPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write pem: %v", err)
	}
	t.Setenv("NX_CA_DIR", dir)
	t.Setenv("NX_TLS_PINS", "extraPinBase64==")

	w := httptest.NewRecorder()
	s.gameAPI().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/internal/switch/tls-pins", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("tls-pins: %d %s", w.Code, w.Body.String())
	}
	var out struct {
		Pins []string `json:"pins"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Pins) != 2 || out.Pins[0] != "extraPinBase64==" || out.Pins[1] != wantPin {
		t.Fatalf("pins = %v, want [extraPinBase64== %s]", out.Pins, wantPin)
	}
}
