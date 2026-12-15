package main

import (
	"encoding/json"
	"net/http/httptest"
	"nx-baas/internal/core"
	"nx-baas/internal/token"
	"strings"
	"testing"
	"time"
)

// TestZncAPILifecycle verifies the full NEX SmartDeviceVoiceChat flow on
// api-lp1.znc.srv.nintendo.net (getToken -> joinRoom/activateRoom -> ping ->
// channel/status updates -> leaveRoom/deactivateRoom) so Splatoon 2 Private
// Battles with voice chat enabled no longer hit HTTP 404 (2306-0524).
func TestZncAPILifecycle(t *testing.T) {
	s := linkedServer(t)
	u, _ := s.Store.NewUser()
	idTok := s.baasSvc().IDToken(u, nil, "SplatoonHost", nil)

	// 1. Exchange BAAS id_token for a ZNC voice-chat token.
	rec := hostReq(s, "api-lp1.znc.srv.nintendo.net", "POST", "/v1/NX/getToken", "",
		`{"requestId":1,"parameter":{"nsaIdToken":"`+idTok+`"}}`)
	if rec.Code != 200 {
		t.Fatalf("getToken status = %d %s", rec.Code, rec.Body.String())
	}
	var tokResp struct {
		Status int `json:"status"`
		Result struct {
			Token string `json:"token"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tokResp); err != nil {
		t.Fatalf("getToken decode: %v (%s)", err, rec.Body.String())
	}
	if tokResp.Status != 0 || tokResp.Result.Token == "" {
		t.Fatalf("getToken = %+v, want status=0 and non-empty token", tokResp)
	}
	zncTok := tokResp.Result.Token

	// A ZNC token must not be spendable as a BAAS access token or id_token.
	baasReq := httptest.NewRequest("GET", "https://"+core.BaasHost+"/1.0.0/users/me", nil)
	baasReq.Header.Set("Authorization", "Bearer "+zncTok)
	if s.BearerUser(baasReq) != nil {
		t.Fatal("znc token was accepted as a BAAS bearer token")
	}
	if _, ok := s.PIDForIDToken(zncTok); ok {
		t.Fatal("znc token was accepted as a BAAS id_token")
	}

	// 2. joinRoom and activateRoom both return status=0, interval>0, and stable roomId.
	for _, action := range []string{"joinRoom", "activateRoom"} {
		rec = hostReq(s, "api-lp1.znc.srv.nintendo.net", "POST", "/v1/NX/"+action, zncTok,
			`{"requestId":2,"parameter":{"sessionId":451565,"gameModeId":1,"channel":0,"createIfNotExist":true}}`)
		if rec.Code != 200 {
			t.Fatalf("%s status = %d %s", action, rec.Code, rec.Body.String())
		}
		var joinResp struct {
			Status int `json:"status"`
			Result struct {
				Interval uint32 `json:"interval"`
				RoomID   uint64 `json:"roomId"`
			} `json:"result"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &joinResp); err != nil {
			t.Fatalf("%s decode: %v", action, err)
		}
		if joinResp.Status != 0 || joinResp.Result.Interval == 0 || joinResp.Result.RoomID != 451565 {
			t.Fatalf("%s = %+v, want status=0 interval>0 roomId=451565", action, joinResp)
		}
	}

	// 3. ping returns status=0 and interval>0.
	rec = hostReq(s, "api-lp1.znc.srv.nintendo.net", "POST", "/v1/NX/ping", zncTok,
		`{"requestId":3,"parameter":{"roomId":451565}}`)
	if rec.Code != 200 {
		t.Fatalf("ping status = %d %s", rec.Code, rec.Body.String())
	}
	var pingResp struct {
		Status int `json:"status"`
		Result struct {
			Interval uint32 `json:"interval"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pingResp); err != nil {
		t.Fatalf("ping decode: %v", err)
	}
	if pingResp.Status != 0 || pingResp.Result.Interval == 0 {
		t.Fatalf("ping = %+v, want status=0 interval>0", pingResp)
	}

	// 4. Empty-response actions return status=0.
	for _, action := range []string{
		"changeChannel", "setVoiceChatChannel", "setRoomStatus",
		"changeRoomStatus", "leaveRoom", "deactivateRoom",
	} {
		rec = hostReq(s, "api-lp1.znc.srv.nintendo.net", "POST", "/v1/NX/"+action, zncTok,
			`{"requestId":4,"parameter":{"roomId":451565}}`)
		if rec.Code != 200 {
			t.Fatalf("%s status = %d %s", action, rec.Code, rec.Body.String())
		}
		var empty struct {
			Status int `json:"status"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &empty); err != nil || empty.Status != 0 {
			t.Fatalf("%s = %s, want status=0", action, rec.Body.String())
		}
	}
}

// TestZncAPIRejectsBadTokensAndUnknownRoutes ensures bad credentials return ZNC's
// InvalidAccessToken status (9403) inside HTTP 200 (so NEX can parse and refresh),
// while unknown actions and non-api hosts stay 404.
func TestZncAPIRejectsBadTokensAndUnknownRoutes(t *testing.T) {
	s := linkedServer(t)
	u, _ := s.Store.NewUser()
	baasAccess := s.baasSvc().AccessToken(u.ID, 2, u.BsDid, "", "")
	baasID := s.baasSvc().IDToken(u, nil, "SplatoonHost", nil)
	expiredID := token.SignJWT(
		map[string]any{"alg": "RS256", "typ": "JWT", "kid": s.IDKid},
		map[string]any{"iss": core.BaasIssuer, "sub": u.ID, "typ": "id_token", "exp": time.Now().Add(-time.Minute).Unix()},
		s.Key,
	)

	// getToken rejects missing, junk, expired, or wrong-type tokens with status=9403.
	for name, tok := range map[string]string{
		"empty":       "",
		"junk":        "not.a.jwt",
		"baas_access": baasAccess,
		"na_id":       naIDTokenFor(s),
		"expired_id":  expiredID,
	} {
		rec := hostReq(s, "api-lp1.znc.srv.nintendo.net", "POST", "/v1/NX/getToken", "",
			`{"requestId":1,"parameter":{"nsaIdToken":"`+tok+`"}}`)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"status":9403`) {
			t.Errorf("getToken(%s) = %d %s, want 200 with status 9403", name, rec.Code, rec.Body.String())
		}
	}

	// Authenticated routes reject missing, BAAS access, or BAAS id tokens with status=9403.
	for name, tok := range map[string]string{
		"missing":     "",
		"junk":        "not.a.jwt",
		"baas_access": baasAccess,
		"baas_id":     baasID,
	} {
		rec := hostReq(s, "api-lp1.znc.srv.nintendo.net", "POST", "/v1/NX/joinRoom", tok,
			`{"requestId":2,"parameter":{"sessionId":1}}`)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"status":9403`) {
			t.Errorf("joinRoom(%s) = %d %s, want 200 with status 9403", name, rec.Code, rec.Body.String())
		}
	}

	// Unknown /v1/NX action and wrong host stay 404.
	if rec := hostReq(s, "api-lp1.znc.srv.nintendo.net", "POST", "/v1/NX/unknownAction", "", `{}`); rec.Code != 404 {
		t.Errorf("unknown action = %d, want 404", rec.Code)
	}
	if rec := hostReq(s, "api-lp1.znc.srv.nintendo.net", "GET", "/v1/NX/getToken", "", ""); rec.Code != 404 {
		t.Errorf("GET getToken = %d, want 404", rec.Code)
	}
	if rec := hostReq(s, "web-lp1.znc.srv.nintendo.net", "POST", "/v1/NX/getToken", "", `{}`); rec.Code != 404 {
		t.Errorf("web host /v1/NX/getToken = %d, want 404", rec.Code)
	}
}
