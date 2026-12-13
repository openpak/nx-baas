package identity

import (
	"context"
	"testing"

	accountv1 "github.com/openpak/account-api/openpak/account/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fakeLinksClient struct {
	accountv1.LinksClient
	active        map[string]string // accountID -> subjectID
	reserveCalls  int
	activateCalls int
	lastSubject   string
}

func (f *fakeLinksClient) GetActiveLinkByAccount(_ context.Context, req *accountv1.GetActiveLinkByAccountRequest, _ ...grpc.CallOption) (*accountv1.GetLinkBySubjectResponse, error) {
	if sub, ok := f.active[req.GetAccountId()]; ok {
		return &accountv1.GetLinkBySubjectResponse{
			LinkId:    "link-" + sub,
			SubjectId: sub,
		}, nil
	}
	return nil, status.Error(codes.NotFound, "no active link")
}

func (f *fakeLinksClient) ReserveLink(_ context.Context, req *accountv1.ReserveLinkRequest, _ ...grpc.CallOption) (*accountv1.ReserveLinkResponse, error) {
	f.reserveCalls++
	f.lastSubject = req.GetSubjectId()
	return &accountv1.ReserveLinkResponse{LinkId: "link-" + req.GetSubjectId()}, nil
}

func (f *fakeLinksClient) ActivateLink(_ context.Context, req *accountv1.ActivateLinkRequest, _ ...grpc.CallOption) (*accountv1.ActivateLinkResponse, error) {
	f.activateCalls++
	for acct, sub := range f.active {
		if "link-"+sub == req.GetLinkId() {
			_ = acct
		}
	}
	return &accountv1.ActivateLinkResponse{}, nil
}

func TestEnsureActiveLinkReactivatesRevokedSwitchProjection(t *testing.T) {
	links := &fakeLinksClient{active: map[string]string{}}
	const acct = "eebead0b-4387-42e4-83f4-fe2110de7b0f"
	const subject = "d62988303e94e15a"
	const pid uint64 = 1896219259

	proj := &ProjectionStore{
		ByAccount: map[string]*Projection{
			acct: {AccountID: acct, PID: pid, BaasUserID: subject, NaID: "na1", BsDid: "bs1", FriendCode: "SW-1111-2222-3333"},
		},
		ByPID:  map[uint64]string{pid: acct},
		ByBaas: map[string]string{subject: acct},
		ByCode: map[string]string{"SW-1111-2222-3333": acct},
	}
	b := &OpenpakBackend{
		Namespace: "switch",
		Links:     links,
		Proj:      proj,
	}

	// Passive Ensure keeps returning the cached projection without undoing an unlink.
	if pr, err := b.Ensure(context.Background(), acct); err != nil || pr.BaasUserID != subject {
		t.Fatalf("Ensure = %v, %v", pr, err)
	}
	if links.reserveCalls != 0 || links.activateCalls != 0 {
		t.Fatalf("passive Ensure mutated core link: reserve=%d activate=%d", links.reserveCalls, links.activateCalls)
	}

	// Explicit console re-link re-reserves and re-activates the revoked link with the same subject_id.
	if err := b.EnsureActiveLinkByPID(context.Background(), pid); err != nil {
		t.Fatalf("EnsureActiveLinkByPID: %v", err)
	}
	if links.reserveCalls != 1 || links.activateCalls != 1 || links.lastSubject != subject {
		t.Fatalf("got reserve=%d activate=%d subject=%q, want 1/1/%q", links.reserveCalls, links.activateCalls, links.lastSubject, subject)
	}

	// Once active in core, EnsureActiveLink is a no-op.
	links.active[acct] = subject
	if err := b.EnsureActiveLink(context.Background(), acct); err != nil {
		t.Fatalf("EnsureActiveLink (already active): %v", err)
	}
	if links.reserveCalls != 1 || links.activateCalls != 1 {
		t.Fatalf("expected no-op when already active: reserve=%d activate=%d", links.reserveCalls, links.activateCalls)
	}
}
