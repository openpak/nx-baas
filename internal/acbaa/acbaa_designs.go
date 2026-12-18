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

// acbaaDesignPlayer is a player's Custom Designs Portal creator profile
// (MA-XXXX-XXXX-XXXX).
type acbaaDesignPlayer struct {
	ID           uint64 `json:"id"`
	Owner        uint64 `json:"owner"`
	Name         string `json:"name"`
	RegisteredAt int64  `json:"registered_at"`
}

// acbaaDesign is a published Custom Design (MO-XXXX-XXXX-XXXX). Its binaries
// (body, meta, net_image, preview_image) live in the blob store under
// design/<id>/<part>.
type acbaaDesign struct {
	ID               uint64 `json:"id"`
	DesignPlayerID   uint64 `json:"design_player_id"`
	DesignPlayerName string `json:"design_player_name"`
	Owner            uint64 `json:"owner"`
	LandID           uint64 `json:"land_id,omitempty"`
	LandName         string `json:"land_name,omitempty"`
	LandDisplayID    uint8  `json:"land_display_id,omitempty"`
	CreatedAt        int64  `json:"created_at"`
	UpdatedAt        int64  `json:"updated_at"`
	Digest           string `json:"digest"` // 40-char lowercase SHA-1 hex of body
	Title            string `json:"title,omitempty"`
	Pro              bool   `json:"pro,omitempty"`
	DesignType       string `json:"design_type,omitempty"`
	Lang             string `json:"lang,omitempty"`
	HasNetImage      bool   `json:"has_net_image,omitempty"`
	HasPreviewImage  bool   `json:"has_preview_image,omitempty"`
	DownloadCount    uint64 `json:"download_count,omitempty"`
}

func (s *Service) acbaaRegisterDesignPlayer(w http.ResponseWriter, r *http.Request, body []byte) {
	owner := s.acbaaCallerUID(r)
	if owner == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	var reqName string
	if len(body) > 0 {
		if v, err := msgpack.Decode(body); err == nil {
			if doc, ok := v.(map[string]any); ok {
				if n, ok := doc["name"].(string); ok {
					reqName = strings.TrimSpace(n)
				}
			}
		}
	}
	s.mu.Lock()
	if s.acbaaDesignPlayers == nil {
		s.acbaaDesignPlayers = map[uint64]acbaaDesignPlayer{}
	}
	if reqName == "" {
		reqName = s.acbaaNames[owner].User
	}
	reqName = truncateUTF8(reqName, 0x40)
	for id, p := range s.acbaaDesignPlayers {
		if p.Owner == owner {
			if reqName != "" && p.Name != reqName {
				p.Name = reqName
				s.acbaaDesignPlayers[id] = p
				s.acbaaSaveLocked()
			}
			s.mu.Unlock()
			w.Header().Set("Content-Type", "application/x-msgpack")
			w.WriteHeader(200)
			_, _ = w.Write(msgpack.Ordered("id", p.ID))
			return
		}
	}
	id := acbaaRandomIDLocked(func(cand uint64) bool {
		_, exists := s.acbaaDesignPlayers[cand]
		return exists
	})
	s.acbaaDesignPlayers[id] = acbaaDesignPlayer{
		ID:           id,
		Owner:        owner,
		Name:         reqName,
		RegisteredAt: time.Now().Unix(),
	}
	for pid, p := range s.acbaaResortPlanners {
		if p.Owner == owner && p.DesignAuthorID == 0 {
			p.DesignAuthorID = id
			s.acbaaResortPlanners[pid] = p
		}
	}
	s.acbaaSaveLocked()
	s.mu.Unlock()
	log.Printf("[acbaa] design player created id=%s owner=%s", redact.Tag(id), redact.Tag(owner))
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("id", id))
}

func extractDesignMeta(rawMeta []byte) (title string, landName string, pro bool, designType string, lang string) {
	if len(rawMeta) == 0 {
		return "", "", false, "", ""
	}
	v, err := msgpack.Decode(rawMeta)
	if err != nil {
		return "", "", false, "", ""
	}
	m, ok := v.(map[string]any)
	if !ok {
		return "", "", false, "", ""
	}
	for _, k := range []string{"mMtDNm", "title", "name", "mTitle", "mName"} {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			title = truncateUTF8(strings.TrimSpace(s), 0x80)
			break
		}
	}
	for _, k := range []string{"mMtVNm", "land_name", "mLandName"} {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			landName = truncateUTF8(strings.TrimSpace(s), 0x29)
			break
		}
	}
	for _, k := range []string{"mMtPro", "pro", "is_pro", "mPro", "mIsPro"} {
		switch b := m[k].(type) {
		case bool:
			pro = b
		case int64:
			pro = b != 0
		case uint64:
			pro = b != 0
		}
		if _, exists := m[k]; exists {
			break
		}
	}
	for _, k := range []string{"mMtUse", "type", "design_type", "kind", "mType", "mKind"} {
		switch tv := m[k].(type) {
		case string:
			designType = strings.TrimSpace(tv)
		case int64:
			designType = strconv.FormatInt(tv, 10)
		case uint64:
			designType = strconv.FormatUint(tv, 10)
		}
		if designType != "" {
			break
		}
	}
	for _, k := range []string{"mMtLang", "lang", "language", "mLang", "mLanguage"} {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			lang = strings.TrimSpace(s)
			break
		}
	}
	return title, landName, pro, designType, lang
}

func (s *Service) acbaaPostDesign(w http.ResponseWriter, r *http.Request, body []byte) {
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
	rawBody, bodyOK := doc["body"].([]byte)
	rawMeta, metaOK := doc["meta"].([]byte)
	if !bodyOK || len(rawBody) == 0 || !metaOK {
		acbaaError(w, 400, "3000")
		return
	}
	netImg, _ := doc["net_image"].([]byte)
	previewImg, _ := doc["preview_image"].([]byte)

	s.mu.Lock()
	if s.acbaaDesignPlayers == nil {
		s.acbaaDesignPlayers = map[uint64]acbaaDesignPlayer{}
	}
	var player acbaaDesignPlayer
	for _, p := range s.acbaaDesignPlayers {
		if p.Owner == owner {
			player = p
			break
		}
	}
	if player.ID == 0 {
		player = acbaaDesignPlayer{
			ID:           acbaaRandomIDLocked(func(cand uint64) bool { _, ok := s.acbaaDesignPlayers[cand]; return ok }),
			Owner:        owner,
			Name:         truncateUTF8(s.acbaaNames[owner].User, 0x40),
			RegisteredAt: time.Now().Unix(),
		}
		s.acbaaDesignPlayers[player.ID] = player
	}
	if s.acbaaDesigns == nil {
		s.acbaaDesigns = map[uint64]acbaaDesign{}
	}
	id := acbaaRandomIDLocked(func(cand uint64) bool {
		_, exists := s.acbaaDesigns[cand]
		return exists
	})
	names := s.acbaaNames[owner]
	landID := s.acbaaUserLand[owner]
	s.mu.Unlock()

	prefix := fmt.Sprintf("design/%d/", id)
	if err := s.putBlob(prefix+"body", owner, rawBody); err != nil {
		log.Printf("[acbaa] design body store failed: %v", redact.Err(err))
		acbaaError(w, 500, "5000")
		return
	}
	if err := s.putBlob(prefix+"meta", owner, rawMeta); err != nil {
		s.deleteBlob(prefix + "body")
		log.Printf("[acbaa] design meta store failed: %v", redact.Err(err))
		acbaaError(w, 500, "5000")
		return
	}
	if len(netImg) > 0 {
		if err := s.putBlob(prefix+"net_image", owner, netImg); err != nil {
			log.Printf("[acbaa] design net_image store failed: %v", redact.Err(err))
			netImg = nil
		}
	}
	if len(previewImg) > 0 {
		if err := s.putBlob(prefix+"preview_image", owner, previewImg); err != nil {
			log.Printf("[acbaa] design preview_image store failed: %v", redact.Err(err))
			previewImg = nil
		}
	}

	title, metaLandName, pro, designType, lang := extractDesignMeta(rawMeta)
	if t, ok := doc["title"].(string); ok && strings.TrimSpace(t) != "" {
		title = truncateUTF8(strings.TrimSpace(t), 0x80)
	}
	if b, ok := doc["pro"].(bool); ok {
		pro = b
	}
	landName := truncateUTF8(names.Land, 0x29)
	if landName == "" {
		landName = metaLandName
	}
	now := time.Now().Unix()
	playerName := player.Name
	if playerName == "" {
		playerName = truncateUTF8(names.User, 0x40)
	}
	rec := acbaaDesign{
		ID:               id,
		DesignPlayerID:   player.ID,
		DesignPlayerName: playerName,
		Owner:            owner,
		LandID:           landID,
		LandName:         landName,
		LandDisplayID:    names.DisplayID,
		CreatedAt:        now,
		UpdatedAt:        now,
		Digest:           sha1Hex(rawBody),
		Title:            title,
		Pro:              pro,
		DesignType:       designType,
		Lang:             lang,
		HasNetImage:      len(netImg) > 0,
		HasPreviewImage:  len(previewImg) > 0,
	}

	s.mu.Lock()
	if s.acbaaDesigns == nil {
		s.acbaaDesigns = map[uint64]acbaaDesign{}
	}
	s.acbaaDesigns[id] = rec
	s.acbaaSaveLocked()
	s.mu.Unlock()

	log.Printf("[acbaa] design posted id=%s player=%s owner=%s body=%dB meta=%dB net=%dB prev=%dB",
		redact.Tag(id), redact.Tag(player.ID), redact.Tag(owner), len(rawBody), len(rawMeta), len(netImg), len(previewImg))
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("id", id))
}

func (s *Service) acbaaSearchDesigns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	offset, limit := parsePage(r, 20, 100)
	withBinaries := !strings.EqualFold(q.Get("with_binaries"), "false")

	var filterPlayerID, filterDesignID uint64
	var hasPlayerID, hasDesignID bool
	if v := strings.TrimSpace(q.Get("q[player_id]")); v != "" {
		if id, err := strconv.ParseUint(v, 10, 64); err == nil {
			filterPlayerID = id
			hasPlayerID = true
		} else {
			hasPlayerID = true
		}
	}
	if v := strings.TrimSpace(q.Get("q[design_id]")); v != "" {
		if id, err := strconv.ParseUint(v, 10, 64); err == nil {
			filterDesignID = id
			hasDesignID = true
		} else {
			hasDesignID = true
		}
	}
	filterPlayerIDs := map[uint64]bool{}
	for _, raw := range append(q["q[player_ids]"], q["q[player_ids][]"]...) {
		for _, part := range strings.Split(raw, ",") {
			if id, err := strconv.ParseUint(strings.TrimSpace(part), 10, 64); err == nil && id != 0 {
				filterPlayerIDs[id] = true
			}
		}
	}
	var filterPro *bool
	if v := strings.TrimSpace(q.Get("q[pro]")); v != "" {
		b := strings.EqualFold(v, "true") || v == "1"
		filterPro = &b
	}
	filterTitle := strings.ToLower(strings.TrimSpace(q.Get("q[title]")))
	if filterTitle == "" {
		filterTitle = strings.ToLower(strings.TrimSpace(q.Get("q[name]")))
	}
	filterType := strings.TrimSpace(q.Get("q[type]"))

	var matched []acbaaDesign
	s.mu.Lock()
	for _, d := range s.acbaaDesigns {
		if hasDesignID && d.ID != filterDesignID {
			continue
		}
		if hasPlayerID && d.DesignPlayerID != filterPlayerID {
			continue
		}
		if len(filterPlayerIDs) > 0 && !filterPlayerIDs[d.DesignPlayerID] {
			continue
		}
		if filterPro != nil && d.Pro != *filterPro {
			continue
		}
		if filterTitle != "" && !strings.Contains(strings.ToLower(d.Title), filterTitle) {
			continue
		}
		if filterType != "" && d.DesignType != "" && !strings.EqualFold(d.DesignType, filterType) {
			continue
		}
		matched = append(matched, d)
	}
	playerNames := make(map[uint64]string, len(s.acbaaDesignPlayers))
	for id, p := range s.acbaaDesignPlayers {
		if p.Name != "" {
			playerNames[id] = p.Name
		}
	}
	namesCopy := make(map[uint64]acbaaNames, len(matched))
	userLandCopy := make(map[uint64]uint64, len(matched))
	for _, d := range matched {
		if _, ok := namesCopy[d.Owner]; !ok {
			namesCopy[d.Owner] = s.acbaaNames[d.Owner]
			userLandCopy[d.Owner] = s.acbaaUserLand[d.Owner]
		}
	}
	s.mu.Unlock()

	sort.Slice(matched, func(i, j int) bool {
		if matched[i].UpdatedAt != matched[j].UpdatedAt {
			return matched[i].UpdatedAt > matched[j].UpdatedAt
		}
		return matched[i].ID > matched[j].ID
	})

	total := len(matched)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	page := matched[offset:end]

	base := acbaaResourceBase(r)
	headers := make([]any, 0, len(page))
	for _, d := range page {
		pName := playerNames[d.DesignPlayerID]
		if pName == "" {
			pName = d.DesignPlayerName
		}
		if pName == "" {
			pName = namesCopy[d.Owner].User
		}
		landID := d.LandID
		if landID == 0 {
			landID = userLandCopy[d.Owner]
		}
		if landID == 0 {
			landID = d.Owner
		}
		landName := d.LandName
		if landName == "" {
			landName = namesCopy[d.Owner].Land
		}
		displayID := d.LandDisplayID
		if displayID == 0 {
			displayID = namesCopy[d.Owner].DisplayID
		}
		createdAt := d.CreatedAt
		if createdAt == 0 {
			createdAt = 1
		}
		updatedAt := d.UpdatedAt
		if updatedAt == 0 {
			updatedAt = createdAt
		}
		hdr := map[string]any{
			"id":                 d.ID,
			"design_player_id":   d.DesignPlayerID,
			"design_player_name": truncateUTF8(pName, 0x40),
			"created_at":         createdAt,
			"updated_at":         updatedAt,
			"address": map[string]any{
				"user_id":    d.Owner,
				"id":         landID,
				"name":       truncateUTF8(landName, 0x29),
				"display_id": uint64(displayID),
				"in_app_id":  uint64(uint32(landID)),
			},
			"digest": d.Digest,
		}
		if withBinaries {
			hdr["meta"] = fmt.Sprintf("%s/resources/designs/%d/meta", base, d.ID)
			hdr["body"] = fmt.Sprintf("%s/resources/designs/%d/body", base, d.ID)
		}
		headers = append(headers, hdr)
	}

	// Log query keys (never raw values) to spot new ACNH filter params.
	var qKeys []string
	for k := range q {
		qKeys = append(qKeys, k)
	}
	sort.Strings(qKeys)
	log.Printf("[acbaa] designs search keys=%v offset=%d limit=%d total=%d count=%d bin=%v",
		qKeys, offset, limit, total, len(headers), withBinaries)

	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("total", total, "count", len(headers), "headers", headers))
}

func (s *Service) acbaaGetDesign(w http.ResponseWriter, r *http.Request) {
	id, ok := parseDesignPathID(r.URL.Path, 4)
	if !ok {
		acbaaError(w, 404, "3004")
		return
	}
	s.mu.Lock()
	_, exists := s.acbaaDesigns[id]
	s.mu.Unlock()
	if !exists {
		acbaaError(w, 404, "3005")
		return
	}
	rawBody, found, err := s.getBlob(fmt.Sprintf("design/%d/body", id))
	if err != nil {
		log.Printf("[acbaa] design body read failed: %v", redact.Err(err))
		acbaaError(w, 500, "5000")
		return
	}
	if !found {
		acbaaError(w, 404, "3005")
		return
	}
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("id", id, "body", rawBody))
}

func (s *Service) acbaaUpdateDesign(w http.ResponseWriter, r *http.Request, body []byte) {
	owner := s.acbaaCallerUID(r)
	if owner == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	id, ok := parseDesignPathID(r.URL.Path, 4)
	if !ok {
		acbaaError(w, 404, "3004")
		return
	}
	s.mu.Lock()
	d, exists := s.acbaaDesigns[id]
	s.mu.Unlock()
	if !exists {
		acbaaError(w, 404, "3005")
		return
	}
	if d.Owner != owner {
		acbaaError(w, 403, "4003")
		return
	}
	var rawMeta []byte
	var rawBody []byte
	if v, err := msgpack.Decode(body); err == nil {
		if doc, ok := v.(map[string]any); ok {
			if m, ok := doc["meta"].([]byte); ok {
				rawMeta = m
			}
			if b, ok := doc["body"].([]byte); ok && len(b) > 0 {
				rawBody = b
			}
		}
	}
	if len(rawMeta) == 0 && len(rawBody) == 0 && len(body) > 0 {
		rawMeta = body
	}
	if len(rawMeta) > 0 {
		if err := s.putBlob(fmt.Sprintf("design/%d/meta", id), owner, rawMeta); err != nil {
			acbaaError(w, 500, "5000")
			return
		}
		if title, landName, pro, designType, lang := extractDesignMeta(rawMeta); title != "" || landName != "" || designType != "" || lang != "" {
			if title != "" {
				d.Title = title
			}
			if landName != "" {
				d.LandName = landName
			}
			d.Pro = pro
			if designType != "" {
				d.DesignType = designType
			}
			if lang != "" {
				d.Lang = lang
			}
		}
	}
	if len(rawBody) > 0 {
		if err := s.putBlob(fmt.Sprintf("design/%d/body", id), owner, rawBody); err != nil {
			acbaaError(w, 500, "5000")
			return
		}
		d.Digest = sha1Hex(rawBody)
	}
	d.UpdatedAt = time.Now().Unix()
	s.mu.Lock()
	if cur, still := s.acbaaDesigns[id]; still && cur.Owner == owner {
		s.acbaaDesigns[id] = d
		s.acbaaSaveLocked()
	}
	s.mu.Unlock()
	w.WriteHeader(200)
}

func (s *Service) acbaaDeleteDesign(w http.ResponseWriter, r *http.Request) {
	owner := s.acbaaCallerUID(r)
	if owner == 0 {
		acbaaError(w, 401, "4001")
		return
	}
	id, ok := parseDesignPathID(r.URL.Path, 4)
	if !ok {
		acbaaError(w, 404, "3004")
		return
	}
	s.mu.Lock()
	d, exists := s.acbaaDesigns[id]
	if !exists {
		s.mu.Unlock()
		acbaaError(w, 404, "3005")
		return
	}
	if d.Owner != owner {
		s.mu.Unlock()
		acbaaError(w, 403, "4003")
		return
	}
	delete(s.acbaaDesigns, id)
	s.acbaaSaveLocked()
	s.mu.Unlock()

	prefix := fmt.Sprintf("design/%d/", id)
	for _, part := range []string{"body", "meta", "net_image", "preview_image"} {
		s.deleteBlob(prefix + part)
	}
	log.Printf("[acbaa] design deleted id=%s owner=%s", redact.Tag(id), redact.Tag(owner))
	w.WriteHeader(200)
}

func (s *Service) acbaaDesignFeedback(w http.ResponseWriter, r *http.Request, body []byte) {
	id, ok := parseDesignPathID(r.URL.Path, 5)
	if !ok {
		acbaaError(w, 404, "3004")
		return
	}
	s.mu.Lock()
	if d, exists := s.acbaaDesigns[id]; exists {
		d.DownloadCount++
		s.acbaaDesigns[id] = d
		s.acbaaSaveLocked()
	}
	s.mu.Unlock()
	w.WriteHeader(200)
}

func (s *Service) acbaaListLegacyDesigns(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/x-msgpack")
	w.WriteHeader(200)
	_, _ = w.Write(msgpack.Ordered("total", 0, "count", 0, "headers", []any{}))
}

func (s *Service) acbaaGetLegacyDesign(w http.ResponseWriter, r *http.Request) {
	acbaaError(w, 404, "3004")
}

func (s *Service) acbaaDeleteLegacyDesigns(w http.ResponseWriter, r *http.Request, body []byte) {
	w.WriteHeader(200)
}

func parseDesignPathID(p string, wantSegs int) (uint64, bool) {
	seg := strings.Split(strings.Trim(p, "/"), "/")
	if len(seg) != wantSegs {
		return 0, false
	}
	id, err := strconv.ParseUint(seg[3], 10, 64)
	if err != nil || id == 0 {
		return 0, false
	}
	return id, true
}
