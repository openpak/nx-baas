package acbaa

import (
	"fmt"
	"log"
	"net/http"
	"nx-baas/internal/msgpack"
	"nx-baas/redact"
	"sort"
	"strconv"
	"strings"
	"time"
)

// acbaaDreamContent is one uploaded chunk of a Dream Island.
type acbaaDreamContent struct {
	Purpose string `json:"purpose"`
	Number  int    `json:"number"`
	Size    uint64 `json:"size"`
	BlobRel string `json:"blob_rel"` // relative to "dream/", e.g. "<id>/<contentID>/0_main_0"
}

// acbaaDreamLand is a player's published Dream Island (DA-XXXX-XXXX-XXXX).
// Meta and chunk binaries live in the blob store so acbaa.json stays small.
type acbaaDreamLand struct {
	ID                uint64              `json:"id"`
	Owner             uint64              `json:"owner"`
	LandID            uint64              `json:"land_id"`
	ContentID         uint64              `json:"content_id"`
	Digest            string              `json:"digest"` // 40-char lowercase SHA-1 hex
	CreatedAt         int64               `json:"created_at"`
	OfficialFlag      bool                `json:"official_flag,omitempty"`
	Contents          []acbaaDreamContent `json:"contents,omitempty"`
	LandName          string              `json:"land_name,omitempty"`
	Lang              string              `json:"lang,omitempty"`
	DiscloseRecommend bool                `json:"disclose_recommend,omitempty"`
}

func (s *Service) acbaaCreateDreamLand(w http.ResponseWriter, r *http.Request, body []byte) {
	owner := s.acbaaCallerUID(r)
	if owner == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	v, err := msgpack.Decode(body)
	doc, ok := v.(map[string]any)
	if err != nil || !ok {
		acbaaError(w, 400, "3000")
		return
	}
	landID := msgpack.UintOf(doc["land_id"])
	if landID == 0 {
		acbaaError(w, 400, "3000")
		return
	}
	s.mu.Lock()
	if s.acbaaDreamLands == nil {
		s.acbaaDreamLands = map[uint64]acbaaDreamLand{}
	}
	for _, existing := range s.acbaaDreamLands {
		if existing.Owner == owner && existing.LandID == landID {
			s.mu.Unlock()
			w.Header().Set("Content-Type", "application/x-msgpack")
			w.WriteHeader(200)
			_, _ = w.Write(msgpack.Ordered("id", existing.ID))
			return
		}
	}
	id := acbaaRandomIDLocked(func(cand uint64) bool {
		_, exists := s.acbaaDreamLands[cand]
		return exists
	})
	s.acbaaDreamLands[id] = acbaaDreamLand{
		ID:                id,
		Owner:             owner,
		LandID:            landID,
		CreatedAt:         time.Now().Unix(),
		LandName:          s.acbaaNames[owner].Land,
		DiscloseRecommend: true,
	}
	s.acbaaSaveLocked()
	s.mu.Unlock()
	log.Printf("[acbaa] dream land created id=%s owner=%s land=%s", redact.Tag(id), redact.Tag(owner), redact.Tag(landID))
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("id", id))
}

func (s *Service) acbaaIssueDreamUploadURLs(w http.ResponseWriter, r *http.Request, body []byte) {
	owner := s.acbaaCallerUID(r)
	if owner == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	seg := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(seg) != 5 {
		acbaaError(w, 404, "3004")
		return
	}
	dreamID, err := strconv.ParseUint(seg[3], 10, 64)
	if err != nil || dreamID == 0 {
		acbaaError(w, 404, "3004")
		return
	}
	v, err := msgpack.Decode(body)
	doc, ok := v.(map[string]any)
	if err != nil || !ok {
		acbaaError(w, 400, "3000")
		return
	}
	count := int(msgpack.IntOf(doc["count"]))
	if count < 1 || count > 8 {
		acbaaError(w, 400, "3000")
		return
	}
	now := time.Now().Unix()
	base := acbaaResourceBase(r)
	urls := make([]any, 0, count)

	s.mu.Lock()
	dream, ok := s.acbaaDreamLands[dreamID]
	if !ok || dream.Owner != owner {
		s.mu.Unlock()
		acbaaError(w, 404, "3004")
		return
	}
	if s.acbaaUploadTickets == nil {
		s.acbaaUploadTickets = map[string]acbaaUploadTicket{}
	}
	// Prune expired staging tickets opportunistically.
	for tok, t := range s.acbaaUploadTickets {
		if now-t.IssuedAt > int64(uploadTicketTTL.Seconds()) {
			delete(s.acbaaUploadTickets, tok)
		}
	}
	for range count {
		tok := acbaaRandomToken(16)
		s.acbaaUploadTickets[tok] = acbaaUploadTicket{
			Owner:    owner,
			DreamID:  dreamID,
			IssuedAt: now,
		}
		urls = append(urls, base+"/resources/dreams/upload/"+tok)
	}
	s.acbaaSaveLocked()
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("urls", urls))
}

func (s *Service) acbaaUpdateDreamContents(w http.ResponseWriter, r *http.Request, body []byte) {
	owner := s.acbaaCallerUID(r)
	if owner == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	dreamID, err := strconv.ParseUint(strings.TrimPrefix(r.URL.Path, "/api/v1/dream_lands/"), 10, 64)
	if err != nil || dreamID == 0 {
		acbaaError(w, 404, "3004")
		return
	}
	v, err := msgpack.Decode(body)
	doc, ok := v.(map[string]any)
	if err != nil || !ok {
		acbaaError(w, 400, "3000")
		return
	}
	meta, metaOK := doc["meta"].([]byte)
	rawContents, listOK := doc["contents"].([]any)
	if !metaOK || !listOK || len(rawContents) == 0 || len(rawContents) > 8 {
		acbaaError(w, 400, "3000")
		return
	}

	s.mu.Lock()
	dream, ok := s.acbaaDreamLands[dreamID]
	if !ok || dream.Owner != owner {
		s.mu.Unlock()
		acbaaError(w, 404, "3004")
		return
	}
	oldContents := append([]acbaaDreamContent(nil), dream.Contents...)
	newContentID := dream.ContentID + 1
	fallbackLand := s.acbaaNames[owner].Land
	s.mu.Unlock()

	type resolved struct {
		item   acbaaDreamContent
		token  string
		reused bool
	}
	committed := make([]resolved, 0, len(rawContents))
	var digestParts [][]byte
	digestParts = append(digestParts, meta)

	const uploadMarker = "/resources/dreams/upload/"
	dreamPrefix := fmt.Sprintf("/resources/dreams/%d/", dreamID)

	for i, raw := range rawContents {
		m, ok := raw.(map[string]any)
		if !ok {
			acbaaError(w, 400, "3000")
			return
		}
		purpose, _ := m["purpose"].(string)
		if len(purpose) >= 0x20 {
			purpose = purpose[:0x1f]
		}
		num := int(msgpack.IntOf(m["number"]))
		rawURL, _ := m["url"].(string)
		reportedSize := msgpack.UintOf(m["size"])

		if idx := strings.Index(rawURL, uploadMarker); idx >= 0 {
			tok := rawURL[idx+len(uploadMarker):]
			if q := strings.IndexByte(tok, '?'); q >= 0 {
				tok = tok[:q]
			}
			s.mu.Lock()
			ticket, tokOK := s.acbaaUploadTickets[tok]
			s.mu.Unlock()
			if !tokOK || ticket.Owner != owner || ticket.DreamID != dreamID || !ticket.Uploaded {
				acbaaError(w, 400, "3000")
				return
			}
			dstRel := fmt.Sprintf("%d/%d/%d_%s_%d", dreamID, newContentID, i, sanitizeSegment(purpose), num)
			moved, err := s.renameBlob("dream/staging/"+tok, "dream/"+dstRel, owner)
			if err != nil {
				log.Printf("[acbaa] dream commit rename failed: %v", redact.Err(err))
				http.Error(w, "storage error", http.StatusInternalServerError)
				return
			}
			if !moved {
				acbaaError(w, 400, "3000")
				return
			}
			size := ticket.Size
			if size == 0 {
				size = reportedSize
			}
			committed = append(committed, resolved{
				item:  acbaaDreamContent{Purpose: purpose, Number: num, Size: size, BlobRel: dstRel},
				token: tok,
			})
			digestParts = append(digestParts, []byte(fmt.Sprintf("%s:%d:%d:%s;", purpose, num, size, tok)))
			continue
		}
		if idx := strings.Index(rawURL, dreamPrefix); idx >= 0 {
			rel := fmt.Sprintf("%d/", dreamID) + rawURL[idx+len(dreamPrefix):]
			if _, exists, err := s.getBlob("dream/" + rel); err == nil && exists {
				committed = append(committed, resolved{
					item:   acbaaDreamContent{Purpose: purpose, Number: num, Size: reportedSize, BlobRel: rel},
					reused: true,
				})
				digestParts = append(digestParts, []byte(fmt.Sprintf("%s:%d:%d:%s;", purpose, num, reportedSize, rel)))
				continue
			}
		}
		acbaaError(w, 400, "3000")
		return
	}

	if err := s.putBlob(fmt.Sprintf("dream/%d/meta", dreamID), owner, meta); err != nil {
		log.Printf("[acbaa] dream meta write failed: %v", redact.Err(err))
		http.Error(w, "storage error", http.StatusInternalServerError)
		return
	}
	landName, lang, disclose := parseDreamMeta(meta, fallbackLand, true)
	now := time.Now().Unix()

	items := make([]acbaaDreamContent, 0, len(committed))
	keptRel := map[string]bool{}
	for _, r := range committed {
		items = append(items, r.item)
		keptRel[r.item.BlobRel] = true
	}

	s.mu.Lock()
	cur, ok := s.acbaaDreamLands[dreamID]
	if !ok || cur.Owner != owner {
		s.mu.Unlock()
		acbaaError(w, 404, "3004")
		return
	}
	cur.ContentID = newContentID
	cur.Digest = sha1Hex(digestParts...)
	cur.CreatedAt = now
	cur.Contents = items
	cur.LandName = landName
	cur.Lang = lang
	cur.DiscloseRecommend = disclose
	s.acbaaDreamLands[dreamID] = cur
	for _, c := range committed {
		if c.token != "" {
			delete(s.acbaaUploadTickets, c.token)
		}
	}
	s.acbaaSaveLocked()
	s.mu.Unlock()

	for _, old := range oldContents {
		if old.BlobRel != "" && !keptRel[old.BlobRel] {
			s.deleteBlob("dream/" + old.BlobRel)
		}
	}
	log.Printf("[acbaa] dream land updated id=%s content_id=%d chunks=%d", redact.Tag(dreamID), newContentID, len(items))
	w.WriteHeader(200)
}

func (s *Service) acbaaUpdateDreamMeta(w http.ResponseWriter, r *http.Request, body []byte) {
	owner := s.acbaaCallerUID(r)
	if owner == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	dreamID, err := strconv.ParseUint(strings.TrimPrefix(r.URL.Path, "/api/v1/dream_lands/"), 10, 64)
	if err != nil || dreamID == 0 {
		acbaaError(w, 404, "3004")
		return
	}
	v, err := msgpack.Decode(body)
	doc, ok := v.(map[string]any)
	if err != nil || !ok {
		acbaaError(w, 400, "3000")
		return
	}
	meta, ok := doc["meta"].([]byte)
	if !ok {
		acbaaError(w, 400, "3000")
		return
	}
	s.mu.Lock()
	cur, exists := s.acbaaDreamLands[dreamID]
	fallbackLand := s.acbaaNames[owner].Land
	s.mu.Unlock()
	if !exists || cur.Owner != owner {
		acbaaError(w, 404, "3004")
		return
	}
	if err := s.putBlob(fmt.Sprintf("dream/%d/meta", dreamID), owner, meta); err != nil {
		http.Error(w, "storage error", http.StatusInternalServerError)
		return
	}
	landName, lang, disclose := parseDreamMeta(meta, fallbackLand, cur.DiscloseRecommend)
	s.mu.Lock()
	if cur, exists = s.acbaaDreamLands[dreamID]; exists && cur.Owner == owner {
		cur.LandName = landName
		cur.Lang = lang
		cur.DiscloseRecommend = disclose
		s.acbaaDreamLands[dreamID] = cur
		s.acbaaSaveLocked()
	}
	s.mu.Unlock()
	w.WriteHeader(200)
}

func (s *Service) acbaaDeleteDreamLand(w http.ResponseWriter, r *http.Request) {
	owner := s.acbaaCallerUID(r)
	if owner == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	dreamID, err := strconv.ParseUint(strings.TrimPrefix(r.URL.Path, "/api/v1/dream_lands/"), 10, 64)
	if err != nil || dreamID == 0 {
		acbaaError(w, 404, "3004")
		return
	}
	s.mu.Lock()
	cur, exists := s.acbaaDreamLands[dreamID]
	if !exists || cur.Owner != owner {
		s.mu.Unlock()
		acbaaError(w, 404, "3004")
		return
	}
	delete(s.acbaaDreamLands, dreamID)
	s.acbaaSaveLocked()
	s.mu.Unlock()

	s.deleteDreamBlobs(cur)
	log.Printf("[acbaa] dream land deleted id=%s", redact.Tag(dreamID))
	w.WriteHeader(200)
}

func (s *Service) deleteDreamBlobs(d acbaaDreamLand) {
	s.deleteBlob(fmt.Sprintf("dream/%d/meta", d.ID))
	for _, c := range d.Contents {
		if c.BlobRel != "" {
			s.deleteBlob("dream/" + c.BlobRel)
		}
	}
}

func (s *Service) acbaaSearchDreamLands(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	offset, limit := parsePage(r, 20, 100)
	searchType := q.Get("q[search_type]")
	idStr := q.Get("q[id]")
	landName := strings.ToLower(strings.TrimSpace(q.Get("q[land_name]")))
	lang := strings.ToLower(strings.TrimSpace(q.Get("q[lang]")))
	caller := s.acbaaCallerUID(r)

	s.mu.Lock()
	var published []acbaaDreamLand
	for _, d := range s.acbaaDreamLands {
		if d.ContentID != 0 && len(d.Contents) > 0 && len(d.Digest) == 40 {
			published = append(published, d)
		}
	}
	s.mu.Unlock()

	var matched []acbaaDreamLand
	switch {
	case idStr != "":
		if wantID, err := strconv.ParseUint(idStr, 10, 64); err == nil && wantID != 0 {
			for _, d := range published {
				if d.ID == wantID {
					matched = append(matched, d)
				}
			}
		}
	case searchType == "name" && landName != "":
		for _, d := range published {
			if strings.Contains(strings.ToLower(d.LandName), landName) {
				matched = append(matched, d)
			}
		}
	case searchType == "recommend":
		for _, d := range published {
			if d.DiscloseRecommend && (lang == "" || strings.EqualFold(d.Lang, lang)) {
				matched = append(matched, d)
			}
		}
		if len(matched) == 0 {
			for _, d := range published {
				if d.DiscloseRecommend {
					matched = append(matched, d)
				}
			}
		}
	default:
		matched = published
	}

	sort.Slice(matched, func(i, j int) bool {
		// In recommend/browse, prefer other players' islands first while still
		// keeping caller's own island reachable if it is the only one published.
		if searchType == "recommend" && caller != 0 {
			oi, oj := matched[i].Owner == caller, matched[j].Owner == caller
			if oi != oj {
				return !oi
			}
		}
		if matched[i].CreatedAt != matched[j].CreatedAt {
			return matched[i].CreatedAt > matched[j].CreatedAt
		}
		return matched[i].ID < matched[j].ID
	})

	total := len(matched)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	slice := matched[offset:end]
	base := acbaaResourceBase(r)
	out := make([]any, 0, len(slice))
	for _, d := range slice {
		contents := make([]any, 0, len(d.Contents))
		for _, c := range d.Contents {
			contents = append(contents, msgpack.Raw(msgpack.Ordered(
				"purpose", c.Purpose,
				"number", c.Number,
				"url", base+"/resources/dreams/"+c.BlobRel,
				"size", c.Size,
			)))
		}
		out = append(out, msgpack.Raw(msgpack.Ordered(
			"id", d.ID,
			"meta", fmt.Sprintf("%s/resources/dreams/%d/meta", base, d.ID),
			"content_id", d.ContentID,
			"digest", d.Digest,
			"created_at", d.CreatedAt,
			"contents", contents,
			"official_flag", d.OfficialFlag,
		)))
	}
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("total", total, "count", len(out), "dreams", out))
}

func (s *Service) acbaaDreamFeedback(w http.ResponseWriter, r *http.Request, body []byte) {
	if s.acbaaCallerUID(r) == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	if _, err := msgpack.Decode(body); err != nil {
		acbaaError(w, 400, "3000")
		return
	}
	w.WriteHeader(200)
}

func (s *Service) acbaaHandleDreamHistory(w http.ResponseWriter, r *http.Request, body []byte, add bool) {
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
	dreamID := msgpack.UintOf(doc["dream_land_id"])
	if dreamID == 0 {
		acbaaError(w, 400, "3000")
		return
	}
	s.mu.Lock()
	if s.acbaaDreamHistory == nil {
		s.acbaaDreamHistory = map[uint64][]uint64{}
	}
	list := removeUint64(s.acbaaDreamHistory[me], dreamID)
	if add {
		list = append([]uint64{dreamID}, list...)
		if len(list) > 100 {
			list = list[:100]
		}
	}
	s.acbaaDreamHistory[me] = list
	s.acbaaSaveLocked()
	s.mu.Unlock()
	w.WriteHeader(200)
}

func parseDreamMeta(meta []byte, fallbackLand string, defaultDisclose bool) (string, string, bool) {
	landName := fallbackLand
	lang := ""
	disclose := defaultDisclose
	v, err := msgpack.Decode(meta)
	if err != nil {
		return landName, lang, disclose
	}
	m, ok := v.(map[string]any)
	if !ok {
		return landName, lang, disclose
	}
	if s, ok := m["mMtVNm"].(string); ok && strings.TrimSpace(s) != "" {
		landName = s
	}
	if s, ok := m["mMtLang"].(string); ok {
		lang = s
	}
	if b, ok := m["mMtIsDiscloseRecommend"].(bool); ok {
		disclose = b
	}
	return landName, lang, disclose
}
