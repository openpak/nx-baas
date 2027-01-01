package events

import (
	"context"
	"testing"

	accountv1 "github.com/openpak/account-api/openpak/account/v1"
	"nx-baas/internal/bans"
	"nx-baas/internal/core"
	"nx-baas/internal/friends"
	"nx-baas/internal/identity"
	"nx-baas/internal/store"
	"path/filepath"
)

type statusSource struct{ st accountv1.AccountStatus }

func (s *statusSource) AccountFor(uint64) string { return "" }
func (s *statusSource) AccountStatus(context.Context, string) (accountv1.AccountStatus, error) {
	return s.st, nil
}

// TestRestoredAccountIsAllowedBackAtOnce: a closed account's lock is cached as
// deleted; account_restored drops it, so the next check re-reads the core
// instead of refusing until the cache entry ages out.
func TestRestoredAccountIsAllowedBackAtOnce(t *testing.T) {
	src := &statusSource{st: accountv1.AccountStatus_ACCOUNT_STATUS_DELETION_PENDING}
	f := &Follower{Locks: &bans.Checker{Source: src}}
	b := &identity.OpenpakBackend{Proj: &identity.ProjectionStore{}}
	if got := f.Locks.AccountLock("acct1"); got != bans.Deleted {
		t.Fatalf("pending deletion lock = %q", got)
	}
	src.st = accountv1.AccountStatus_ACCOUNT_STATUS_ACTIVE
	if got := f.Locks.AccountLock("acct1"); got != bans.Deleted {
		t.Fatalf("cache not in effect: %q", got)
	}
	f.apply(b, &accountv1.InvalidationEvent{Type: "account_restored", AccountId: "acct1"})
	if got := f.Locks.AccountLock("acct1"); got != "" {
		t.Fatalf("restored account still locked: %q", got)
	}
}

func TestOnlySenderHasSwitch(t *testing.T) {
	sender := &store.User{ID: "switch"}
	shared := &core.Core{Store: &store.Store{FilePath: filepath.Join(t.TempDir(), "test.json"), Users: map[string]*store.User{"switch": sender}}}
	f := &Follower{Core: shared, Friends: &friends.Service{Core: shared}}
	b := &identity.OpenpakBackend{Proj: &identity.ProjectionStore{ByAccount: map[string]*identity.Projection{"sender": {BaasUserID: "switch"}}}}
	for _, kind := range []string{"friend_requested", "friend_changed"} {
		before := sender.FriendsUpdatedAt
		f.apply(b, &accountv1.InvalidationEvent{Type: kind, AccountId: "recipient", SubjectId: "sender"})
		if sender.FriendsUpdatedAt <= before {
			t.Fatalf("missed %s for sender", kind)
		}
	}
}
