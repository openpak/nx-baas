package acbaa

import (
	"crypto/sha1"
	"hash"
	"log"
	"net/http"
	"nx-baas/internal/msgpack"
	"nx-baas/redact"
	"sort"
	"strconv"
	"strings"
	"time"
)

func newSHA1() hash.Hash { return sha1.New() }

// acbaaMessageCard is a postcard/letter delivered via /api/v1/message_cards.
// The opaque body binary is stored in the blob store (msg/<id>) so acbaa.json
// stays compact.
type acbaaMessageCard struct {
	ID     uint64 `json:"id"`
	From   uint64 `json:"from"`
	To     uint64 `json:"to"`
	SentAt int64  `json:"sent_at"`
	Digest string `json:"digest"` // 40-char lowercase SHA-1 hex of body
	Meta   []byte `json:"meta,omitempty"`
}

func (s *Service) acbaaSendMessageCard(w http.ResponseWriter, r *http.Request, body []byte) {
	from := s.acbaaCallerUID(r)
	if from == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	v, err := msgpack.Decode(body)
	doc, ok := v.(map[string]any)
	if err != nil || !ok {
		acbaaError(w, 400, "3000")
		return
	}
	targetID := msgpack.UintOf(doc["target_id"])
	payload, bodyOK := doc["body"].([]byte)
	if targetID == 0 || !bodyOK || len(payload) == 0 {
		acbaaError(w, 400, "3000")
		return
	}
	to := s.acbaaResolveUID(targetID)
	meta, _ := doc["meta"].([]byte)

	s.mu.Lock()
	if s.acbaaMessageCards == nil {
		s.acbaaMessageCards = map[uint64]acbaaMessageCard{}
	}
	id := acbaaRandomIDLocked(func(cand uint64) bool {
		_, exists := s.acbaaMessageCards[cand]
		return exists
	})
	s.mu.Unlock()

	if err := s.putBlob("msg/"+strconv.FormatUint(id, 10), to, payload); err != nil {
		log.Printf("[acbaa] message card blob write failed: %v", redact.Err(err))
		http.Error(w, "storage error", http.StatusInternalServerError)
		return
	}
	card := acbaaMessageCard{
		ID:     id,
		From:   from,
		To:     to,
		SentAt: time.Now().Unix(),
		Digest: sha1Hex(payload),
		Meta:   meta,
	}
	s.mu.Lock()
	s.acbaaMessageCards[id] = card
	s.acbaaSaveLocked()
	s.mu.Unlock()

	log.Printf("[acbaa] message card sent id=%s from=%s to=%s %dB", redact.Tag(id), redact.Tag(from), redact.Tag(to), len(payload))
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("id", id))
}

// acbaaListMessageCards handles GET /api/v1/message_cards?offset=&limit=.
// ACNH 3.0.3 (0x6a8c48) requires exactly 5 fields per header (id, user_id,
// sent_at, digest [40 hex chars], meta [bin]) with id, user_id and sent_at
// all non-zero.
func (s *Service) acbaaListMessageCards(w http.ResponseWriter, r *http.Request) {
	me := s.acbaaCallerUID(r)
	offset, limit := parsePage(r, 50, 100)

	s.mu.Lock()
	var mine []acbaaMessageCard
	if me != 0 {
		for _, c := range s.acbaaMessageCards {
			if c.To == me {
				mine = append(mine, c)
			}
		}
	}
	s.mu.Unlock()

	sort.Slice(mine, func(i, j int) bool {
		if mine[i].SentAt != mine[j].SentAt {
			return mine[i].SentAt < mine[j].SentAt
		}
		return mine[i].ID < mine[j].ID
	})
	total := len(mine)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	slice := mine[offset:end]
	headers := make([]any, 0, len(slice))
	for _, c := range slice {
		meta := c.Meta
		if meta == nil {
			meta = []byte{}
		}
		headers = append(headers, msgpack.Raw(msgpack.Ordered(
			"id", c.ID,
			"user_id", c.From,
			"sent_at", c.SentAt,
			"digest", c.Digest,
			"meta", meta,
		)))
	}
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("total", total, "count", len(headers), "headers", headers))
}

func (s *Service) acbaaGetMessageCard(w http.ResponseWriter, r *http.Request) {
	me := s.acbaaCallerUID(r)
	if me == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	rawID := strings.TrimPrefix(r.URL.Path, "/api/v1/message_cards/")
	id, err := strconv.ParseUint(rawID, 10, 64)
	if err != nil || id == 0 {
		acbaaError(w, 404, "3004")
		return
	}
	s.mu.Lock()
	card, ok := s.acbaaMessageCards[id]
	s.mu.Unlock()
	if !ok || (card.To != me && card.From != me) {
		acbaaError(w, 404, "3004")
		return
	}
	payload, found, err := s.getBlob("msg/" + strconv.FormatUint(id, 10))
	if err != nil {
		http.Error(w, "storage error", http.StatusInternalServerError)
		return
	}
	if !found {
		acbaaError(w, 404, "3004")
		return
	}
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("id", id, "body", payload))
}

func (s *Service) acbaaDeleteMessageCards(w http.ResponseWriter, r *http.Request, body []byte) {
	me := s.acbaaCallerUID(r)
	if me == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	v, err := msgpack.Decode(body)
	doc, ok := v.(map[string]any)
	if err != nil || !ok {
		acbaaError(w, 400, "3000")
		return
	}
	ids, _ := doc["id_list"].([]any)
	var removed []uint64
	s.mu.Lock()
	for _, raw := range ids {
		id := msgpack.UintOf(raw)
		if c, exists := s.acbaaMessageCards[id]; exists && (c.To == me || c.From == me) {
			delete(s.acbaaMessageCards, id)
			removed = append(removed, id)
		}
	}
	if len(removed) > 0 {
		s.acbaaSaveLocked()
	}
	s.mu.Unlock()
	for _, id := range removed {
		s.deleteBlob("msg/" + strconv.FormatUint(id, 10))
	}
	w.WriteHeader(200)
}

func (s *Service) acbaaUpdateUserIcon(w http.ResponseWriter, r *http.Request, body []byte) {
	me := s.acbaaCallerUID(r)
	if me == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	pathUID, ok := acbaaUserOf(r.URL.Path)
	if !ok {
		acbaaError(w, 404, "3004")
		return
	}
	if !s.acbaaPathOwnedByCaller(r, pathUID) {
		acbaaError(w, 401, "4001")
		return
	}
	v, err := msgpack.Decode(body)
	doc, ok := v.(map[string]any)
	if err != nil || !ok {
		acbaaError(w, 400, "3000")
		return
	}
	icon, ok := doc["body"].([]byte)
	if !ok {
		acbaaError(w, 400, "3000")
		return
	}
	s.mu.Lock()
	if s.acbaaUserIcons == nil {
		s.acbaaUserIcons = map[uint64][]byte{}
	}
	s.acbaaUserIcons[me] = icon
	s.acbaaSaveLocked()
	s.mu.Unlock()
	w.WriteHeader(200)
}

func (s *Service) acbaaDeleteFriend(w http.ResponseWriter, r *http.Request) {
	me := s.acbaaCallerUID(r)
	if me == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	target, err := strconv.ParseUint(strings.TrimPrefix(r.URL.Path, "/api/v1/friends/"), 10, 64)
	if err != nil || target == 0 {
		acbaaError(w, 404, "3004")
		return
	}
	target = s.acbaaResolveUID(target)
	s.mu.Lock()
	if s.acbaaFriendList != nil {
		s.acbaaFriendList[me] = removeUint64(s.acbaaFriendList[me], target)
		s.acbaaFriendList[target] = removeUint64(s.acbaaFriendList[target], me)
		s.acbaaSaveLocked()
	}
	s.mu.Unlock()
	w.WriteHeader(200)
}

func (s *Service) acbaaReport(w http.ResponseWriter, r *http.Request, body []byte) {
	me := s.acbaaCallerUID(r)
	if me == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	if _, err := msgpack.Decode(body); err != nil {
		acbaaError(w, 400, "3000")
		return
	}
	reportID := acbaaRandomToken(16) // 32 hex chars, fits within 0x28 buffer (0x6aa8c4)
	log.Printf("[acbaa] report accepted from=%s report_id=%s", redact.Tag(me), reportID)
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("report_id", reportID))
}

func (s *Service) acbaaWebServiceStatus(w http.ResponseWriter, r *http.Request, body []byte) {
	me := s.acbaaCallerUID(r)
	if me == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	if _, err := msgpack.Decode(body); err != nil {
		acbaaError(w, 400, "3000")
		return
	}
	w.WriteHeader(200)
}

func (s *Service) acbaaDeleteRewards(w http.ResponseWriter, r *http.Request, body []byte) {
	me := s.acbaaCallerUID(r)
	if me == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	v, err := msgpack.Decode(body)
	doc, ok := v.(map[string]any)
	if err != nil || !ok {
		acbaaError(w, 400, "3000")
		return
	}
	ids, _ := doc["id_list"].([]any)
	removed := 0
	s.mu.Lock()
	for _, raw := range ids {
		id := msgpack.UintOf(raw)
		if rw, exists := s.acbaaRewardItems[id]; exists && rw.To == me {
			delete(s.acbaaRewardItems, id)
			removed++
		}
	}
	if removed > 0 {
		s.acbaaSaveLocked()
	}
	s.mu.Unlock()
	w.WriteHeader(200)
}

func (s *Service) acbaaPathOwnedByCaller(r *http.Request, pathUID uint64) bool {
	auth := r.Header.Get("Authorization")
	tok := strings.TrimPrefix(auth, "Bearer ")
	uid := s.acbaaResolveUID(pathUID)
	if tokUID, tokAlias, saveTok, ok := acbaaVerifyAnyToken(tok); ok && saveTok {
		return pathUID == tokAlias || uid == s.acbaaResolveUID(tokUID)
	}
	return s.acbaaCallerOwns(auth, uid)
}

func removeUint64(list []uint64, target uint64) []uint64 {
	if len(list) == 0 {
		return list
	}
	out := list[:0]
	for _, v := range list {
		if v != target {
			out = append(out, v)
		}
	}
	return out
}
