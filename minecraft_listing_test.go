package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"

	"nx-baas/internal/identity"
	"nx-baas/internal/store"
)

func TestMinecraftListingPrivate(t *testing.T) {
	s, _, users := socialServer(t)
	t.Setenv("NX_INTERNAL_KEY", "test-internal-key")
	host, guest := users[0], users[1]
	pid, err := strconv.ParseUint(host.ID, 16, 64)
	if err != nil {
		t.Fatal("host id")
	}
	var data [32]byte
	binary.LittleEndian.PutUint32(data[:], 1)
	binary.LittleEndian.PutUint32(data[4:], 42)
	binary.LittleEndian.PutUint64(data[8:], pid)
	binary.LittleEndian.PutUint32(data[20:], 1920)
	binary.LittleEndian.PutUint32(data[24:], 15)
	write := func(method string, gid int, want int) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"host": host.ID, "guest": guest.ID, "gathering": gid, "app_field": fmt.Sprintf(`{"0":"%x"}`, data)})
		if rec := identityDo(t, s, method, "/internal/minecraft/listing", string(body)); rec.Code != want {
			t.Fatalf("status %d want %d", rec.Code, want)
		}
	}
	now := time.Now().Unix()
	lookup := func(viewer *store.User, at int64) bool {
		v := s.friendsSvc().VisiblePresence(viewer, identity.Friend{PID: host.PID, BaasUserID: host.ID}, at)
		return v["extras"].(map[string]any)["friends"].(map[string]any)["appInfo:appId"] == "01006bd001e06000"
	}
	write("PUT", 41, 400)
	write("PUT", 42, 204)
	write("PUT", 42, 204)
	write("DELETE", 41, 204)
	if len(outboxOf(s, guest.ID)) != 1 || len(outboxOf(s, host.ID)) != 0 {
		t.Fatal("wrong refresh recipients or duplicates")
	}
	if !lookup(guest, now) || lookup(&store.User{ID: "other"}, now) || lookup(guest, now+50) {
		t.Fatal("visibility or expiry")
	}
	host.Blocks = []string{guest.ID}
	if lookup(guest, now) {
		t.Fatal("blocked")
	}
	write("PUT", 42, 409)
	host.Blocks = nil
	host.Presence = store.Presence{State: "PLAYING", UpdatedAt: now, AppID: "native"}
	if lookup(guest, now) {
		t.Fatal("overrode native session")
	}
	host.Presence = store.Presence{}
	write("DELETE", 42, 204)
	if len(outboxOf(s, guest.ID)) != 2 {
		t.Fatal("withdrawal refresh")
	}
	if lookup(guest, now) {
		t.Fatal("still visible")
	}
}
