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
	"nx-baas/internal/presence"
	"nx-baas/internal/store"
)

// Only the invited viewer's friend list sees the trial. A device presence
// would also publish the game to unrelated friends and the core registry.
type minecraftPair struct{ host, guest string }
type minecraftListings struct {
	mu    sync.Mutex
	rooms map[minecraftPair]minecraftRoom
}
type minecraftRoom struct {
	gathering uint32
	until     int64
	p         store.Presence
}

func (m *minecraftListings) get(host, guest string, now int64) (store.Presence, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rooms[minecraftPair{host, guest}]
	return r.p, ok && now < r.until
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
		m.mu.Lock()
		if m.rooms[k].gathering == q.Gathering {
			delete(m.rooms, k)
		}
		m.mu.Unlock()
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
		m.rooms = make(map[minecraftPair]minecraftRoom)
	}
	for key, r := range m.rooms {
		if r.until <= now {
			delete(m.rooms, key)
		}
	}
	if old, ok := m.rooms[k]; ok && old.gathering == q.Gathering {
		p.UpdatedAt = old.p.UpdatedAt
	}
	m.rooms[k] = minecraftRoom{q.Gathering, now + 45, p}
	m.mu.Unlock()
	w.WriteHeader(204)
}
