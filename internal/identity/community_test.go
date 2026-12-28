package identity

import (
	"context"
	accountv1 "github.com/openpak/account-api/openpak/account/v1"
	"google.golang.org/grpc"
	"testing"
)

type communityAccounts struct {
	accountv1.IdentityClient
	accountv1.LinksClient
	link *accountv1.GetLinkBySubjectResponse
	user *accountv1.GetAccountResponse
	err  error
}

func (a *communityAccounts) GetActiveLinkByAccount(_ context.Context, r *accountv1.GetActiveLinkByAccountRequest, _ ...grpc.CallOption) (*accountv1.GetLinkBySubjectResponse, error) {
	if r.GetAccountId() != "player" || r.GetNamespace() != "switch" {
		return nil, context.Canceled
	}
	return a.link, nil
}
func (a *communityAccounts) GetAccount(_ context.Context, r *accountv1.GetAccountRequest, _ ...grpc.CallOption) (*accountv1.GetAccountResponse, error) {
	if r.GetAccountId() != "player" {
		return nil, context.Canceled
	}
	return a.user, a.err
}
func TestLiveCommunityLink(t *testing.T) {
	a := &communityAccounts{link: &accountv1.GetLinkBySubjectResponse{AccountId: "player", SubjectId: "profile", LinkId: "current", State: accountv1.LinkState_LINK_STATE_ACTIVE}, user: &accountv1.GetAccountResponse{AccountId: "player", Status: accountv1.AccountStatus_ACCOUNT_STATUS_ACTIVE}}
	b := &OpenpakBackend{Links: a, IdentityClient: a, Namespace: "switch"}
	check := func(expected string) {
		t.Helper()
		if got := b.CommunityLink(context.Background(), "player", "profile"); got != expected {
			t.Fatal("unexpected active link")
		}
	}
	check("current")
	a.err = context.DeadlineExceeded
	check("")
	a.err = nil
	a.user.AccountId = "other"
	check("")
	a.user.AccountId = "player"
	a.user.Status = 0
	check("")
	a.user.Status = accountv1.AccountStatus_ACCOUNT_STATUS_ACTIVE
	a.link.SubjectId = "replacement"
	check("")
	a.link.SubjectId = "profile"
	a.link.AccountId = "other"
	check("")
	a.link.AccountId = "player"
	a.link.State = 0
	check("")
	a.link = nil
	check("")
}
