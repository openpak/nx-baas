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

// acbaaResortPlanner is a player's Happy Home Network profile (RA-XXXX-XXXX-XXXX).
type acbaaResortPlanner struct {
	ID              uint64 `json:"id"`
	Owner           uint64 `json:"owner"`
	RegisteredAt    int64  `json:"registered_at"`
	Name            string `json:"name,omitempty"`
	Gender          uint64 `json:"gender,omitempty"`
	Grade           uint64 `json:"grade,omitempty"`
	PromotionColor  uint64 `json:"promotion_color,omitempty"`
	DesignAuthorID  uint64 `json:"design_author_id,omitempty"`
	TotalVisitCount uint64 `json:"total_visit_count,omitempty"`
	ProfileRaw      []byte `json:"profile_raw,omitempty"` // raw msgpack uploaded via PUT .../profile
}

// acbaaResort is a published Happy Home Network vacation home or facility.
// Its binaries (meta, body, image1, image2, web_image1, web_image2) live in
// the blob store under resort/<id>/<part>.
type acbaaResort struct {
	ID            uint64 `json:"id"`
	PlannerID     uint64 `json:"planner_id"`
	Owner         uint64 `json:"owner"`
	Slot          int    `json:"slot"`
	Order         int    `json:"order"`
	StructureKind uint64 `json:"structure_kind"`
	VisitCount    uint64 `json:"visit_count"`
	CreatedAt     int64  `json:"created_at"`
	UpdatedAt     int64  `json:"updated_at"`
	Digest        string `json:"digest"` // 40-char lowercase SHA-1 hex of body
	HasImage2     bool   `json:"has_image2,omitempty"`
	HasWebImage2  bool   `json:"has_web_image2,omitempty"`
	Lang          string `json:"lang,omitempty"`
}

func (s *Service) acbaaCreateResortPlanner(w http.ResponseWriter, r *http.Request) {
	owner := s.acbaaCallerUID(r)
	if owner == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	s.mu.Lock()
	if s.acbaaResortPlanners == nil {
		s.acbaaResortPlanners = map[uint64]acbaaResortPlanner{}
	}
	for _, p := range s.acbaaResortPlanners {
		if p.Owner == owner {
			s.mu.Unlock()
			w.Header().Set("Content-Type", "application/x-msgpack")
			w.WriteHeader(200)
			_, _ = w.Write(msgpack.Ordered("id", p.ID))
			return
		}
	}
	id := acbaaRandomIDLocked(func(cand uint64) bool {
		_, exists := s.acbaaResortPlanners[cand]
		return exists
	})
	s.acbaaResortPlanners[id] = acbaaResortPlanner{
		ID:           id,
		Owner:        owner,
		RegisteredAt: time.Now().Unix(),
		Name:         truncateUTF8(s.acbaaNames[owner].User, 0x28),
	}
	s.acbaaSaveLocked()
	s.mu.Unlock()
	log.Printf("[acbaa] resort planner created id=%s owner=%s", redact.Tag(id), redact.Tag(owner))
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("id", id))
}

func (s *Service) acbaaGetResortPlannerProfile(w http.ResponseWriter, r *http.Request) {
	seg := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(seg) != 5 {
		acbaaError(w, 404, "3004")
		return
	}
	plannerID, err := strconv.ParseUint(seg[3], 10, 64)
	if err != nil || plannerID == 0 {
		acbaaError(w, 404, "3004")
		return
	}
	s.mu.Lock()
	p, ok := s.acbaaResortPlanners[plannerID]
	var icon []byte
	var fallbackName string
	if ok {
		icon = s.acbaaUserIcons[p.Owner]
		fallbackName = s.acbaaNames[p.Owner].User
	}
	s.mu.Unlock()
	if !ok {
		acbaaError(w, 404, "3005")
		return
	}
	// Merge stored raw profile fields (0x1e04d10 reads $.gender, $.name,
	// $.user_icon, $.grade, $.total_visit_count, $.promotion_color) with live
	// counters and icon so callers always receive valid msgpack.
	p = hydratePlanner(p)
	out := map[string]any{}
	if len(p.ProfileRaw) > 0 {
		if v, err := msgpack.Decode(p.ProfileRaw); err == nil {
			if m, ok := v.(map[string]any); ok {
				for k, val := range m {
					out[k] = val
				}
			}
		}
	}
	name := p.Name
	if name == "" {
		name = fallbackName
	}
	if _, has := out["name"]; !has {
		out["name"] = truncateUTF8(name, 0x28)
	}
	if _, has := out["gender"]; !has {
		out["gender"] = p.Gender
	}
	if _, has := out["grade"]; !has {
		out["grade"] = p.Grade
	}
	if _, has := out["promotion_color"]; !has {
		out["promotion_color"] = p.PromotionColor
	}
	out["total_visit_count"] = p.TotalVisitCount
	if len(icon) > 0 {
		out["user_icon"] = icon
	} else if _, has := out["user_icon"]; !has {
		out["user_icon"] = []byte{}
	}
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Encode(out))
}

func (s *Service) acbaaUpdateResortPlannerProfile(w http.ResponseWriter, r *http.Request, body []byte) {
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
	plannerID, err := strconv.ParseUint(seg[3], 10, 64)
	if err != nil || plannerID == 0 {
		acbaaError(w, 404, "3004")
		return
	}
	v, err := msgpack.Decode(body)
	doc, ok := v.(map[string]any)
	if err != nil || !ok {
		acbaaError(w, 400, "3000")
		return
	}
	s.mu.Lock()
	p, exists := s.acbaaResortPlanners[plannerID]
	if !exists || p.Owner != owner {
		s.mu.Unlock()
		acbaaError(w, 404, "3004")
		return
	}
	p.ProfileRaw = append([]byte(nil), body...)
	applyPlannerProfile(&p, doc)
	if icon, ok := doc["user_icon"].([]byte); ok && len(icon) > 0 {
		if s.acbaaUserIcons == nil {
			s.acbaaUserIcons = map[uint64][]byte{}
		}
		s.acbaaUserIcons[owner] = icon
	}
	s.acbaaResortPlanners[plannerID] = p
	s.acbaaSaveLocked()
	s.mu.Unlock()
	w.WriteHeader(200)
}

func (s *Service) acbaaListResortFollows(w http.ResponseWriter, r *http.Request) {
	me := s.acbaaCallerUID(r)
	if me == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	offset, limit := parsePage(r, 50, 100)
	s.mu.Lock()
	ids := append([]uint64(nil), s.acbaaResortFollows[me]...)
	type entry struct {
		p    acbaaResortPlanner
		icon []byte
	}
	var entries []entry
	for _, pid := range ids {
		if p, ok := s.acbaaResortPlanners[pid]; ok {
			entries = append(entries, entry{p: p, icon: s.acbaaUserIcons[p.Owner]})
		}
	}
	s.mu.Unlock()

	total := len(entries)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	out := make([]any, 0, end-offset)
	for _, e := range entries[offset:end] {
		ep := hydratePlanner(e.p)
		icon := e.icon
		if icon == nil {
			icon = []byte{}
		}
		reg := ep.RegisteredAt
		if reg == 0 {
			reg = 1
		}
		out = append(out, msgpack.Raw(msgpack.Ordered(
			"id", ep.ID,
			"name", truncateUTF8(ep.Name, 0x28),
			"gender", ep.Gender,
			"user_icon", icon,
			"registered_at", reg,
		)))
	}
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("total", total, "count", len(out), "resort_planners", out))
}

func (s *Service) acbaaAddResortFollow(w http.ResponseWriter, r *http.Request, body []byte) {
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
	targetID := msgpack.UintOf(doc["id"])
	if targetID == 0 {
		acbaaError(w, 400, "3000")
		return
	}
	s.mu.Lock()
	if _, exists := s.acbaaResortPlanners[targetID]; !exists {
		s.mu.Unlock()
		acbaaError(w, 404, "3005")
		return
	}
	if s.acbaaResortFollows == nil {
		s.acbaaResortFollows = map[uint64][]uint64{}
	}
	list := s.acbaaResortFollows[me]
	found := false
	for _, id := range list {
		if id == targetID {
			found = true
			break
		}
	}
	if !found {
		list = append(list, targetID)
		s.acbaaResortFollows[me] = list
		s.acbaaSaveLocked()
	}
	count := len(list)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("follow_count", count))
}

func (s *Service) acbaaRemoveResortFollow(w http.ResponseWriter, r *http.Request, body []byte) {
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
	ids, _ := doc["ids"].([]any)
	drop := map[uint64]bool{}
	for _, raw := range ids {
		if id := msgpack.UintOf(raw); id != 0 {
			drop[id] = true
		}
	}
	s.mu.Lock()
	list := s.acbaaResortFollows[me]
	kept := make([]uint64, 0, len(list))
	for _, id := range list {
		if !drop[id] {
			kept = append(kept, id)
		}
	}
	if len(kept) != len(list) {
		s.acbaaResortFollows[me] = kept
		s.acbaaSaveLocked()
	}
	count := len(kept)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("follow_count", count))
}

func (s *Service) acbaaCreateResort(w http.ResponseWriter, r *http.Request, body []byte) {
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
	slot := int(msgpack.IntOf(doc["slot"]))
	rawBody, bodyOK := doc["body"].([]byte)
	rawMeta, metaOK := doc["meta"].([]byte)
	img1, img1OK := doc["image1"].([]byte)
	webImg1, webImg1OK := doc["web_image1"].([]byte)
	if !bodyOK || !metaOK || !img1OK || !webImg1OK {
		acbaaError(w, 400, "3000")
		return
	}
	img2, _ := doc["image2"].([]byte)
	webImg2, _ := doc["web_image2"].([]byte)

	s.mu.Lock()
	if s.acbaaResortPlanners == nil {
		s.acbaaResortPlanners = map[uint64]acbaaResortPlanner{}
	}
	var plannerID uint64
	for _, p := range s.acbaaResortPlanners {
		if p.Owner == owner {
			plannerID = p.ID
			break
		}
	}
	if plannerID == 0 {
		plannerID = acbaaRandomIDLocked(func(cand uint64) bool {
			_, exists := s.acbaaResortPlanners[cand]
			return exists
		})
		s.acbaaResortPlanners[plannerID] = acbaaResortPlanner{
			ID:           plannerID,
			Owner:        owner,
			RegisteredAt: time.Now().Unix(),
			Name:         truncateUTF8(s.acbaaNames[owner].User, 0x28),
		}
	}
	if s.acbaaResorts == nil {
		s.acbaaResorts = map[uint64]acbaaResort{}
	}
	var replacedID uint64
	for _, existing := range s.acbaaResorts {
		if existing.PlannerID == plannerID && existing.Slot == slot {
			replacedID = existing.ID
			break
		}
	}
	id := replacedID
	if id == 0 {
		id = acbaaRandomIDLocked(func(cand uint64) bool {
			_, exists := s.acbaaResorts[cand]
			return exists
		})
	}
	order := len(s.acbaaResorts)
	var createdAt int64
	var visitCount uint64
	if prev, ok := s.acbaaResorts[id]; ok {
		order = prev.Order
		createdAt = prev.CreatedAt
		visitCount = prev.VisitCount
	}
	s.mu.Unlock()

	prefix := fmt.Sprintf("resort/%d/", id)
	for _, part := range []struct {
		name string
		data []byte
	}{
		{"body", rawBody},
		{"meta", rawMeta},
		{"image1", img1},
		{"web_image1", webImg1},
	} {
		if err := s.putBlob(prefix+part.name, owner, part.data); err != nil {
			log.Printf("[acbaa] resort blob write %s failed: %v", part.name, redact.Err(err))
			http.Error(w, "storage error", http.StatusInternalServerError)
			return
		}
	}
	if len(img2) > 0 {
		if err := s.putBlob(prefix+"image2", owner, img2); err != nil {
			http.Error(w, "storage error", http.StatusInternalServerError)
			return
		}
	} else {
		s.deleteBlob(prefix + "image2")
	}
	if len(webImg2) > 0 {
		if err := s.putBlob(prefix+"web_image2", owner, webImg2); err != nil {
			http.Error(w, "storage error", http.StatusInternalServerError)
			return
		}
	} else {
		s.deleteBlob(prefix + "web_image2")
	}

	now := time.Now().Unix()
	if createdAt == 0 {
		createdAt = now
	}
	kind, lang := parseResortMeta(rawMeta)
	s.mu.Lock()
	s.acbaaResorts[id] = acbaaResort{
		ID:            id,
		PlannerID:     plannerID,
		Owner:         owner,
		Slot:          slot,
		Order:         order,
		StructureKind: kind,
		VisitCount:    visitCount,
		CreatedAt:     createdAt,
		UpdatedAt:     now,
		Digest:        sha1Hex(rawBody),
		HasImage2:     len(img2) > 0,
		HasWebImage2:  len(webImg2) > 0,
		Lang:          lang,
	}
	s.acbaaSaveLocked()
	s.mu.Unlock()

	linkURL := fmt.Sprintf("%s/resources/resorts/%d/web_image1", acbaaResourceBase(r), id)
	log.Printf("[acbaa] resort saved id=%s planner=%s slot=%d body=%dB", redact.Tag(id), redact.Tag(plannerID), slot, len(rawBody))
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("id", id, "link_url", linkURL))
}

func (s *Service) acbaaUpdateResortMeta(w http.ResponseWriter, r *http.Request, body []byte) {
	owner := s.acbaaCallerUID(r)
	if owner == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	id, err := strconv.ParseUint(strings.TrimPrefix(r.URL.Path, "/api/v1/resorts/"), 10, 64)
	if err != nil || id == 0 {
		acbaaError(w, 404, "3004")
		return
	}
	v, err := msgpack.Decode(body)
	doc, ok := v.(map[string]any)
	if err != nil || !ok {
		acbaaError(w, 400, "3000")
		return
	}
	rawMeta, ok := doc["meta"].([]byte)
	if !ok {
		acbaaError(w, 400, "3000")
		return
	}
	s.mu.Lock()
	cur, exists := s.acbaaResorts[id]
	s.mu.Unlock()
	if !exists || cur.Owner != owner {
		acbaaError(w, 404, "3004")
		return
	}
	if err := s.putBlob(fmt.Sprintf("resort/%d/meta", id), owner, rawMeta); err != nil {
		http.Error(w, "storage error", http.StatusInternalServerError)
		return
	}
	kind, lang := parseResortMeta(rawMeta)
	s.mu.Lock()
	if cur, exists = s.acbaaResorts[id]; exists && cur.Owner == owner {
		cur.UpdatedAt = time.Now().Unix()
		cur.StructureKind = kind
		if lang != "" {
			cur.Lang = lang
		}
		s.acbaaResorts[id] = cur
		s.acbaaSaveLocked()
	}
	s.mu.Unlock()
	w.WriteHeader(200)
}

func (s *Service) acbaaDeleteResort(w http.ResponseWriter, r *http.Request) {
	owner := s.acbaaCallerUID(r)
	if owner == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	id, err := strconv.ParseUint(strings.TrimPrefix(r.URL.Path, "/api/v1/resorts/"), 10, 64)
	if err != nil || id == 0 {
		acbaaError(w, 404, "3004")
		return
	}
	s.mu.Lock()
	cur, exists := s.acbaaResorts[id]
	if !exists || cur.Owner != owner {
		s.mu.Unlock()
		acbaaError(w, 404, "3004")
		return
	}
	delete(s.acbaaResorts, id)
	s.acbaaSaveLocked()
	s.mu.Unlock()
	s.deleteResortBlobs(id)
	w.WriteHeader(200)
}

func (s *Service) deleteResortBlobs(id uint64) {
	prefix := fmt.Sprintf("resort/%d/", id)
	for _, part := range []string{"body", "meta", "image1", "image2", "web_image1", "web_image2"} {
		s.deleteBlob(prefix + part)
	}
}

func (s *Service) acbaaRearrangeResorts(w http.ResponseWriter, r *http.Request, body []byte) {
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
	orders, ok := doc["orders"].([]any)
	if !ok {
		acbaaError(w, 400, "3000")
		return
	}
	s.mu.Lock()
	for idx, raw := range orders {
		id := msgpack.UintOf(raw)
		if cur, exists := s.acbaaResorts[id]; exists && cur.Owner == owner {
			cur.Order = idx
			s.acbaaResorts[id] = cur
		}
	}
	s.acbaaSaveLocked()
	s.mu.Unlock()
	w.WriteHeader(200)
}

func (s *Service) acbaaResortFeedback(w http.ResponseWriter, r *http.Request, body []byte) {
	if s.acbaaCallerUID(r) == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	seg := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(seg) != 5 {
		acbaaError(w, 404, "3004")
		return
	}
	id, err := strconv.ParseUint(seg[3], 10, 64)
	if err != nil || id == 0 {
		acbaaError(w, 404, "3004")
		return
	}
	v, err := msgpack.Decode(body)
	doc, ok := v.(map[string]any)
	if err != nil || !ok {
		acbaaError(w, 400, "3000")
		return
	}
	kind, _ := doc["kind"].(string)
	if strings.Contains(strings.ToLower(kind), "visit") {
		s.mu.Lock()
		if cur, exists := s.acbaaResorts[id]; exists {
			cur.VisitCount++
			s.acbaaResorts[id] = cur
			if p, pOK := s.acbaaResortPlanners[cur.PlannerID]; pOK {
				p.TotalVisitCount++
				s.acbaaResortPlanners[cur.PlannerID] = p
			}
			s.acbaaSaveLocked()
		}
		s.mu.Unlock()
	}
	w.WriteHeader(200)
}

func (s *Service) acbaaSearchResorts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	offset, limit := parsePage(r, 20, 100)
	searchType := q.Get("q[search_type]")
	plannerStr := q.Get("q[resort_planner_id]")
	lang := strings.TrimSpace(q.Get("q[language]"))
	caller := s.acbaaCallerUID(r)

	type row struct {
		resort  acbaaResort
		planner acbaaResortPlanner
		icon    []byte
	}
	s.mu.Lock()
	var all []row
	for _, res := range s.acbaaResorts {
		if res.ID == 0 || res.PlannerID == 0 || len(res.Digest) != 40 {
			continue
		}
		all = append(all, row{
			resort:  res,
			planner: s.acbaaResortPlanners[res.PlannerID],
			icon:    s.acbaaUserIcons[res.Owner],
		})
	}
	s.mu.Unlock()

	var matched []row
	switch {
	case plannerStr != "":
		if want, err := strconv.ParseUint(plannerStr, 10, 64); err == nil && want != 0 {
			for _, rw := range all {
				if rw.resort.PlannerID == want {
					matched = append(matched, rw)
				}
			}
		}
	case searchType == "pickup":
		if lang != "" && !strings.EqualFold(lang, "ALL") {
			for _, rw := range all {
				if strings.EqualFold(rw.resort.Lang, lang) {
					matched = append(matched, rw)
				}
			}
		}
		if len(matched) == 0 {
			matched = all
		}
	default:
		matched = all
	}

	sort.Slice(matched, func(i, j int) bool {
		if searchType == "id_search" || plannerStr != "" {
			if matched[i].resort.Order != matched[j].resort.Order {
				return matched[i].resort.Order < matched[j].resort.Order
			}
		} else if searchType == "pickup" && caller != 0 {
			oi, oj := matched[i].resort.Owner == caller, matched[j].resort.Owner == caller
			if oi != oj {
				return !oi
			}
		}
		if matched[i].resort.UpdatedAt != matched[j].resort.UpdatedAt {
			return matched[i].resort.UpdatedAt > matched[j].resort.UpdatedAt
		}
		return matched[i].resort.ID < matched[j].resort.ID
	})

	total := len(matched)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	base := acbaaResourceBase(r)
	headers := make([]any, 0, end-offset)
	for _, rw := range matched[offset:end] {
		res := rw.resort
		p := hydratePlanner(rw.planner)
		resBase := fmt.Sprintf("%s/resources/resorts/%d/", base, res.ID)
		pairs := []any{
			"id", res.ID,
			"resort_planner_id", res.PlannerID,
			"resort_planner_name", truncateUTF8(p.Name, 0x28),
			"resort_planner_gender", p.Gender,
			"resort_planner_grade", p.Grade & 0xff,
			"resort_planner_promotion_color", p.PromotionColor & 0xff,
		}
		if p.DesignAuthorID != 0 {
			pairs = append(pairs, "design_author_id", p.DesignAuthorID)
		}
		createdAt := res.CreatedAt
		if createdAt == 0 {
			createdAt = 1
		}
		updatedAt := res.UpdatedAt
		if updatedAt == 0 {
			updatedAt = createdAt
		}
		pairs = append(pairs,
			"structure_kind", res.StructureKind&0xff,
			"slot", res.Slot,
			"visit_count", res.VisitCount,
			"total_visit_count", p.TotalVisitCount,
			"created_at", createdAt,
			"updated_at", updatedAt,
			"digest", res.Digest,
		)
		if len(rw.icon) > 0 {
			pairs = append(pairs, "user_icon", rw.icon)
		}
		pairs = append(pairs,
			"meta", resBase+"meta",
			"body", resBase+"body",
			"image1", resBase+"image1",
		)
		if res.HasImage2 {
			pairs = append(pairs, "image2", resBase+"image2")
		}
		pairs = append(pairs, "link_url", resBase+"web_image1")
		headers = append(headers, msgpack.Raw(msgpack.Ordered(pairs...)))
	}
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("total", total, "count", len(headers), "headers", headers))
}

func applyPlannerProfile(p *acbaaResortPlanner, doc map[string]any) {
	// ACNH PUTs PascalCase/prefixed keys (mPNm, mGender, mCoordinatorGrade,
	// mPromotionColor, mDesignAuthorId) while GET responses use snake_case.
	if name, ok := doc["mPNm"].(string); ok && name != "" {
		p.Name = truncateUTF8(name, 0x28)
	} else if name, ok := doc["name"].(string); ok && name != "" {
		p.Name = truncateUTF8(name, 0x28)
	}
	if v, ok := doc["mGender"]; ok {
		p.Gender = msgpack.UintOf(v)
	} else if v, ok := doc["gender"]; ok {
		p.Gender = msgpack.UintOf(v)
	}
	if v, ok := doc["mCoordinatorGrade"]; ok {
		p.Grade = msgpack.UintOf(v)
	} else if v, ok := doc["grade"]; ok {
		p.Grade = msgpack.UintOf(v)
	}
	if v, ok := doc["mPromotionColor"]; ok {
		p.PromotionColor = msgpack.UintOf(v)
	} else if v, ok := doc["promotion_color"]; ok {
		p.PromotionColor = msgpack.UintOf(v)
	}
	if v, ok := doc["mDesignAuthorId"]; ok {
		p.DesignAuthorID = msgpack.UintOf(v)
	} else if v, ok := doc["design_author_id"]; ok {
		p.DesignAuthorID = msgpack.UintOf(v)
	}
}

func hydratePlanner(p acbaaResortPlanner) acbaaResortPlanner {
	if len(p.ProfileRaw) == 0 {
		return p
	}
	if v, err := msgpack.Decode(p.ProfileRaw); err == nil {
		if m, ok := v.(map[string]any); ok {
			applyPlannerProfile(&p, m)
		}
	}
	return p
}

func parseResortMeta(meta []byte) (uint64, string) {
	v, err := msgpack.Decode(meta)
	if err != nil {
		return 0, ""
	}
	m, ok := v.(map[string]any)
	if !ok {
		return 0, ""
	}
	kind := msgpack.UintOf(m["mStructureKind"])
	lang, _ := m["mMtLang"].(string)
	return kind, lang
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && (s[maxBytes]&0xc0) == 0x80 {
		maxBytes--
	}
	return s[:maxBytes]
}
