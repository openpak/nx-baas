package main

import (
	"encoding/json"
	"net/http/httptest"
	"nx-baas/internal/friends"
	"nx-baas/internal/identity"
	"testing"
)

func TestOfficialFriendProtectionAndPinning(t *testing.T) {
	s, f, users := socialServer(t)
	me, official := users[0], users[1]

	// Mark users[1] as official in fake core.
	f.accounts["acc-b@example.com"].IsOfficial = true

	// 1. DELETE /2.0.0/users/<me>/friends/<official> returns 403 and keeps friendship.
	w := httptest.NewRecorder()
	s.ServeHTTP(w, authed("DELETE", "/2.0.0/users/"+me.ID+"/friends/"+official.ID, "", me, s))
	if w.Code != 403 {
		t.Fatalf("DELETE official friend status = %d, want 403; body=%s", w.Code, w.Body.String())
	}
	if !f.isFriend("acc-a@example.com", "acc-b@example.com") {
		t.Fatal("official friendship was removed despite PermissionDenied")
	}

	// 2. POST /1.0.0/users/<me>/blocks returns 403 and does not mutate local User.Blocks.
	w = httptest.NewRecorder()
	s.ServeHTTP(w, authed("POST", "/1.0.0/users/"+me.ID+"/blocks", `{"targetUserId":"`+official.ID+`"}`, me, s))
	if w.Code != 403 {
		t.Fatalf("POST block official friend status = %d, want 403; body=%s", w.Code, w.Body.String())
	}
	if len(s.Store.User(me.ID).Blocks) != 0 {
		t.Fatalf("local User.Blocks mutated on rejected official block: %v", s.Store.User(me.ID).Blocks)
	}

	// 3. Official friend is pinned first in GET /2.0.0/users/<me>/friends even when
	// listed after a regular friend in core.
	f.addAccount("acc-c@example.com", "AAAFirstAlpha", "pw-c-ccccccccccc")
	f.friends["acc-a@example.com"] = []string{"acc-c@example.com", "acc-b@example.com"}

	w = httptest.NewRecorder()
	s.ServeHTTP(w, authed("GET", "/2.0.0/users/"+me.ID+"/friends", "", me, s))
	if w.Code != 200 {
		t.Fatalf("GET friends status = %d, body=%s", w.Code, w.Body.String())
	}
	var env struct {
		Items []struct {
			FriendID string `json:"friendId"`
		} `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode friends: %v", err)
	}
	if len(env.Items) != 2 || env.Items[0].FriendID != official.ID {
		t.Fatalf("official friend not pinned first: got %+v, want first=%s", env.Items, official.ID)
	}

	// 4. BaasFailure maps ErrCoreForbidden to 403.
	if status, _, _, _ := friends.BaasFailure(identity.ErrCoreForbidden); status != 403 {
		t.Fatalf("BaasFailure(ErrCoreForbidden) status = %d, want 403", status)
	}
}
