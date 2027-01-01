package nxaccount

import (
	"net/url"
	"nx-baas/internal/core"
	"testing"
	"time"
)

func TestHomeStaticCheckWindow(t *testing.T) {
	resetHomeStaticCheck()
	t.Cleanup(resetHomeStaticCheck)

	alicePrefix := homeStaticDigest("na-alice")[:16]
	NoteHomeStaticCheck("na-alice")
	if HomeStaticCheckActive(time.Now()) {
		t.Fatal("static check armed when env unset")
	}

	t.Setenv("NX_HOME_CHAT_STATIC_SHA256", alicePrefix)
	NoteHomeStaticCheck("na-bob")
	if HomeStaticCheckActive(time.Now()) {
		t.Fatal("static check armed for non-matching digest")
	}

	NoteHomeStaticCheck("NA-ALICE")
	now := time.Now()
	if !HomeStaticCheckActive(now) {
		t.Fatal("static check not armed for matching digest")
	}
	if HomeStaticCheckActive(now.Add(homeStaticCheckTTL + time.Second)) {
		t.Fatal("static check did not expire")
	}
}

func TestHomeGrant(t *testing.T) {
	f := url.Values{"client_id": {LhubClient}, "redirect_uri": {"nintendo://lhub.nx.sys"}, "response_type": {"code id_token"}}
	n := float64(time.Now().Unix())
	c := map[string]any{"iss": core.NaIssuer, "typ": "token", "sub": "alice", "iat": n - 10, "exp": n + 890}
	if !homeGrant(f, c, "alice") || homeGrant(f, c, "bob") {
		t.Fatal("wrong grant")
	}
	for k, v := range map[string]any{"iss": core.BaasIssuer, "typ": "refresh", "iat": n + 5, "exp": n - 1} {
		old := c[k]
		c[k] = v
		if homeGrant(f, c, "alice") {
			t.Error(k)
		}
		c[k] = old
	}
	for k := range f {
		old := f.Get(k)
		f.Set(k, "other")
		if homeGrant(f, c, "alice") {
			t.Error(k)
		}
		f.Set(k, old)
	}
}
