package services

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCommunityAlerts(t *testing.T) {
	dir, err := os.MkdirTemp("", "ca")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	installation := strings.Repeat("ab", 32)
	signal := strings.Repeat("3", 32) + ":0000000000000001:1"
	var calls atomic.Int32
	var reply atomic.Value
	reply.Store(signal)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body map[string]string
		if r.URL.RequestURI() == "/v1/switch/home" {
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || (len(body) != 3 && body["preview"] != "1") ||
				body["link_sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte("switch-alert-link-v1\x00third"))) ||
				body["account"] != "acc-me" || body["installation_sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte(installation))) {
				t.Error("bad HOME signal binding")
			}
			if body["preview"] == "1" {
				json.NewEncoder(w).Encode(map[string]string{"signal": signal, "name": "Sam", "text": "Hello", "avatar": "000000000000002a"})
				return
			}
			fmt.Fprint(w, signal)
			return
		}
		if r.Method != "POST" || r.URL.RequestURI() != "/v1/switch/snapshot" || r.Header.Get("Authorization") != "" || r.Header.Get(installationHeader) != "" ||
			json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 2 || body["account"] != "acc-me" || body["installation_sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte(installation))) {
			t.Error("unexpected snapshot request")
			w.WriteHeader(403)
			return
		}
		switch data := reply.Load().(string); data {
		case "deny":
			w.WriteHeader(403)
		case "redirect":
			http.Redirect(w, r, "/other", 307)
		case "slow":
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
			}
		default:
			fmt.Fprint(w, data)
		}
	})}
	go server.Serve(ln)
	defer server.Close()
	e := newChatTestEnv(t)
	mint := func() string {
		t.Helper()
		w := e.req("POST", "/_openpak/chat/device-token", e.naToken("na-me"), "", nil, nil)
		var device chatDeviceTokenDTO
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &device) != nil || device.Token == "" {
			t.Fatal("failed to obtain chat device token")
		}
		return device.Token
	}
	tok := mint()
	wrong, _ := e.svc.mintChatDeviceToken(t.Context(), "acc-me", 42)
	poll := func(auth, key, timeout, want string) {
		t.Helper()
		w := e.req("GET", "/_openpak/chat/events?timeout="+timeout, auth, "", nil, map[string]string{installationHeader: key})
		var body map[string]json.RawMessage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body["latest_id"] == nil || body["events"] == nil || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("chat unavailable %d", w.Code)
		}
		got, exists := body["community_dm"]
		if (want == "") != (!exists) || (exists && string(got) != fmt.Sprintf("%q", want)) {
			t.Fatal("unexpected Community field")
		}
	}
	poll(tok, installation, "0", "")
	e.svc.CommunityAlerts = NewCommunityAlerts(socket)
	link := "first"
	e.acct.alertLink = func() string { return link }
	poll(tok, installation, "0", "") // issued before alert support
	tok = mint()
	link = ""
	poll(tok, installation, "0", "") // unlink, stale cached account mapping
	unbound := mint()
	link = "second"
	poll(tok, installation, "0", "") // relink to the same player and account
	poll(unbound, installation, "0", "")
	tok = mint()
	poll(tok, "", "0", "")
	poll(tok, installation+"0", "0", "")
	poll(e.naToken("na-me"), installation, "0", "")
	poll(wrong, installation, "0", "")
	if calls.Load() != 0 {
		t.Fatal("unexpected lookup")
	}
	poll(tok, installation, "0", signal)
	poll(tok, installation, "10ms", signal)
	if calls.Load() != 2 {
		t.Fatal("expected one lookup per response")
	}
	for _, bad := range []string{"deny", "redirect", signal + "x", signal[:50] + "2", "", strings.Repeat("x", 8192), "slow"} {
		reply.Store(bad)
		poll(tok, installation, "0", "")
	}
	if calls.Load() != 9 {
		t.Fatal("unexpected retry or redirect")
	}
	reply.Store(signal)
	// The mapping changes while the permission provider is answering.
	e.acct.alertLink = func() string {
		if calls.Load() > 9 {
			return "third"
		}
		return "second"
	}
	poll(tok, installation, "0", "")
	if calls.Load() != 10 {
		t.Fatal("missing in-flight check")
	}
	tok = mint()
	poll(tok, installation, "0", signal)
	poll(unbound, "home-"+installation, "0", "")
	poll(tok, "home-home-"+installation, "0", "")
	poll(tok, "home-"+installation, "0", signal)
	if calls.Load() != 12 {
		t.Fatal("unexpected HOME requests")
	}
	w := e.req("GET", "/_openpak/chat/events?timeout=0", tok, "", nil, map[string]string{installationHeader: "home-" + installation, "X-OpenPak-Chat-Preview": "1"})
	var response chatEventsResponseDTO
	if json.Unmarshal(w.Body.Bytes(), &response) != nil || response.CommunityDM != signal || response.CommunityPreview == nil || *response.CommunityPreview != (communityPreview{Name: "Sam", Text: "Hello", Avatar: 42}) {
		t.Fatal("missing bound preview")
	}

	// Long-poll wakes early on chatPollInterval as soon as a new Community alert (:1) arrives
	// instead of waiting for the full timeout deadline.
	origInterval := chatPollInterval
	chatPollInterval = 25 * time.Millisecond
	defer func() { chatPollInterval = origInterval }()
	quiet := strings.Repeat("3", 32) + ":0000000000000001:0"
	reply.Store(quiet)
	go func() {
		time.Sleep(60 * time.Millisecond)
		reply.Store(signal)
	}()
	start := time.Now()
	w = e.req("GET", "/_openpak/chat/events?timeout=5s", tok, "", nil, map[string]string{installationHeader: installation})
	elapsed := time.Since(start)
	var wake chatEventsResponseDTO
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &wake) != nil || wake.CommunityDM != signal {
		t.Fatalf("expected early Community alert wakeup, got code=%d body=%s", w.Code, w.Body.String())
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("Community alert waited too long (%v); expected early wakeup before 5s deadline", elapsed)
	}

	server.Close()
	poll(tok, installation, "0", "")
}
