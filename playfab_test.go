package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"nx-baas/internal/core"
	"nx-baas/internal/services"
	"strings"
	"testing"
)

func TestPlayFabAnswersServiceUnavailable(t *testing.T) {
	s := &server{Core: &core.Core{}}
	for _, host := range []string{"3f284.playfabapi.com", "playfabapi.com", "3F284.PlayFabAPI.com:443", "5ea1.playfabapi.com"} {
		r := httptest.NewRequest("POST", "https://"+host+"/Client/LoginWithNintendoSwitchDeviceId?sdk=UnitySDK-2.0",
			strings.NewReader(`{"TitleId":"3F284","IdentityToken":"secret"}`))
		r.Host = host
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 503 {
			t.Fatalf("%s: status %d, want 503", host, w.Code)
		}
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: body %q: %v", host, w.Body.String(), err)
		}
		if got["status"] != "ServiceUnavailable" || got["errorCode"] != float64(1123) || got["code"] != float64(503) {
			t.Fatalf("%s: body %v is not a PlayFab ServiceUnavailable error", host, got)
		}
	}
}

func TestPlayFabCoreKeeperForwardBeforeDebugBodyLogger(t *testing.T) {
	var logs bytes.Buffer
	oldWriter, oldDebug := log.Writer(), debug
	log.SetOutput(&logs)
	debug = true
	t.Cleanup(func() { log.SetOutput(oldWriter); debug = oldDebug })
	body := `{"TitleId":"94845","IdentityToken":"private-nintendo-token","CreateAccount":true}`
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		got, _ := io.ReadAll(r.Body)
		if string(got) != body || r.Host != "94845.playfabapi.com:443" || r.URL.Path != "/Client/LoginWithNintendoServiceAccount" {
			t.Errorf("proxy changed the host, path or body")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"status":"OK","data":{"SessionTicket":"private-ticket"}}`))
	}))
	defer upstream.Close()
	t.Setenv("NX_PLAYFAB_URL", upstream.URL)
	s := &server{Core: &core.Core{}}
	s.forwardersFromEnv()
	r := httptest.NewRequest("POST", "https://94845.playfabapi.com:443/Client/LoginWithNintendoServiceAccount", strings.NewReader(body))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 200 || calls != 1 || !strings.Contains(w.Body.String(), `"SessionTicket":"private-ticket"`) {
		t.Fatalf("Core Keeper did not reach its separate service: %d", w.Code)
	}
	for _, host := range []string{"3f284.playfabapi.com", "94845.playfabapi.com.evil.playfabapi.com"} {
		r := httptest.NewRequest("POST", "https://"+host+"/Client/LoginWithNintendoServiceAccount", strings.NewReader(body))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 503 || calls != 1 {
			t.Fatal("unsupported title reached the service")
		}
	}
	if strings.Contains(logs.String(), "private-nintendo-token") || strings.Contains(logs.String(), "private-ticket") {
		t.Fatal("debug logger recorded a PlayFab credential")
	}
	upstream.Close()
	w = httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"errorCode":1123`) {
		t.Fatal("unreachable service did not return the SDK error envelope")
	}
}

func TestPlayFabAstroneerForward(t *testing.T) {
	body := `{"TitleId":"5EA1","IdentityToken":"private-nintendo-token","CreateAccount":true}`
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		got, _ := io.ReadAll(r.Body)
		if string(got) != body || r.Host != "5EA1.playfabapi.com:443" || r.URL.Path != "/Client/LoginWithNintendoServiceAccount" {
			t.Errorf("proxy changed the host, path or body")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"status":"OK","data":{"SessionTicket":"ok"}}`))
	}))
	defer upstream.Close()
	t.Setenv("NX_PLAYFAB_ASTRONEER_URL", upstream.URL)
	s := &server{Core: &core.Core{}}
	s.forwardersFromEnv()
	r := httptest.NewRequest("POST", "https://5EA1.playfabapi.com:443/Client/LoginWithNintendoServiceAccount", strings.NewReader(body))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 200 || calls != 1 {
		t.Fatalf("Astroneer did not reach its service: %d", w.Code)
	}
	for _, host := range []string{"3f284.playfabapi.com", "5EA1.playfabapi.com.evil.playfabapi.com"} {
		r := httptest.NewRequest("POST", "https://"+host+"/Client/LoginWithNintendoServiceAccount", strings.NewReader(body))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 503 || calls != 1 {
			t.Fatal("unsupported title reached the service")
		}
	}
}

func TestIsPlayFabStaysInItsFamily(t *testing.T) {
	for host, want := range map[string]bool{
		"3f284.playfabapi.com":      true,
		"playfabapi.com":            true,
		"notplayfabapi.com":         false,
		"playfabapi.com.example.io": false,
		"accounts.nintendo.com":     false,
	} {
		if got := services.IsPlayFab(host); got != want {
			t.Errorf("isPlayFab(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestMinecraftPlayFabRoute(t *testing.T) {
	const path = "/Client/LoginWithNintendoServiceAccount"
	const body = `{"TitleId":"20CA2","IdentityToken":"fixture"}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ := io.ReadAll(r.Body)
		if (r.Host != "20CA2.playfabapi.com:443" && r.Host != "b980a380.minecraft.playfabapi.com:443") || r.URL.Path != path || string(got) != body {
			t.Errorf("changed Minecraft login: host=%s path=%s", r.Host, r.URL.Path)
		}
		w.WriteHeader(204)
	}))
	defer up.Close()
	t.Setenv("NX_PLAYFAB_URL", up.URL)
	s := &server{Core: &core.Core{}}
	s.forwardersFromEnv()
	for name, status := range map[string]int{
		"20CA2.playfabapi.com:443":              204,
		"b980a380.minecraft.playfabapi.com:443": 204,
		"20ca2.evil.playfabapi.com":             503,
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("POST", "https://"+name+path, strings.NewReader(body)))
		if w.Code != status {
			t.Errorf("%s returned %d", name, w.Code)
		}
	}
}

func TestMinecraftBedrockServicesRoute(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen-Host", r.Host)
		w.WriteHeader(200)
	}))
	defer up.Close()
	t.Setenv("NX_MINECRAFT_BEDROCK_URL", up.URL)
	s := &server{Core: &core.Core{}}
	s.forwardersFromEnv()
	for _, host := range []string{
		"client.discovery.minecraft-services.net",
		"authorization.franchise.minecraft-services.net",
		"signaling-usa.franchise.minecraft-services.net",
		"entitlements.mktpl.minecraft-services.net",
		"signals.minecraft.net",
		"pocket.realms.minecraft.net",
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("GET", "https://"+host+"/api/v1.0/discovery/MinecraftPE/builds/1.26.71", nil))
		if w.Code != 200 || w.Header().Get("X-Seen-Host") != host {
			t.Errorf("%s: code=%d seen=%q", host, w.Code, w.Header().Get("X-Seen-Host"))
		}
		// /internal/ paths on console hosts must be refused.
		wInt := httptest.NewRecorder()
		s.ServeHTTP(wInt, httptest.NewRequest("GET", "https://"+host+"/internal/erasure/acct", nil))
		if wInt.Code != 404 {
			t.Errorf("%s /internal/: expected 404, got %d", host, wInt.Code)
		}
	}
}

func TestSuperAnimalRoyalePlayFabRoute(t *testing.T) {
	const host = "D36D.playfabapi.com:443"
	const path = "/Client/LoginWithNintendoServiceAccount"
	const body = `{"TitleId":"D36D","IdentityToken":"fixture"}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ := io.ReadAll(r.Body)
		if r.Host != host || r.URL.Path != path || string(got) != body {
			t.Error("changed Super Animal Royale login")
		}
		w.WriteHeader(204)
	}))
	defer up.Close()
	t.Setenv("NX_PLAYFAB_URL", up.URL)
	s := &server{Core: &core.Core{}}
	s.forwardersFromEnv()
	for name, status := range map[string]int{host: 204, "d36d.evil.playfabapi.com": 503} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("POST", "https://"+name+path, strings.NewReader(body)))
		if w.Code != status {
			t.Errorf("%s returned %d", name, w.Code)
		}
	}
}

func TestGroundedPlayFabRoute(t *testing.T) {
	const host = "DB8C6.playfabapi.com:443"
	const path = "/Client/LoginWithNintendoServiceAccount"
	const body = `{"TitleId":"DB8C6","IdentityToken":"fixture"}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ := io.ReadAll(r.Body)
		if r.Host != host || r.URL.Path != path || string(got) != body {
			t.Error("changed Grounded login")
		}
		w.WriteHeader(204)
	}))
	defer up.Close()
	t.Setenv("NX_PLAYFAB_URL", up.URL)
	s := &server{Core: &core.Core{}}
	s.forwardersFromEnv()
	for name, status := range map[string]int{host: 204, "db8c6.evil.playfabapi.com": 503} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("POST", "https://"+name+path, strings.NewReader(body)))
		if w.Code != status {
			t.Errorf("%s returned %d", name, w.Code)
		}
	}
}

func TestMinecraftDungeons2PlayFabAndVexRoutes(t *testing.T) {
	const path = "/Client/LoginWithNintendoServiceAccount"
	const body = `{"TitleId":"83156","IdentityToken":"fixture"}`
	pfUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-PF-Host", r.Host)
		w.WriteHeader(204)
	}))
	defer pfUp.Close()
	vexUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Vex-Host", r.Host)
		w.WriteHeader(200)
	}))
	defer vexUp.Close()
	t.Setenv("NX_PLAYFAB_URL", pfUp.URL)
	t.Setenv("NX_MINECRAFT_DUNGEONS_URL", vexUp.URL)
	s := &server{Core: &core.Core{}}
	s.forwardersFromEnv()

	for name, status := range map[string]int{
		"83156.playfabapi.com:443":  204,
		"511ee.playfabapi.com:443":  204,
		"c839e.playfabapi.com:443":  204,
		"1401d.playfabapi.com:443":  204,
		"a0c71.playfabapi.com:443":  204,
		"83156.evil.playfabapi.com": 503,
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("POST", "https://"+name+path, strings.NewReader(body)))
		if w.Code != status {
			t.Errorf("%s returned %d, want %d", name, w.Code, status)
		}
	}
	for _, host := range []string{"vex.minecraftservices.com", "vex-staging.minecraftservices.com", "api.minecraftservices.com", "launchercontent.mojang.com"} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("GET", "https://"+host+"/spicewood/profiles/inventory", nil))
		if w.Code != 200 || w.Header().Get("X-Vex-Host") != host {
			t.Errorf("%s: code=%d seen=%q", host, w.Code, w.Header().Get("X-Vex-Host"))
		}
		wInt := httptest.NewRecorder()
		s.ServeHTTP(wInt, httptest.NewRequest("DELETE", "https://"+host+"/internal/accounts/acct/data", nil))
		if wInt.Code != 404 {
			t.Errorf("%s /internal/: expected 404, got %d", host, wInt.Code)
		}
	}
}

func TestDoomNSOBridgeTokenRoute(t *testing.T) {
	s := testServer(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	s.Key, s.IDKid, s.AccKid = key, "test-id-kid", "test-acc-kid"
	u := s.Store.User("aaaa")
	tok := s.baasSvc().IDToken(u, nil, "DoomPlayer", nil)

	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("POST", "https://nso-bridge.game.idtech.services/api/token", strings.NewReader(`{"token":"`+tok+`"}`)))
	if w.Code != 200 {
		t.Fatalf("valid token: got %d (%s)", w.Code, w.Body.String())
	}
	body := decodeBody(t, w)
	claims, _ := body["claims"].(map[string]any)
	nintendo, _ := claims["nintendo"].(map[string]any)
	if hm, _ := nintendo["hm"].(bool); !hm {
		t.Fatalf("expected claims.nintendo.hm=true, got %v", body)
	}

	wBad := httptest.NewRecorder()
	s.ServeHTTP(wBad, httptest.NewRequest("POST", "https://nso-bridge.game.idtech.services/api/token", strings.NewReader(`{"token":"not.a.jwt"}`)))
	if wBad.Code != 401 {
		t.Fatalf("invalid token: got %d, want 401", wBad.Code)
	}

	wEmpty := httptest.NewRecorder()
	s.ServeHTTP(wEmpty, httptest.NewRequest("POST", "https://nso-bridge.game.idtech.services/api/token", strings.NewReader(`{}`)))
	if wEmpty.Code != 400 {
		t.Fatalf("empty token: got %d, want 400", wEmpty.Code)
	}
}
