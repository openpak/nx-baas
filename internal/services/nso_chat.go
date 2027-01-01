package services

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"nx-baas/internal/core"
	"nx-baas/internal/httpx"
	"nx-baas/internal/identity"
	"nx-baas/internal/store"
	"nx-baas/internal/token"
	"nx-baas/redact"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	chatTokenIssuer       = "https://lp1.nso.nintendo.net"
	chatTokenType         = "chat_device"
	chatTokenScope        = "chat:dm"
	chatTokenTTL          = 24 * time.Hour
	chatMaxBodyBytes      = 500
	chatMaxIdempotencyLen = 128
	chatDefaultLimit      = 30
	chatMaxLimit          = 100
	chatPageSize          = 200
	chatMaxPages          = 25
	chatMaxPollTimeout    = 25 * time.Second
	chatDefaultTimeout    = 25 * time.Second
	chatPreviewMaxRunes   = 120
	chatEventBatchLimit   = 50
)

// chatPollInterval controls the fallback re-poll cadence during long-poll waits
// in GET /_openpak/chat/events. Overridden in tests for fast assertions.
var chatPollInterval = 2 * time.Second

type chatConversationDTO struct {
	PeerID        string `json:"peer_id"`
	Username      string `json:"username"`
	NSAID         uint64 `json:"nsa_id"`
	AvatarURL     string `json:"avatar_url"`
	Unread        bool   `json:"unread"`
	LastMessage   string `json:"last_message"`
	LastMessageID string `json:"last_message_id"`
	LastSentAt    string `json:"last_sent_at"`
}

type chatMessageDTO struct {
	ID          string `json:"id"`
	FromAccount string `json:"from_account"`
	ToAccount   string `json:"to_account"`
	Body        string `json:"body"`
	SentAt      string `json:"sent_at"`
	Mine        bool   `json:"mine"`
}

type chatEventDTO struct {
	MessageID    string `json:"message_id"`
	FromAccount  string `json:"from_account"`
	FromUsername string `json:"from_username"`
	FromNSAID    uint64 `json:"from_nsa_id"`
	Preview      string `json:"preview,omitempty"`
	SentAt       string `json:"sent_at"`
}

type communityPreview struct {
	Name   string `json:"from_username"`
	Text   string `json:"preview"`
	Avatar uint64 `json:"from_nsa_id"`
}

type chatEventsResponseDTO struct {
	CommunityPreview *communityPreview `json:"community_preview,omitempty"`
	CommunityDM      string            `json:"community_dm,omitempty"`
	LatestID         string            `json:"latest_id"`
	Events           []chatEventDTO    `json:"events"`
}

type chatDeviceTokenDTO struct {
	Token     string `json:"token"`
	TokenType string `json:"token_type"`
	Scope     string `json:"scope"`
	ExpiresAt string `json:"expires_at"`
	ExpiresIn int64  `json:"expires_in"`
}

type chatSendRequest struct {
	Body string `json:"body"`
}

type chatPeerInfo struct {
	username  string
	nsaID     uint64
	avatarURL string
}

// NotifyChatMessage wakes any active GET /_openpak/chat/events long-poll
// waiters for accountID. Safe to call when no waiters are registered.
func (s *Service) NotifyChatMessage(accountID string) {
	if s == nil || accountID == "" {
		return
	}
	s.chatMu.Lock()
	waiters := s.chatWaiters[accountID]
	for ch := range waiters {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	s.chatMu.Unlock()
}

func (s *Service) addChatWaiter(accountID string) (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.chatMu.Lock()
	if s.chatWaiters == nil {
		s.chatWaiters = map[string]map[chan struct{}]struct{}{}
	}
	set := s.chatWaiters[accountID]
	if set == nil {
		set = map[chan struct{}]struct{}{}
		s.chatWaiters[accountID] = set
	}
	set[ch] = struct{}{}
	s.chatMu.Unlock()
	return ch, func() {
		s.chatMu.Lock()
		if set := s.chatWaiters[accountID]; set != nil {
			delete(set, ch)
			if len(set) == 0 {
				delete(s.chatWaiters, accountID)
			}
		}
		s.chatMu.Unlock()
	}
}

func (s *Service) nsoChat(w http.ResponseWriter, r *http.Request, body []byte) {
	if s.Chat == nil {
		httpx.APIErr(w, http.StatusServiceUnavailable, "chat unavailable")
		return
	}
	p := r.URL.Path
	switch {
	case p == "/_openpak/chat/conversations":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.chatListConversations(w, r)
	case p == "/_openpak/chat/events":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.chatEvents(w, r)
	case p == "/_openpak/chat/device-token":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.chatMintDeviceToken(w, r)
	case strings.HasPrefix(p, "/_openpak/chat/conversations/") && strings.HasSuffix(p, "/messages"):
		peerID := strings.TrimSuffix(strings.TrimPrefix(p, "/_openpak/chat/conversations/"), "/messages")
		if peerID == "" || strings.Contains(peerID, "/") {
			httpx.APIErr(w, http.StatusNotFound, "not found")
			return
		}
		switch r.Method {
		case http.MethodGet:
			s.chatListMessages(w, r, peerID)
		case http.MethodPost:
			s.chatSendMessage(w, r, peerID, body)
		default:
			w.Header().Set("Allow", "GET, POST")
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	default:
		httpx.APIErr(w, http.StatusNotFound, "not found")
	}
}

func (s *Service) mintChatDeviceToken(ctx context.Context, account string, pid uint64) (string, time.Time) {
	if s.Key == nil || account == "" {
		return "", time.Time{}
	}
	now := time.Now().UTC().Truncate(time.Second)
	exp := now.Add(chatTokenTTL)
	claims := map[string]any{
		"iss":   chatTokenIssuer,
		"sub":   account,
		"typ":   chatTokenType,
		"scope": chatTokenScope,
		"iat":   now.Unix(),
		"exp":   exp.Unix(),
	}
	if pid != 0 {
		claims["pid"] = strconv.FormatUint(pid, 10)
		if link := s.alertLink(ctx, account, pid); link != "" {
			claims["openpak:alert_link"] = link
		}
	}
	tok := token.SignJWT(
		map[string]any{"alg": "RS256", "typ": "JWT", "kid": s.AccKid},
		claims,
		s.Key,
	)
	return tok, exp
}

func (s *Service) parseChatDeviceToken(raw string) (account string, pid uint64, link string, ok bool) {
	if s.Key == nil || raw == "" {
		return "", 0, "", false
	}
	claims, err := token.ParseJWT(raw, &s.Key.PublicKey)
	if err != nil {
		return "", 0, "", false
	}
	if httpx.Str(claims, "iss") != chatTokenIssuer ||
		httpx.Str(claims, "typ") != chatTokenType ||
		httpx.Str(claims, "scope") != chatTokenScope {
		return "", 0, "", false
	}
	exp, hasExp := claims["exp"].(float64)
	if !hasExp || int64(exp) <= time.Now().Unix() {
		return "", 0, "", false
	}
	sub := httpx.Str(claims, "sub")
	if sub == "" {
		return "", 0, "", false
	}
	if pStr := httpx.Str(claims, "pid"); pStr != "" {
		pid, _ = strconv.ParseUint(pStr, 10, 64)
	}
	return sub, pid, httpx.Str(claims, "openpak:alert_link"), true
}

func (s *Service) chatIdentity(r *http.Request) (account string, pid uint64, reason string) {
	account, pid, reason = s.lobbyIdentity(r)
	if account != "" || reason == "locked" || reason == "header_mismatch" {
		return account, pid, reason
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if raw, ok := strings.CutPrefix(auth, "Bearer "); ok {
		raw = strings.TrimSpace(raw)
		if sub, tpid, _, valid := s.parseChatDeviceToken(raw); valid {
			if s.Locks != nil && s.Locks.AccountLock(sub) != "" {
				return "", 0, "locked"
			}
			return sub, tpid, ""
		}
		return "", 0, "bad_token"
	}
	return "", 0, reason
}

func writeChatAuthErr(w http.ResponseWriter, reason string) {
	if reason == "locked" {
		httpx.APIErr(w, http.StatusForbidden, "account locked")
		return
	}
	httpx.APIErr(w, http.StatusUnauthorized, "unauthorized")
}

func writeChatUpstreamErr(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, ErrChatNotAllowed):
		httpx.APIErr(w, http.StatusForbidden, "only friends can message each other")
	case errors.Is(err, ErrChatInvalid):
		httpx.APIErr(w, http.StatusBadRequest, "invalid message")
	case errors.Is(err, ErrChatNotFound):
		httpx.APIErr(w, http.StatusNotFound, "not found")
	default:
		log.Printf("[nso] chat %s failed: %v", op, redact.Err(err))
		httpx.APIErr(w, http.StatusServiceUnavailable, "chat unavailable")
	}
}

func (s *Service) chatMintDeviceToken(w http.ResponseWriter, r *http.Request) {
	account, pid, reason := s.lobbyIdentity(r)
	if account == "" {
		writeChatAuthErr(w, reason)
		return
	}
	tok, exp := s.mintChatDeviceToken(r.Context(), account, pid)
	if tok == "" {
		httpx.APIErr(w, http.StatusServiceUnavailable, "chat unavailable")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, chatDeviceTokenDTO{
		Token:     tok,
		TokenType: "Bearer",
		Scope:     chatTokenScope,
		ExpiresAt: exp.Format(time.RFC3339),
		ExpiresIn: int64(chatTokenTTL.Seconds()),
	})
}

func (s *Service) chatListConversations(w http.ResponseWriter, r *http.Request) {
	account, _, reason := s.chatIdentity(r)
	if account == "" {
		writeChatAuthErr(w, reason)
		return
	}
	convs, err := s.Chat.ListConversations(r.Context(), account)
	if err != nil {
		writeChatUpstreamErr(w, "conversations", err)
		return
	}
	sort.SliceStable(convs, func(i, j int) bool {
		ti, tj := convs[i].Newest.SentAt, convs[j].Newest.SentAt
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return convs[i].Newest.ID > convs[j].Newest.ID
	})
	cache := map[string]chatPeerInfo{}
	out := make([]chatConversationDTO, 0, len(convs))
	for _, c := range convs {
		if c.Peer == "" || c.Peer == account {
			continue
		}
		peer := s.resolveChatPeer(c.Peer, cache)
		item := chatConversationDTO{
			PeerID:      c.Peer,
			Username:    peer.username,
			NSAID:       peer.nsaID,
			AvatarURL:   peer.avatarURL,
			Unread:      c.UnreadCount > 0,
			LastMessage: chatPreview(c.Newest),
		}
		if c.Newest.ID != 0 {
			item.LastMessageID = strconv.FormatInt(c.Newest.ID, 10)
		}
		if !c.Newest.SentAt.IsZero() {
			item.LastSentAt = c.Newest.SentAt.UTC().Format(time.RFC3339)
		}
		out = append(out, item)
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) chatListMessages(w http.ResponseWriter, r *http.Request, peerID string) {
	account, _, reason := s.chatIdentity(r)
	if account == "" {
		writeChatAuthErr(w, reason)
		return
	}
	if peerID == account {
		httpx.APIErr(w, http.StatusBadRequest, "cannot message yourself")
		return
	}
	q := r.URL.Query()
	var beforeID int64
	if raw := strings.TrimSpace(q.Get("before")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			httpx.APIErr(w, http.StatusBadRequest, "invalid before cursor")
			return
		}
		beforeID = v
	}
	limit := chatDefaultLimit
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			httpx.APIErr(w, http.StatusBadRequest, "invalid limit")
			return
		}
		if v > chatMaxLimit {
			v = chatMaxLimit
		}
		limit = v
	}
	var filtered []ChatMessage
	var afterID int64
	for page := 0; page < chatMaxPages; page++ {
		batch, err := s.Chat.ListMessages(r.Context(), account, peerID, afterID, chatPageSize)
		if err != nil {
			writeChatUpstreamErr(w, "messages", err)
			return
		}
		if len(batch) == 0 {
			break
		}
		for _, m := range batch {
			if beforeID > 0 && m.ID >= beforeID {
				continue
			}
			if m.Kind != "" && m.Kind != "text" {
				continue
			}
			filtered = append(filtered, m)
		}
		lastID := batch[len(batch)-1].ID
		if len(batch) < chatPageSize || lastID <= afterID || (beforeID > 0 && lastID >= beforeID) {
			break
		}
		afterID = lastID
	}
	if len(filtered) > limit {
		filtered = filtered[len(filtered)-limit:]
	}
	out := make([]chatMessageDTO, 0, len(filtered))
	for _, m := range filtered {
		out = append(out, chatMessageToDTO(m, account))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) chatSendMessage(w http.ResponseWriter, r *http.Request, peerID string, body []byte) {
	account, _, reason := s.chatIdentity(r)
	if account == "" {
		writeChatAuthErr(w, reason)
		return
	}
	if peerID == account {
		httpx.APIErr(w, http.StatusBadRequest, "cannot message yourself")
		return
	}
	var req chatSendRequest
	if err := json.Unmarshal(body, &req); err != nil {
		httpx.APIErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	msg := strings.TrimSpace(req.Body)
	if len(msg) == 0 {
		httpx.APIErr(w, http.StatusBadRequest, "message body is required")
		return
	}
	if len(msg) > chatMaxBodyBytes {
		httpx.APIErr(w, http.StatusBadRequest, "message body exceeds 500 bytes")
		return
	}
	if !utf8.ValidString(msg) {
		httpx.APIErr(w, http.StatusBadRequest, "message body must be valid UTF-8")
		return
	}
	dedupKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(dedupKey) > chatMaxIdempotencyLen {
		httpx.APIErr(w, http.StatusBadRequest, "idempotency key too long")
		return
	}
	sent, dup, err := s.Chat.SendMessage(r.Context(), account, peerID, msg, dedupKey)
	if err != nil {
		writeChatUpstreamErr(w, "send", err)
		return
	}
	if !dup {
		s.NotifyChatMessage(peerID)
	}
	statusCode := http.StatusCreated
	if dup {
		statusCode = http.StatusOK
	}
	httpx.WriteJSON(w, statusCode, chatMessageToDTO(sent, account))
}

func (s *Service) chatEvents(w http.ResponseWriter, r *http.Request) {
	account, _, reason := s.chatIdentity(r)
	if account == "" {
		writeChatAuthErr(w, reason)
		return
	}
	q := r.URL.Query()
	var afterID int64
	if raw := strings.TrimSpace(q.Get("after_id")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			httpx.APIErr(w, http.StatusBadRequest, "invalid after_id")
			return
		}
		afterID = v
	}
	timeout, err := parseChatPollTimeout(q.Get("timeout"))
	if err != nil {
		httpx.APIErr(w, http.StatusBadRequest, "invalid timeout")
		return
	}
	var waitCh chan struct{}
	if timeout > 0 {
		var cleanup func()
		waitCh, cleanup = s.addChatWaiter(account)
		defer cleanup()
	}
	resp, err := s.pollChatEvents(r.Context(), account, afterID)
	if err != nil {
		writeChatUpstreamErr(w, "events", err)
		return
	}
	if len(resp.Events) > 0 || timeout <= 0 {
		s.writeChatEvents(w, r, account, resp)
		return
	}
	if signal, preview := s.communityAlert(r, account); strings.HasSuffix(signal, ":1") {
		resp.CommunityDM = signal
		resp.CommunityPreview = preview
		s.writeChatEvents(w, r, account, resp)
		return
	}

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(chatPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-deadline.C:
			s.writeChatEvents(w, r, account, resp)
			return
		case <-waitCh:
			next, err := s.pollChatEvents(r.Context(), account, afterID)
			if err != nil {
				writeChatUpstreamErr(w, "events", err)
				return
			}
			if len(next.Events) > 0 {
				s.writeChatEvents(w, r, account, next)
				return
			}
			resp = next
		case <-ticker.C:
			next, err := s.pollChatEvents(r.Context(), account, afterID)
			if err != nil {
				writeChatUpstreamErr(w, "events", err)
				return
			}
			if len(next.Events) > 0 {
				s.writeChatEvents(w, r, account, next)
				return
			}
			if signal, preview := s.communityAlert(r, account); strings.HasSuffix(signal, ":1") {
				next.CommunityDM = signal
				next.CommunityPreview = preview
				s.writeChatEvents(w, r, account, next)
				return
			}
			resp = next
		}
	}
}

func (s *Service) pollChatEvents(ctx context.Context, account string, afterID int64) (chatEventsResponseDTO, error) {
	convs, err := s.Chat.ListConversations(ctx, account)
	if err != nil {
		return chatEventsResponseDTO{}, err
	}
	latestID := afterID
	var incoming []ChatMessage
	for _, c := range convs {
		if c.Newest.ID > latestID {
			latestID = c.Newest.ID
		}
		if c.Newest.ID <= afterID || c.Peer == "" || c.Peer == account {
			continue
		}
		if afterID > 0 {
			msgs, err := s.Chat.ListMessages(ctx, account, c.Peer, afterID, chatEventBatchLimit)
			if err != nil {
				return chatEventsResponseDTO{}, err
			}
			for _, m := range msgs {
				if m.ID > latestID {
					latestID = m.ID
				}
				if m.ID > afterID && m.FromAccount != account {
					incoming = append(incoming, m)
				}
			}
		} else if c.Newest.FromAccount != account {
			incoming = append(incoming, c.Newest)
		}
	}
	sort.Slice(incoming, func(i, j int) bool {
		return incoming[i].ID < incoming[j].ID
	})
	cache := map[string]chatPeerInfo{}
	events := make([]chatEventDTO, 0, len(incoming))
	for _, m := range incoming {
		peer := s.resolveChatPeer(m.FromAccount, cache)
		ev := chatEventDTO{
			MessageID:    strconv.FormatInt(m.ID, 10),
			FromAccount:  m.FromAccount,
			FromUsername: peer.username,
			FromNSAID:    peer.nsaID,
			Preview:      chatEventPreview(m),
		}
		if !m.SentAt.IsZero() {
			ev.SentAt = m.SentAt.UTC().Format(time.RFC3339)
		}
		events = append(events, ev)
	}
	return chatEventsResponseDTO{
		LatestID: strconv.FormatInt(latestID, 10),
		Events:   events,
	}, nil
}

func parseChatPollTimeout(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return chatDefaultTimeout, nil
	}
	var d time.Duration
	if secs, err := strconv.ParseInt(raw, 10, 64); err == nil {
		d = time.Duration(secs) * time.Second
	} else {
		var err error
		d, err = time.ParseDuration(raw)
		if err != nil {
			return 0, err
		}
	}
	if d < 0 {
		return 0, nil
	}
	if d > chatMaxPollTimeout {
		return chatMaxPollTimeout, nil
	}
	return d, nil
}

func chatMessageToDTO(m ChatMessage, selfAccount string) chatMessageDTO {
	dto := chatMessageDTO{
		ID:          strconv.FormatInt(m.ID, 10),
		FromAccount: m.FromAccount,
		ToAccount:   m.ToAccount,
		Body:        m.Body,
		Mine:        m.FromAccount == selfAccount,
	}
	if !m.SentAt.IsZero() {
		dto.SentAt = m.SentAt.UTC().Format(time.RFC3339)
	}
	return dto
}

func chatPreview(m ChatMessage) string {
	if m.Kind != "" && m.Kind != "text" {
		return "[" + strings.ReplaceAll(m.Kind, "_", " ") + "]"
	}
	text := strings.TrimSpace(strings.ReplaceAll(m.Body, "\n", " "))
	runes := []rune(text)
	if len(runes) > chatPreviewMaxRunes {
		return string(runes[:chatPreviewMaxRunes-1]) + "…"
	}
	return text
}

func chatEventPreview(m ChatMessage) string {
	text := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(chatPreview(m), "\r", " "), "\t", " "))
	runes := []rune(text)
	const maxRunes = 48
	if len(runes) > maxRunes {
		return string(runes[:maxRunes-1]) + "…"
	}
	return text
}

func (s *Service) resolveChatPeer(peerID string, cache map[string]chatPeerInfo) chatPeerInfo {
	if info, ok := cache[peerID]; ok {
		return info
	}
	info := chatPeerInfo{}
	var baasUID string
	var pid uint64
	if proj, ok := s.Acct.(interface {
		LookupProjection(string) (identity.Projection, bool)
	}); ok {
		if pr, found := proj.LookupProjection(peerID); found {
			baasUID = pr.BaasUserID
			pid = pr.PID
			info.username = pr.Nickname
		}
	}
	if s.Store != nil {
		var u *store.User
		if baasUID != "" {
			u = s.Store.User(baasUID)
		}
		if u == nil && pid != 0 {
			u = s.Store.UserByPID(pid)
		}
		if u != nil {
			if u.Nickname != "" {
				info.username = u.Nickname
			}
			if baasUID == "" {
				baasUID = u.ID
			}
			if u.Avatar != "" {
				info.avatarURL = core.AvatarURL(u.PID, u.Avatar, u.AvatarAt)
			} else if u.ThumbnailURL != "" {
				info.avatarURL = u.ThumbnailURL
			}
		}
	}
	if baasUID != "" {
		info.nsaID, _ = strconv.ParseUint(baasUID, 16, 64)
	}
	if info.username == "" {
		if prof, ok := s.Acct.(interface {
			CoreProfile(string) (identity.CoreProfile, error)
		}); ok {
			if cp, err := prof.CoreProfile(peerID); err == nil && cp.DisplayName != "" {
				info.username = cp.DisplayName
			}
		}
	}
	if info.username == "" {
		info.username = peerID
	}
	cache[peerID] = info
	return info
}
