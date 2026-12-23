package friends

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"nx-baas/internal/httpx"
	"nx-baas/internal/penne"
	"nx-baas/internal/presence"
	"nx-baas/internal/store"
)

// Only the invited viewer's friend list sees the trial. A device presence
// would also publish the game to unrelated friends and the core registry.
type minecraftPair struct{ host, guest string }
type minecraftListings struct {
	mu    sync.Mutex
	rooms map[minecraftPair]*minecraftRoom
}
type minecraftRoom struct {
	gathering uint32
	until     int64
	p         store.Presence
	timer     *time.Timer
}

func (m *minecraftListings) get(host, guest string, now int64) (store.Presence, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rooms[minecraftPair{host, guest}]
	if !ok || now >= r.until {
		return store.Presence{}, false
	}
	return r.p, true
}

func (s *Service) MinecraftListing(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := httpx.RequireInternalKey(r); err != nil {
		httpx.WriteAdminErr(w, err)
		return
	}
	var q struct {
		Host      string `json:"host"`
		Guest     string `json:"guest"`
		Gathering uint32 `json:"gathering"`
		Field     string `json:"app_field"`
	}
	if r.Method != "PUT" && r.Method != "DELETE" {
		w.WriteHeader(405)
		return
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&q) != nil || q.Gathering == 0 || q.Host == q.Guest || len(q.Host) != 16 || len(q.Guest) != 16 {
		w.WriteHeader(400)
		return
	}
	k := minecraftPair{q.Host, q.Guest}
	m := &s.minecraft
	if r.Method == "DELETE" {
		s.removeMinecraftListing(k, q.Gathering, nil)
		w.WriteHeader(204)
		return
	}
	host, guest := s.Store.User(q.Host), s.Store.User(q.Guest)
	if host == nil || guest == nil || host.PID == 0 || guest.PID == 0 || !presence.Visible(guest, host, true) {
		w.WriteHeader(409)
		return
	}
	friends := func(a, b *store.User) bool {
		id, err := s.Acct.Identity(a.PID)
		if err != nil || id == nil || id.PID != a.PID {
			return false
		}
		for _, f := range id.Friends {
			if f.PID == b.PID && f.BaasUserID == b.ID {
				return true
			}
		}
		return false
	}
	if !friends(host, guest) || !friends(guest, host) {
		w.WriteHeader(409)
		return
	}
	var field map[string]string
	pid, err := strconv.ParseUint(q.Host, 16, 64)
	if err != nil || pid == 0 || json.Unmarshal([]byte(q.Field), &field) != nil {
		w.WriteHeader(400)
		return
	}
	b, err := hex.DecodeString(field["0"])
	if err != nil || len(b) != 32 || binary.LittleEndian.Uint32(b) != 1 || binary.LittleEndian.Uint32(b[4:]) != q.Gathering || binary.LittleEndian.Uint64(b[8:]) != pid || binary.LittleEndian.Uint64(b[16:]) != 1920<<32 || binary.LittleEndian.Uint64(b[24:]) != 15 {
		w.WriteHeader(400)
		return
	}
	now := time.Now().Unix()
	const app = "01006bd001e06000"
	p := store.Presence{State: "ONLINE", AppID: app, PresenceGroupID: app, UpdatedAt: now, AppField: fmt.Sprintf(`{"sys_description":"Playing Alone - Enjoying the view!","0":"%x"}`, b)}
	m.mu.Lock()
	if m.rooms == nil {
		m.rooms = make(map[minecraftPair]*minecraftRoom)
	}
	old, ok := m.rooms[k]
	if ok {
		old.timer.Stop()
	}
	changed := !ok || old.gathering != q.Gathering || old.until <= now
	if !changed {
		p.UpdatedAt = old.p.UpdatedAt
	}
	room := &minecraftRoom{gathering: q.Gathering, until: now + 45, p: p}
	room.timer = time.AfterFunc(45*time.Second, func() { s.removeMinecraftListing(k, q.Gathering, room) })
	m.rooms[k] = room
	m.mu.Unlock()
	if changed {
		s.refreshMinecraft(k)
	}
	w.WriteHeader(204)
}

func (s *Service) removeMinecraftListing(k minecraftPair, gid uint32, expected *minecraftRoom) {
	m := &s.minecraft
	m.mu.Lock()
	old, ok := m.rooms[k]
	if !ok || old.gathering != gid || (expected != nil && old != expected) {
		m.mu.Unlock()
		return
	}
	old.timer.Stop()
	delete(m.rooms, k)
	m.mu.Unlock()
	s.refreshMinecraft(k)
}

// The console caches appField. Refresh only its invited viewer, never the
// subject's other friends. Expiry must also clear the old gathering ID.
func (s *Service) refreshMinecraft(k minecraftPair) {
	now := time.Now().Unix()
	host, guest := s.Store.User(k.host), s.Store.User(k.guest)
	s.Store.Mu.Lock()
	visible := host != nil && guest != nil && presence.Visible(guest, host, true)
	native := host != nil && presence.Aggregate(host, now, presence.Lease()).State != "OFFLINE"
	s.Store.Mu.Unlock()
	if native {
		return
	}
	p, ok := s.minecraft.get(k.host, k.guest, now)
	if !visible || !ok {
		p = store.Presence{State: "OFFLINE", UpdatedAt: now, LogoutAt: now}
	}
	stamp := presence.NextStamp(k.host, k.guest, now)
	s.Presence.Notify(penne.Delivery{ID: fmt.Sprintf("presence:%s:%s:%d:minecraft", k.host, k.guest, stamp), UserID: k.guest, Kind: penne.EventPresenceUpdated, Payload: map[string]any{"friendId": k.host, "createdAt": stamp, "value": presence.EventValue(k.host, p)}})
}
