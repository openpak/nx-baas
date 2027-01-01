package services

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"nx-baas/internal/bans"
	"nx-baas/internal/core"
	"nx-baas/internal/identity"
	"nx-baas/internal/store"
	"nx-baas/internal/token"
	"strings"
	"sync"
	"testing"
	"time"

	accountv1 "github.com/openpak/account-api/openpak/account/v1"
)

type fakeChatClient struct {
	mu      sync.Mutex
	nextID  int64
	msgs    []ChatMessage
	unread  map[string]int64
	dedup   map[string]ChatMessage
	sendErr error
	listErr error
}

func newFakeChatClient() *fakeChatClient {
	return &fakeChatClient{
		nextID: 1,
		unread: map[string]int64{},
		dedup:  map[string]ChatMessage{},
	}
}

func (f *fakeChatClient) add(from, to, kind, body string, at time.Time) ChatMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := ChatMessage{
		ID:          f.nextID,
		FromAccount: from,
		ToAccount:   to,
		Kind:        kind,
		Body:        body,
		SentAt:      at.UTC(),
	}
	f.nextID++
	f.msgs = append(f.msgs, m)
	return m
}

func (f *fakeChatClient) ListConversations(_ context.Context, account string) ([]ChatConversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	newest := map[string]ChatMessage{}
	for _, m := range f.msgs {
		var peer string
		switch {
		case m.FromAccount == account:
			peer = m.ToAccount
		case m.ToAccount == account:
			peer = m.FromAccount
		default:
			continue
		}
		if cur, ok := newest[peer]; !ok || m.ID > cur.ID {
			newest[peer] = m
		}
	}
	out := make([]ChatConversation, 0, len(newest))
	for peer, m := range newest {
		out = append(out, ChatConversation{
			Peer:        peer,
			Newest:      m,
			UnreadCount: f.unread[peer],
		})
	}
	return out, nil
}

func (f *fakeChatClient) ListMessages(_ context.Context, account, peer string, afterID int64, limit int32) ([]ChatMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []ChatMessage
	for _, m := range f.msgs {
		inPair := (m.FromAccount == account && m.ToAccount == peer) || (m.FromAccount == peer && m.ToAccount == account)
		if !inPair || m.ID <= afterID {
			continue
		}
		out = append(out, m)
		if limit > 0 && int32(len(out)) >= limit {
			break
		}
	}
	return out, nil
}

func (f *fakeChatClient) SendMessage(_ context.Context, from, to, body, dedupKey string) (ChatMessage, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return ChatMessage{}, false, f.sendErr
	}
	if dedupKey != "" {
		k := from + ":" + dedupKey
		if prev, ok := f.dedup[k]; ok {
			return prev, true, nil
		}
	}
	m := ChatMessage{
		ID:          f.nextID,
		FromAccount: from,
		ToAccount:   to,
		Kind:        "text",
		Body:        body,
		SentAt:      time.Now().UTC().Truncate(time.Second),
	}
	f.nextID++
	f.msgs = append(f.msgs, m)
	if dedupKey != "" {
		f.dedup[from+":"+dedupKey] = m
	}
	return m, false, nil
}

type fakeChatBackend struct {
	alertLink func() string
	identity.Backend
	byPID   map[uint64]string
	proj    map[string]identity.Projection
	profile map[string]identity.CoreProfile
	status  map[string]accountv1.AccountStatus
}

func (b *fakeChatBackend) AccountFor(pid uint64) string { return b.byPID[pid] }

func (b *fakeChatBackend) AccountStatus(_ context.Context, accountID string) (accountv1.AccountStatus, error) {
	if st, ok := b.status[accountID]; ok {
		return st, nil
	}
	return accountv1.AccountStatus_ACCOUNT_STATUS_ACTIVE, nil
}

func (b *fakeChatBackend) LookupProjection(accountID string) (identity.Projection, bool) {
	pr, ok := b.proj[accountID]
	return pr, ok
}

func (b *fakeChatBackend) CoreProfile(accountID string) (identity.CoreProfile, error) {
	return b.profile[accountID], nil
}

var (
	testRSAOnce sync.Once
	testRSAKey  *rsa.PrivateKey
)

func getTestRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	testRSAOnce.Do(func() {
		var err error
		testRSAKey, err = rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
	})
	return testRSAKey
}

type chatTestEnv struct {
	svc  *Service
	chat *fakeChatClient
	acct *fakeChatBackend
}

func newChatTestEnv(t *testing.T) *chatTestEnv {
	t.Helper()
	key := getTestRSAKey(t)
	st := &store.Store{
		Devices: map[string]*store.DeviceAccount{},
		Users:   map[string]*store.User{},
		NaToPID: map[string]uint64{},
	}
	st.Users["0123456789abcdef"] = &store.User{ID: "0123456789abcdef", PID: 7, NaID: "na-me", Nickname: "Me"}
	st.Users["000000000000002a"] = &store.User{ID: "000000000000002a", PID: 42, NaID: "na-alice", Nickname: "Alice", Avatar: "aGVsbG8=", AvatarAt: 100}
	st.NaToPID["na-me"] = 7
	st.NaToPID["na-alice"] = 42

	backend := &fakeChatBackend{
		byPID: map[uint64]string{7: "acc-me", 42: "acc-alice"},
		proj: map[string]identity.Projection{
			"acc-alice": {AccountID: "acc-alice", PID: 42, BaasUserID: "000000000000002a", Nickname: "Alice"},
			"acc-bob":   {AccountID: "acc-bob", PID: 99, BaasUserID: "", Nickname: ""},
		},
		profile: map[string]identity.CoreProfile{
			"acc-bob": {DisplayName: "Bob"},
		},
		status: map[string]accountv1.AccountStatus{},
	}
	c := &core.Core{
		Store:  st,
		Acct:   backend,
		Key:    key,
		AccKid: "acc-kid",
		NAKid:  "na-kid",
	}
	fc := newFakeChatClient()
	svc := &Service{
		Core:  c,
		Locks: bans.New(c),
		Chat:  fc,
	}
	return &chatTestEnv{svc: svc, chat: fc, acct: backend}
}

func (e *chatTestEnv) naToken(naID string) string {
	now := time.Now().Unix()
	return token.SignJWT(
		map[string]any{"alg": "RS256", "typ": "JWT", "kid": e.svc.NAKid},
		map[string]any{"iss": core.NaIssuer, "sub": naID, "iat": now, "exp": now + 3600},
		e.svc.Key,
	)
}

func (e *chatTestEnv) req(method, target, bearer, body string, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://lp1.nso.nintendo.net"+target, strings.NewReader(body))
	r.Host = "lp1.nso.nintendo.net"
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.svc.NSO(w, r, []byte(body))
	return w
}

func TestNsoChatUnavailableWhenNil(t *testing.T) {
	e := newChatTestEnv(t)
	e.svc.Chat = nil
	tok := e.naToken("na-me")
	cases := [][2]string{
		{"GET", "/_openpak/chat/conversations"},
		{"GET", "/_openpak/chat/conversations/acc-alice/messages"},
		{"POST", "/_openpak/chat/conversations/acc-alice/messages"},
		{"GET", "/_openpak/chat/events?timeout=0"},
		{"POST", "/_openpak/chat/device-token"},
	}
	for _, tc := range cases {
		w := e.req(tc[0], tc[1], tok, `{"body":"hi"}`, nil, nil)
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s = %d, want 503", tc[0], tc[1], w.Code)
		}
		var out map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out["error"] != "chat unavailable" {
			t.Errorf("%s %s body = %s", tc[0], tc[1], w.Body.String())
		}
	}
}

func TestNsoChatAuthAndDeviceToken(t *testing.T) {
	e := newChatTestEnv(t)
	naTok := e.naToken("na-me")

	// Unauthenticated -> 401.
	for _, tc := range [][2]string{
		{"GET", "/_openpak/chat/conversations"},
		{"GET", "/_openpak/chat/conversations/acc-alice/messages"},
		{"POST", "/_openpak/chat/conversations/acc-alice/messages"},
		{"GET", "/_openpak/chat/events?timeout=0"},
		{"POST", "/_openpak/chat/device-token"},
	} {
		if w := e.req(tc[0], tc[1], "", `{"body":"hi"}`, nil, nil); w.Code != http.StatusUnauthorized {
			t.Errorf("unauth %s %s = %d, want 401", tc[0], tc[1], w.Code)
		}
	}

	// GET / with NA token mints the scoped HttpOnly lobby cookie.
	nav := e.req("GET", "/", naTok, "", nil, nil)
	if nav.Code != http.StatusOK {
		t.Fatalf("GET / = %d", nav.Code)
	}
	var ck *http.Cookie
	for _, c := range nav.Result().Cookies() {
		if c.Name == lobbyCookieName {
			ck = c
			break
		}
	}
	if ck == nil {
		t.Fatal("expected openpak_lobby cookie on GET / with NA token")
	}
	if !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/_openpak/" {
		t.Fatalf("unexpected cookie attrs: %+v", ck)
	}

	// Mint device token via cookie.
	mint := e.req("POST", "/_openpak/chat/device-token", "", "", ck, nil)
	if mint.Code != http.StatusOK {
		t.Fatalf("mint device-token = %d %s", mint.Code, mint.Body.String())
	}
	var dt chatDeviceTokenDTO
	if err := json.Unmarshal(mint.Body.Bytes(), &dt); err != nil {
		t.Fatalf("decode device-token: %v", err)
	}
	if dt.Token == "" || dt.TokenType != "Bearer" || dt.Scope != "chat:dm" || dt.ExpiresIn != 86400 {
		t.Fatalf("unexpected device-token response: %+v", dt)
	}

	// Device token works on chat endpoints.
	if w := e.req("GET", "/_openpak/chat/conversations", dt.Token, "", nil, nil); w.Code != http.StatusOK {
		t.Fatalf("conversations with device token = %d %s", w.Code, w.Body.String())
	}

	// Device token cannot mint another device token or pass as BAAS/lobby credentials.
	if w := e.req("POST", "/_openpak/chat/device-token", dt.Token, "", nil, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("device-token self-mint = %d, want 401", w.Code)
	}
	if _, ok := e.svc.PIDForIDToken(dt.Token); ok {
		t.Error("device token accepted as BAAS id_token")
	}
	baasReq := httptest.NewRequest("GET", "https://baas.example/1.0.0/users/me", nil)
	baasReq.Header.Set("Authorization", "Bearer "+dt.Token)
	if e.svc.ValidBearer(baasReq) != nil {
		t.Error("device token accepted as BAAS bearer token")
	}
	if acc := e.svc.lobbyAccount(baasReq); acc != "" {
		t.Errorf("device token accepted by lobbyAccount: %q", acc)
	}

	// Tampered token rejected.
	tampered := dt.Token[:len(dt.Token)-4] + "AAAA"
	if w := e.req("GET", "/_openpak/chat/conversations", tampered, "", nil, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("tampered token = %d, want 401", w.Code)
	}

	// Expired token rejected.
	past := time.Now().Add(-time.Hour).Unix()
	expired := token.SignJWT(
		map[string]any{"alg": "RS256", "typ": "JWT", "kid": e.svc.AccKid},
		map[string]any{"iss": chatTokenIssuer, "sub": "acc-me", "typ": chatTokenType, "scope": chatTokenScope, "iat": past - 10, "exp": past},
		e.svc.Key,
	)
	if w := e.req("GET", "/_openpak/chat/conversations", expired, "", nil, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("expired token = %d, want 401", w.Code)
	}

	// Wrong scope rejected.
	badScope := token.SignJWT(
		map[string]any{"alg": "RS256", "typ": "JWT", "kid": e.svc.AccKid},
		map[string]any{"iss": chatTokenIssuer, "sub": "acc-me", "typ": chatTokenType, "scope": "admin", "iat": time.Now().Unix(), "exp": time.Now().Unix() + 300},
		e.svc.Key,
	)
	if w := e.req("GET", "/_openpak/chat/conversations", badScope, "", nil, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("wrong scope token = %d, want 401", w.Code)
	}

	// Locked account -> 403 for both cookie and device token.
	e.acct.status["acc-me"] = accountv1.AccountStatus_ACCOUNT_STATUS_BANNED
	e.svc.Locks.Forget("acc-me")
	if w := e.req("GET", "/_openpak/chat/conversations", "", "", ck, nil); w.Code != http.StatusForbidden {
		t.Errorf("banned cookie = %d, want 403", w.Code)
	}
	if w := e.req("GET", "/_openpak/chat/conversations", dt.Token, "", nil, nil); w.Code != http.StatusForbidden {
		t.Errorf("banned device token = %d, want 403", w.Code)
	}
}

func TestNsoChatConversations(t *testing.T) {
	e := newChatTestEnv(t)
	tok := e.naToken("na-me")

	// Empty list returns [] rather than null.
	empty := e.req("GET", "/_openpak/chat/conversations", tok, "", nil, nil)
	if empty.Code != http.StatusOK || strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Fatalf("empty conversations = %d %s", empty.Code, empty.Body.String())
	}

	t1 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(5 * time.Minute)
	e.chat.add("acc-bob", "acc-me", "painting", "raw-bytes", t1)
	e.chat.add("acc-alice", "acc-me", "text", "Hey there!", t2)
	e.chat.unread["acc-alice"] = 2

	w := e.req("GET", "/_openpak/chat/conversations", tok, "", nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("conversations = %d %s", w.Code, w.Body.String())
	}
	var got []chatConversationDTO
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2: %+v", len(got), got)
	}
	// Alice is newer than Bob.
	if got[0].PeerID != "acc-alice" || got[0].Username != "Alice" || got[0].NSAID != 0x2a || !got[0].Unread ||
		got[0].LastMessage != "Hey there!" || got[0].LastMessageID != "2" || got[0].LastSentAt != "2026-12-18T10:05:00Z" ||
		!strings.Contains(got[0].AvatarURL, "/avatar/42.jpg?v=100") {
		t.Errorf("unexpected first conversation: %+v", got[0])
	}
	if got[1].PeerID != "acc-bob" || got[1].Username != "Bob" || got[1].NSAID != 0 || got[1].Unread ||
		got[1].LastMessage != "[painting]" || got[1].LastMessageID != "1" {
		t.Errorf("unexpected second conversation: %+v", got[1])
	}
}

func TestNsoChatMessagesHistory(t *testing.T) {
	e := newChatTestEnv(t)
	tok := e.naToken("na-me")
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	e.chat.add("acc-alice", "acc-me", "text", "one", base)
	e.chat.add("acc-me", "acc-alice", "painting", "ignored", base.Add(time.Minute))
	e.chat.add("acc-me", "acc-alice", "text", "two", base.Add(2*time.Minute))
	e.chat.add("acc-alice", "acc-me", "text", "three", base.Add(3*time.Minute))

	w := e.req("GET", "/_openpak/chat/conversations/acc-alice/messages?limit=2", tok, "", nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("messages = %d %s", w.Code, w.Body.String())
	}
	var got []chatMessageDTO
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got) != 2 || got[0].ID != "3" || got[0].Body != "two" || !got[0].Mine || got[1].ID != "4" || got[1].Body != "three" || got[1].Mine {
		t.Fatalf("unexpected limit=2 history: %+v", got)
	}

	// Paginate with before=3 -> returns only message 1 (text only, skipping painting 2).
	prev := e.req("GET", "/_openpak/chat/conversations/acc-alice/messages?before=3&limit=10", tok, "", nil, nil)
	if prev.Code != http.StatusOK {
		t.Fatalf("before=3 = %d %s", prev.Code, prev.Body.String())
	}
	got = nil
	if err := json.Unmarshal(prev.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode before: %v", err)
	}
	if len(got) != 1 || got[0].ID != "1" || got[0].Body != "one" {
		t.Fatalf("unexpected before=3 history: %+v", got)
	}

	// Invalid queries and self-peer -> 400.
	for _, target := range []string{
		"/_openpak/chat/conversations/acc-me/messages",
		"/_openpak/chat/conversations/acc-alice/messages?before=abc",
		"/_openpak/chat/conversations/acc-alice/messages?before=0",
		"/_openpak/chat/conversations/acc-alice/messages?limit=0",
	} {
		if bad := e.req("GET", target, tok, "", nil, nil); bad.Code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", target, bad.Code)
		}
	}
}

func TestNsoChatSendValidationAndIdempotency(t *testing.T) {
	e := newChatTestEnv(t)
	tok := e.naToken("na-me")

	badBodies := []string{
		`{not-json`,
		`{"body":""}`,
		`{"body":"   \n\t  "}`,
		`{"body":"` + strings.Repeat("a", 501) + `"}`,
		`{"body":"` + strings.Repeat("é", 251) + `"}`, // 502 UTF-8 bytes
	}
	for _, b := range badBodies {
		w := e.req("POST", "/_openpak/chat/conversations/acc-alice/messages", tok, b, nil, nil)
		if w.Code != http.StatusBadRequest {
			t.Errorf("POST invalid len=%d -> %d, want 400", len(b), w.Code)
		}
	}

	// Exactly 500 UTF-8 bytes succeeds.
	ok500 := e.req("POST", "/_openpak/chat/conversations/acc-alice/messages", tok, `{"body":"`+strings.Repeat("a", 500)+`"}`, nil, nil)
	if ok500.Code != http.StatusCreated {
		t.Fatalf("500-byte body = %d %s", ok500.Code, ok500.Body.String())
	}

	// Valid trimmed send with Idempotency-Key; retry returns 200 with same ID.
	hdr := map[string]string{"Idempotency-Key": "retry-1"}
	first := e.req("POST", "/_openpak/chat/conversations/acc-alice/messages", tok, `{"body":"  hello!  "}`, nil, hdr)
	if first.Code != http.StatusCreated {
		t.Fatalf("send first = %d %s", first.Code, first.Body.String())
	}
	var m1, m2 chatMessageDTO
	_ = json.Unmarshal(first.Body.Bytes(), &m1)
	if m1.Body != "hello!" || !m1.Mine || m1.FromAccount != "acc-me" || m1.ToAccount != "acc-alice" {
		t.Fatalf("unexpected sent dto: %+v", m1)
	}
	dup := e.req("POST", "/_openpak/chat/conversations/acc-alice/messages", tok, `{"body":"  hello!  "}`, nil, hdr)
	if dup.Code != http.StatusOK {
		t.Fatalf("send dup = %d %s", dup.Code, dup.Body.String())
	}
	_ = json.Unmarshal(dup.Body.Bytes(), &m2)
	if m2.ID != m1.ID {
		t.Errorf("dup ID = %s, want %s", m2.ID, m1.ID)
	}

	// Upstream error mapping.
	e.chat.sendErr = ErrChatNotAllowed
	if w := e.req("POST", "/_openpak/chat/conversations/acc-alice/messages", tok, `{"body":"hi"}`, nil, nil); w.Code != http.StatusForbidden {
		t.Errorf("ErrChatNotAllowed = %d, want 403", w.Code)
	}
	e.chat.sendErr = ErrChatUnavailable
	if w := e.req("POST", "/_openpak/chat/conversations/acc-alice/messages", tok, `{"body":"hi"}`, nil, nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("ErrChatUnavailable = %d, want 503", w.Code)
	}
}

func TestNsoChatEventsPreviewAndWakesLongPoll(t *testing.T) {
	e := newChatTestEnv(t)
	tok := e.naToken("na-me")
	base := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	const longBody = "hello from the community app this message is longer than forty-eight runes so it truncates"

	e.chat.add("acc-alice", "acc-me", "text", "old message", base)
	e.chat.add("acc-me", "acc-alice", "text", "my own reply", base.Add(time.Minute))
	e.chat.add("acc-alice", "acc-me", "text", longBody, base.Add(2*time.Minute))

	// Immediate poll after_id=1: skips own reply (2), returns incoming (3) with truncated preview.
	w := e.req("GET", "/_openpak/chat/events?after_id=1&timeout=0", tok, "", nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("events = %d %s", w.Code, w.Body.String())
	}
	raw := w.Body.String()
	if strings.Contains(raw, `"body"`) || strings.Contains(raw, "so it truncates") {
		t.Fatalf("events leaked untruncated body: %s", raw)
	}
	var got chatEventsResponseDTO
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode events: %v", err)
	}
	if got.LatestID != "3" || len(got.Events) != 1 {
		t.Fatalf("unexpected events response: %+v", got)
	}
	ev := got.Events[0]
	if ev.MessageID != "3" || ev.FromAccount != "acc-alice" || ev.FromUsername != "Alice" || ev.FromNSAID != 0x2a || ev.SentAt != "2026-12-18T15:02:00Z" {
		t.Errorf("unexpected event: %+v", ev)
	}
	if !strings.HasPrefix(ev.Preview, "hello from the community app") || !strings.HasSuffix(ev.Preview, "…") {
		t.Errorf("unexpected preview: %q", ev.Preview)
	}

	// Timeout clamping.
	if d, err := parseChatPollTimeout("999s"); err != nil || d != chatMaxPollTimeout {
		t.Errorf("clamp 999s = %v, %v", d, err)
	}
	if d, err := parseChatPollTimeout("0"); err != nil || d != 0 {
		t.Errorf("parse 0 = %v, %v", d, err)
	}
	if d, err := parseChatPollTimeout("-5s"); err != nil || d != 0 {
		t.Errorf("clamp -5s = %v, %v", d, err)
	}

	// Long-poll wakes up immediately on NotifyChatMessage.
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- e.req("GET", "/_openpak/chat/events?after_id=3&timeout=5s", tok, "", nil, nil)
	}()
	// Wait briefly for waiter registration, then send a message from Alice.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		e.svc.chatMu.Lock()
		n := len(e.svc.chatWaiters["acc-me"])
		e.svc.chatMu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.chat.add("acc-alice", "acc-me", "text", "wake up", base.Add(3*time.Minute))
	e.svc.NotifyChatMessage("acc-me")

	select {
	case lp := <-done:
		if lp.Code != http.StatusOK {
			t.Fatalf("long-poll = %d %s", lp.Code, lp.Body.String())
		}
		var lpGot chatEventsResponseDTO
		if err := json.Unmarshal(lp.Body.Bytes(), &lpGot); err != nil {
			t.Fatalf("decode long-poll: %v", err)
		}
		if lpGot.LatestID != "4" || len(lpGot.Events) != 1 || lpGot.Events[0].MessageID != "4" || lpGot.Events[0].Preview != "wake up" {
			t.Fatalf("unexpected long-poll response: %+v", lpGot)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("long-poll did not wake up after NotifyChatMessage")
	}
}

func TestNsoLhubPageIncludesMessagesUI(t *testing.T) {
	e := newChatTestEnv(t)
	w := e.req("GET", "/", "", "", nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET / = %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		"Everything is included",
		"Online Play",
		"Save Data Cloud",
		"Smartphone App",
		"Across Consoles",
		"Questions",
		"Help &amp; Guides",
		"id=\"messages\"",
		"/_openpak/chat/conversations",
		"Messages unavailable",
		"msg-input",
		"setNsaIdTokenAvailableCallback",
		"lhub.requestNaIdToken(600,15000)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("lhub page missing %q", want)
		}
	}
}

func TestMembershipCookieFollowsPlayer(t *testing.T) {
	e := newChatTestEnv(t)
	const path = "/_openpak/membership"
	first := e.req("GET", path, e.naToken("na-alice"), "", nil, nil)
	cookies := first.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != lobbyCookieName || cookies[0].Path != "/_openpak/" || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].MaxAge != 900 {
		t.Fatal("missing or incorrectly scoped membership cookie")
	}
	for _, tc := range []struct {
		name, bearer, header, nickname string
		renew                          bool
	}{
		{"cookie only", "", "", "Alice", false},
		{"different account header", "", "na-me", "", false},
		{"invalid token", "invalid", "", "", false},
		{"different signed player", e.naToken("na-me"), "na-me", "Me", true},
		{"mismatched token", e.naToken("na-me"), "na-alice", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := e.req("GET", path, tc.bearer, "", cookies[0], map[string]string{"Nintendo-Account-Id": tc.header})
			var got struct {
				SignedIn bool   `json:"signed_in"`
				Nickname string `json:"nickname"`
			}
			if w.Code != 200 || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
				t.Fatal("expected a non-cacheable membership response")
			}
			if json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Nickname != tc.nickname || got.SignedIn != (tc.nickname != "") {
				t.Fatal("unexpected membership identity")
			}
			updates := w.Result().Cookies()
			switch {
			case tc.nickname == "":
				if len(updates) != 1 || updates[0].Name != lobbyCookieName || updates[0].Path != cookies[0].Path || updates[0].MaxAge >= 0 || updates[0].Value != "" {
					t.Fatal("rejected identity must clear the previous player's cookie")
				}
			case tc.renew:
				if len(updates) != 1 || updates[0].MaxAge != 900 || updates[0].Value == cookies[0].Value {
					t.Fatal("expected a new cookie for the selected player")
				}
			case len(updates) != 0:
				t.Fatal("cookie-only lookup must not renew the session")
			}
		})
	}
}
