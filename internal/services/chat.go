package services

import (
	"context"
	"errors"
	"nx-baas/internal/chatpb"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const chatCallTimeout = 10 * time.Second

// Errors returned by ChatClient so the HTTP layer maps failures without
// coupling to gRPC status codes.
var (
	ErrChatNotAllowed  = errors.New("chat: not allowed")
	ErrChatInvalid     = errors.New("chat: invalid request")
	ErrChatNotFound    = errors.New("chat: not found")
	ErrChatUnavailable = errors.New("chat: unavailable")
)

// ChatMessage is one direct message row from openpak/chat.
type ChatMessage struct {
	ID          int64
	FromAccount string
	ToAccount   string
	Kind        string
	Body        string
	SentAt      time.Time
}

// ChatConversation is one peer thread summary from openpak/chat.
type ChatConversation struct {
	Peer        string
	Newest      ChatMessage
	UnreadCount int64
}

// ChatClient is the minimal subset of openpak.chat.v1.Chat used by the Lhub DM
// endpoints. Tests inject a fake implementation without dialing gRPC or Postgres.
type ChatClient interface {
	ListConversations(ctx context.Context, account string) ([]ChatConversation, error)
	ListMessages(ctx context.Context, account, peer string, afterID int64, limit int32) ([]ChatMessage, error)
	SendMessage(ctx context.Context, from, to, body, dedupKey string) (ChatMessage, bool, error)
}

// GRPCChatClient speaks openpak.chat.v1.Chat over plaintext internal gRPC.
type GRPCChatClient struct {
	client chatpb.ChatClient
	key    string
	conn   *grpc.ClientConn
}

var _ ChatClient = (*GRPCChatClient)(nil)

// DialChat connects to the openpak/chat gRPC listener at addr (cleartext on the
// internal network) and attaches x-internal-key when key is non-empty. Extra
// dial options allow tests to plug in a bufconn dialer.
func DialChat(addr, key string, extra ...grpc.DialOption) (*GRPCChatClient, error) {
	opts := append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                30 * time.Second,
			Timeout:             10 * time.Second,
			PermitWithoutStream: true,
		}),
	}, extra...)
	conn, err := grpc.NewClient(addr, opts...)
	if err != nil {
		return nil, err
	}
	return &GRPCChatClient{
		client: chatpb.NewChatClient(conn),
		key:    key,
		conn:   conn,
	}, nil
}

// Close closes the underlying gRPC client connection.
func (c *GRPCChatClient) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func (c *GRPCChatClient) callCtx(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, chatCallTimeout)
	if c.key != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "x-internal-key", c.key)
	}
	return ctx, cancel
}

func mapChatErr(err error) error {
	switch status.Code(err) {
	case codes.PermissionDenied:
		return ErrChatNotAllowed
	case codes.InvalidArgument:
		return ErrChatInvalid
	case codes.NotFound:
		return ErrChatNotFound
	default:
		// Internal auth failures (Unauthenticated) and transport errors both
		// surface as 503 so console clients never treat misconfiguration as a
		// signed-out user.
		return ErrChatUnavailable
	}
}

func chatMessageFromPB(m *chatpb.Message) ChatMessage {
	if m == nil {
		return ChatMessage{}
	}
	var sentAt time.Time
	if ts := m.GetSentAtUnix(); ts != 0 {
		sentAt = time.Unix(ts, 0).UTC()
	}
	return ChatMessage{
		ID:          m.GetId(),
		FromAccount: m.GetFromAccount(),
		ToAccount:   m.GetToAccount(),
		Kind:        m.GetKind(),
		Body:        m.GetBody(),
		SentAt:      sentAt,
	}
}

func (c *GRPCChatClient) ListConversations(ctx context.Context, account string) ([]ChatConversation, error) {
	cctx, cancel := c.callCtx(ctx)
	defer cancel()
	resp, err := c.client.ListConversations(cctx, &chatpb.ListConversationsRequest{Account: account})
	if err != nil {
		return nil, mapChatErr(err)
	}
	out := make([]ChatConversation, 0, len(resp.GetConversations()))
	for _, cv := range resp.GetConversations() {
		out = append(out, ChatConversation{
			Peer:        cv.GetPeer(),
			Newest:      chatMessageFromPB(cv.GetNewest()),
			UnreadCount: cv.GetUnreadCount(),
		})
	}
	return out, nil
}

func (c *GRPCChatClient) ListMessages(ctx context.Context, account, peer string, afterID int64, limit int32) ([]ChatMessage, error) {
	cctx, cancel := c.callCtx(ctx)
	defer cancel()
	resp, err := c.client.ListMessages(cctx, &chatpb.ListMessagesRequest{
		Account: account,
		Peer:    peer,
		AfterId: afterID,
		Limit:   limit,
	})
	if err != nil {
		return nil, mapChatErr(err)
	}
	out := make([]ChatMessage, 0, len(resp.GetMessages()))
	for _, m := range resp.GetMessages() {
		out = append(out, chatMessageFromPB(m))
	}
	return out, nil
}

func (c *GRPCChatClient) SendMessage(ctx context.Context, from, to, body, dedupKey string) (ChatMessage, bool, error) {
	cctx, cancel := c.callCtx(ctx)
	defer cancel()
	resp, err := c.client.SendMessage(cctx, &chatpb.SendMessageRequest{
		FromAccount: from,
		ToAccount:   to,
		Kind:        "text",
		Body:        body,
		DedupKey:    dedupKey,
	})
	if err != nil {
		return ChatMessage{}, false, mapChatErr(err)
	}
	return chatMessageFromPB(resp.GetMessage()), resp.GetDuplicate(), nil
}
