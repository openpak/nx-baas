package services

// The NEX SmartDeviceVoiceChat HTTP API (api-<env>.znc.srv.nintendo.net/v1/NX/*).
//
// Switch NEX titles call this API when a player creates or joins a room with voice chat
// enabled (e.g. Splatoon 2 Private Battles with voice chat on, MK8D private rooms, Mario
// Party Superstars). The console carries no audio itself — OpenPak's voice chat runs in
// the companion app via switch-nex's gathering lookup — but NEX's SmartDeviceVoiceChat
// client treats HTTP 404 from api-<env>.znc.srv.nintendo.net as Transport::NotFound
// (0x80050018 -> Switch error 2306-0524). While MK8D ignored that error, Splatoon 2
// v5.5.2 treats it as fatal and aborts Private Battle creation with 2306-0524.
//
// Wire shapes verified from the Switch NEX SDK (nn::nex::SmartDeviceVoiceChat*):
//   - HTTP 1..299 parses JSON; HTTP 404 maps to 0x80050018 (2306-0524).
//   - status == 0 -> Core::Success; status 9403/9404 -> 0x80720004 InvalidAccessToken
//     (which causes NEX to refresh via getToken and retry).
//   - POST /v1/NX/getToken:
//       req:  {"requestId":<u32>,"parameter":{"nsaIdToken":"<BAAS id_token>"}}
//       resp: {"status":0,"result":{"token":"<opaque bearer token>"}}
//   - POST /v1/NX/joinRoom (and earlier NEX /v1/NX/activateRoom):
//       auth: Authorization: Bearer <token>
//       req:  {"requestId":<u32>,"parameter":{"sessionId":<u64>,"gameModeId":<u32>,"channel":<u32>,"createIfNotExist":<bool>}}
//       resp: {"status":0,"result":{"interval":<u32 seconds>,"roomId":<u64>}}
//   - POST /v1/NX/ping:
//       auth: Authorization: Bearer <token>
//       req:  {"requestId":<u32>,"parameter":{"roomId":<u64>}}
//       resp: {"status":0,"result":{"interval":<u32 seconds>}}
//   - POST /v1/NX/leaveRoom, /v1/NX/deactivateRoom, /v1/NX/changeChannel,
//     /v1/NX/setVoiceChatChannel, /v1/NX/setRoomStatus, /v1/NX/changeRoomStatus:
//       auth: Authorization: Bearer <token>
//       resp: {"status":0}

import (
	"encoding/json"
	"hash/fnv"
	"log"
	"math"
	"net/http"
	"nx-baas/internal/core"
	"nx-baas/internal/httpx"
	"nx-baas/internal/token"
	"nx-baas/redact"
	"strconv"
	"strings"
	"time"
)

const (
	zncIssuer          = "https://api-lp1.znc.srv.nintendo.net"
	zncTokenType       = "znc_token"
	zncTokenTTL        = time.Hour
	zncPingIntervalSec = 60
	zncStatusOK        = 0
	zncStatusBadToken  = 9403
)

type zncRequest struct {
	RequestID json.RawMessage `json:"requestId"`
	Parameter struct {
		NSAIdToken       string          `json:"nsaIdToken"`
		SessionID        json.RawMessage `json:"sessionId"`
		GameModeID       json.RawMessage `json:"gameModeId"`
		Channel          json.RawMessage `json:"channel"`
		CreateIfNotExist bool            `json:"createIfNotExist"`
		RoomID           json.RawMessage `json:"roomId"`
	} `json:"parameter"`
}

// ZncAPI serves api-<env>.znc.srv.nintendo.net for NEX SmartDeviceVoiceChat calls.
// Unknown paths keep returning a logged 404 so unmapped calls surface immediately.
func (s *Service) ZncAPI(w http.ResponseWriter, r *http.Request, body []byte) {
	p := r.URL.Path
	if r.Method != http.MethodPost || !strings.HasPrefix(p, "/v1/NX/") {
		httpx.Dump(r, body, "!! UNHANDLED znc api")
		httpx.WriteJSON(w, http.StatusNotFound, map[string]any{"status": 404, "title": "not found"})
		return
	}
	var req zncRequest
	if len(body) > 0 {
		_ = json.Unmarshal(body, &req)
	}
	host := httpx.HostOf(r)
	action := strings.TrimPrefix(p, "/v1/NX/")

	if action == "getToken" {
		sub, ok := s.verifyZncNSAIdToken(req.Parameter.NSAIdToken)
		if !ok {
			log.Printf("[znc] %s%s invalid nsaIdToken ua=%q -> status=%d", host, redact.Path(p), redact.IDs(r.UserAgent()), zncStatusBadToken)
			httpx.WriteJSON(w, http.StatusOK, map[string]any{
				"status":       zncStatusBadToken,
				"errorMessage": "Invalid token",
			})
			return
		}
		tok := s.mintZncToken(sub)
		log.Printf("[znc] %s%s sub=%s ua=%q -> ok", host, redact.Path(p), redact.Tag(sub), redact.IDs(r.UserAgent()))
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"status": zncStatusOK,
			"result": map[string]any{
				"token": tok,
			},
		})
		return
	}

	switch action {
	case "joinRoom", "activateRoom", "ping", "leaveRoom", "deactivateRoom",
		"changeChannel", "setVoiceChatChannel", "setRoomStatus", "changeRoomStatus":
	default:
		httpx.Dump(r, body, "!! UNHANDLED znc api action")
		httpx.WriteJSON(w, http.StatusNotFound, map[string]any{"status": 404, "title": "not found"})
		return
	}

	sub, ok := s.verifyZncBearer(r)
	if !ok {
		log.Printf("[znc] %s%s invalid bearer ua=%q -> status=%d", host, redact.Path(p), redact.IDs(r.UserAgent()), zncStatusBadToken)
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"status":       zncStatusBadToken,
			"errorMessage": "Invalid token",
		})
		return
	}

	switch action {
	case "joinRoom", "activateRoom":
		roomID := deriveZncRoomID(sub, req.Parameter.SessionID)
		log.Printf("[znc] %s%s sub=%s roomId=%d ua=%q -> ok", host, redact.Path(p), redact.Tag(sub), roomID, redact.IDs(r.UserAgent()))
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"status": zncStatusOK,
			"result": map[string]any{
				"interval": zncPingIntervalSec,
				"roomId":   roomID,
			},
		})
	case "ping":
		log.Printf("[znc] %s%s sub=%s ua=%q -> ok", host, redact.Path(p), redact.Tag(sub), redact.IDs(r.UserAgent()))
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"status": zncStatusOK,
			"result": map[string]any{
				"interval": zncPingIntervalSec,
			},
		})
	default:
		log.Printf("[znc] %s%s sub=%s ua=%q -> ok", host, redact.Path(p), redact.Tag(sub), redact.IDs(r.UserAgent()))
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"status": zncStatusOK,
		})
	}
}

func (s *Service) verifyZncNSAIdToken(raw string) (string, bool) {
	if raw == "" || s.Key == nil {
		return "", false
	}
	c, err := token.ParseJWT(raw, &s.Key.PublicKey)
	if err != nil {
		return "", false
	}
	if httpx.Str(c, "typ") != "id_token" || httpx.Str(c, "iss") != core.BaasIssuer {
		return "", false
	}
	exp, ok := c["exp"].(float64)
	if !ok || int64(exp) <= time.Now().Unix() {
		return "", false
	}
	sub := httpx.Str(c, "sub")
	if sub == "" {
		return "", false
	}
	return sub, true
}

func (s *Service) mintZncToken(sub string) string {
	now := time.Now().Unix()
	return token.SignJWT(
		map[string]any{"alg": "RS256", "typ": "JWT", "kid": s.AccKid},
		map[string]any{
			"iss": zncIssuer,
			"sub": sub,
			"typ": zncTokenType,
			"iat": now,
			"exp": now + int64(zncTokenTTL.Seconds()),
		},
		s.Key,
	)
}

func (s *Service) verifyZncBearer(r *http.Request) (string, bool) {
	if s.Key == nil {
		return "", false
	}
	c := s.Bearer(r)
	if c == nil {
		return "", false
	}
	if httpx.Str(c, "typ") != zncTokenType || httpx.Str(c, "iss") != zncIssuer {
		return "", false
	}
	exp, ok := c["exp"].(float64)
	if !ok || int64(exp) <= time.Now().Unix() {
		return "", false
	}
	sub := httpx.Str(c, "sub")
	if sub == "" {
		return "", false
	}
	return sub, true
}

// deriveZncRoomID returns a positive 63-bit room id (valid as both int64 and uint64 in
// RapidJSON). When sessionId is a positive integer, it is reused directly so players in
// the same NEX gathering receive the same roomId; otherwise a deterministic hash is used.
func deriveZncRoomID(sub string, rawSessionID json.RawMessage) uint64 {
	s := strings.TrimSpace(string(rawSessionID))
	if unquoted, err := strconv.Unquote(s); err == nil {
		s = strings.TrimSpace(unquoted)
	}
	if n, err := strconv.ParseUint(s, 10, 64); err == nil && n > 0 && n <= math.MaxInt64 {
		return n
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(sub))
	_, _ = h.Write([]byte{':'})
	_, _ = h.Write([]byte(s))
	id := h.Sum64() & math.MaxInt64
	if id == 0 {
		return 1
	}
	return id
}
