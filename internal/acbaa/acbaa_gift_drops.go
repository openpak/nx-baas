package acbaa

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"log"
	"nx-baas/internal/identity"
	"nx-baas/internal/msgpack"
	"nx-baas/redact"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DefaultOfficialSwitchUID is PakkaOfficial's canonical Switch NSA ID
// (hex 50616b6b61000001 = decimal 5792028704708231169).
const DefaultOfficialSwitchUID uint64 = 0x50616b6b61000001

// Gift drop delivery channels supported by ACNH 3.0.3.
const (
	GiftChannelMessageCards = "message_cards"
	GiftChannelRewards      = "rewards"
)

// ACNH 3.0.3 wire constants verified against main303.elf.
const (
	acnhNoItemID      uint16 = 0xfffe
	acnhPostcardVer   uint32 = 4    // FUN_01ce4850: (mMtVer & 0xff) == 4 && mMtVer <= 0x2ff
	acnhRewardVer     uint32 = 1    // _INIT_5367: mMtVer
	acnhRewardMaxBody int    = 1024 // FUN_006a4f20: body <= 0x400 bytes
	acnhMaxNameBytes  int    = 30   // FUN_01ce6c20 / FUN_01ce70bc: 0x1f buffer incl. NUL
	acnhMaxHeaderByte int    = 144  // FUN_01cf05ec: 0x91 buffer incl. NUL
	acnhMaxBodyBytes  int    = 720  // FUN_01cf0ab4: 0x2d1 buffer incl. NUL
	acnhMaxFooterByte int    = 144  // FUN_01cf0f80: 0x91 buffer incl. NUL
	acnhMaxLangBytes  int    = 7    // FUN_01ce80f4: 8 buffer incl. NUL
	acnhDefaultVId    uint32 = 0x50616b6b
	acnhDefaultPId    uint32 = 1
)

// acbaaReward is an official/NookLink gift waiting in /api/v1/rewards for a
// specific ACNH user. Body is raw uncompressed MessagePack (<= 1024 bytes).
type acbaaReward struct {
	ID        uint64 `json:"id"`
	To        uint64 `json:"to"`
	EventID   string `json:"event_id,omitempty"`
	CreatedAt int64  `json:"created_at"`
	Body      []byte `json:"body"`
}

// acbaaGiftDrop records an idempotent server-issued gift drop keyed by EventID.
type acbaaGiftDrop struct {
	EventID         string            `json:"event_id"`
	Channel         string            `json:"channel"`
	SenderUID       uint64            `json:"sender_uid"`
	SenderName      string            `json:"sender_name,omitempty"`
	ItemID          uint16            `json:"item_id,omitempty"`
	RemakeID        int16             `json:"remake_id,omitempty"`
	CreatedAt       int64             `json:"created_at"`
	UpdatedAt       int64             `json:"updated_at"`
	Delivered       map[uint64]uint64 `json:"delivered,omitempty"`
	SkippedOptOut   int               `json:"skipped_opt_out,omitempty"`
	SkippedExisting int               `json:"skipped_existing,omitempty"`
}

// GiftDropRequest is the internal API payload accepted by POST /internal/acbaa/gift-drops.
type GiftDropRequest struct {
	EventID       string   `json:"event_id"`
	Channel       string   `json:"channel,omitempty"`
	DryRun        bool     `json:"dry_run,omitempty"`
	SenderUID     uint64   `json:"sender_uid,omitempty"`
	SenderName    string   `json:"sender_name,omitempty"`
	IslandName    string   `json:"island_name,omitempty"`
	Lang          string   `json:"lang,omitempty"`
	Header        string   `json:"header,omitempty"`
	Body          string   `json:"body,omitempty"`
	Footer        string   `json:"footer,omitempty"`
	StationeryID  uint16   `json:"stationery_id,omitempty"`
	ItemID        uint16   `json:"item_id,omitempty"`
	RemakeID      *int16   `json:"remake_id,omitempty"`
	ItemFreeParam uint32   `json:"item_free_param,omitempty"`
	MessageLabel  string   `json:"message_label,omitempty"`
	Targets       []uint64 `json:"targets,omitempty"`
	TargetMode    string   `json:"target_mode,omitempty"` // "explicit" or "all_active"
}

// GiftDropResult summarizes a dry-run or live gift drop execution.
type GiftDropResult struct {
	EventID               string `json:"event_id"`
	Channel               string `json:"channel"`
	DryRun                bool   `json:"dry_run"`
	SenderUID             uint64 `json:"sender_uid"`
	ItemID                uint16 `json:"item_id,omitempty"`
	CandidateCount        int    `json:"candidate_count"`
	EligibleCount         int    `json:"eligible_count"`
	DeliveredCount        int    `json:"delivered_count"`
	TotalDeliveredCount   int    `json:"total_delivered_count"`
	AlreadyDeliveredCount int    `json:"already_delivered_count"`
	SkippedOptOutCount    int    `json:"skipped_opt_out_count"`
	FailedCount           int    `json:"failed_count,omitempty"`
	PayloadBytes          int    `json:"payload_bytes"`
	Digest                string `json:"digest,omitempty"`
}

// GiftDropStatusView is returned by GET /internal/acbaa/gift-drops/{event_id}.
type GiftDropStatusView struct {
	EventID         string `json:"event_id"`
	Channel         string `json:"channel"`
	SenderUID       uint64 `json:"sender_uid"`
	SenderName      string `json:"sender_name,omitempty"`
	ItemID          uint16 `json:"item_id,omitempty"`
	RemakeID        int16  `json:"remake_id,omitempty"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
	DeliveredCount  int    `json:"delivered_count"`
	SkippedOptOut   int    `json:"skipped_opt_out"`
	SkippedExisting int    `json:"skipped_existing"`
}

// PostcardParams configures an ACNH 3.0.3 friend postcard payload.
type PostcardParams struct {
	SenderUID     uint64
	SenderName    string
	IslandName    string
	Lang          string
	Header        string
	Body          string
	Footer        string
	StationeryID  uint16
	ItemID        uint16 // 0 or 0xfffe means no attached present
	ItemFreeParam uint32
	SentAt        time.Time
}

// EncodeRewardBody builds the raw uncompressed MessagePack body for an ACNH
// 3.0.3 /api/v1/rewards entry (6-key schema from _INIT_5367).
func EncodeRewardBody(itemID uint16, remakeID int16, sender, messageLabel string, sentAt time.Time) ([]byte, error) {
	if itemID == 0 || itemID == acnhNoItemID {
		return nil, errors.New("rewards channel requires a non-empty item_id")
	}
	if sender == "" {
		sender = "Pakka"
	}
	if len(sender) > 127 {
		return nil, fmt.Errorf("sender exceeds 127 bytes (%d)", len(sender))
	}
	if messageLabel == "" {
		messageLabel = "MAIL_SP_Blanco"
	}
	if len(messageLabel) > 127 {
		return nil, fmt.Errorf("message_label exceeds 127 bytes (%d)", len(messageLabel))
	}
	if sentAt.IsZero() {
		sentAt = time.Now().UTC()
	}
	sendTimeStr := sentAt.UTC().Format(time.RFC3339)
	body := msgpack.Ordered(
		"mMtSendTime", sendTimeStr,
		"mMtVer", int(acnhRewardVer),
		"mMtSender", sender,
		"mMtMessageLabel", messageLabel,
		"mMtUniqueId", int(itemID),
		"mMtRemakeId", int(remakeID),
	)
	if len(body) == 0 || len(body) > acnhRewardMaxBody {
		return nil, fmt.Errorf("encoded reward body length %d out of range 1..%d", len(body), acnhRewardMaxBody)
	}
	return body, nil
}

// EncodePostcardPayload builds the uncompressed meta MessagePack map, the
// zlib-compressed body MessagePack map, and the 40-char lowercase SHA-1 hex
// digest for an ACNH 3.0.3 /api/v1/message_cards postcard from PakkaOfficial.
func EncodePostcardPayload(p PostcardParams) (meta []byte, compressedBody []byte, digest string, err error) {
	if p.SenderUID == 0 {
		p.SenderUID = DefaultOfficialSwitchUID
	}
	if p.SenderName == "" {
		p.SenderName = "Pakka"
	}
	if p.IslandName == "" {
		p.IslandName = "Pakka"
	}
	if p.Lang == "" {
		p.Lang = "USen"
	}
	if p.Header == "" {
		p.Header = "Hello from Pakka!"
	}
	if p.Body == "" {
		return nil, nil, "", errors.New("message_cards channel requires a non-empty body")
	}
	if p.Footer == "" {
		p.Footer = "From Pakka"
	}
	if len(p.SenderName) > acnhMaxNameBytes {
		return nil, nil, "", fmt.Errorf("sender_name exceeds %d UTF-8 bytes (%d)", acnhMaxNameBytes, len(p.SenderName))
	}
	if len(p.IslandName) > acnhMaxNameBytes {
		return nil, nil, "", fmt.Errorf("island_name exceeds %d UTF-8 bytes (%d)", acnhMaxNameBytes, len(p.IslandName))
	}
	if len(p.Lang) > acnhMaxLangBytes {
		return nil, nil, "", fmt.Errorf("lang exceeds %d bytes (%d)", acnhMaxLangBytes, len(p.Lang))
	}
	if len(p.Header) > acnhMaxHeaderByte {
		return nil, nil, "", fmt.Errorf("header exceeds %d UTF-8 bytes (%d)", acnhMaxHeaderByte, len(p.Header))
	}
	if len(p.Body) > acnhMaxBodyBytes {
		return nil, nil, "", fmt.Errorf("body exceeds %d UTF-8 bytes (%d)", acnhMaxBodyBytes, len(p.Body))
	}
	if len(p.Footer) > acnhMaxFooterByte {
		return nil, nil, "", fmt.Errorf("footer exceeds %d UTF-8 bytes (%d)", acnhMaxFooterByte, len(p.Footer))
	}
	if p.SentAt.IsZero() {
		p.SentAt = time.Now().UTC()
	}
	sentUTC := p.SentAt.UTC()

	hasItem := p.ItemID != 0 && p.ItemID != acnhNoItemID
	wireItemID := acnhNoItemID
	if hasItem {
		wireItemID = p.ItemID
	}

	// Exact 10-key mMeta schema matching _INIT_5362 and FUN_01ce4850.
	meta = msgpack.Ordered(
		"mMtVer", int(acnhPostcardVer),
		"mAppReleaseVersion", 0,
		"mMtVNm", p.IslandName,
		"mMtPNm", p.SenderName,
		"mMtPGn", 0,
		"mMtItm", hasItem,
		"mMtNsaId", p.SenderUID,
		"mMtLang", p.Lang,
		"mMtDeliId", nil,
		"mMtDeliLang", "",
	)

	itemMap := msgpack.Ordered(
		"mId", int(wireItemID),
		"mSysParam", 0,
		"mAddParam", 0,
		"mFreeParam", int64(p.ItemFreeParam),
	)
	dateMap := msgpack.Ordered(
		"mYear", sentUTC.Year(),
		"mMonth", int(sentUTC.Month()),
		"mDay", sentUTC.Day(),
	)
	fromPMap := msgpack.Ordered(
		"mVId", int64(acnhDefaultVId),
		"mVRuby", 0,
		"mPId", int64(acnhDefaultPId),
	)
	commonMap := msgpack.Ordered(
		"mMelodyId", 0,
		"mItem", msgpack.Raw(itemMap),
		"mSendDate", msgpack.Raw(dateMap),
		"mDesignId", int(p.StationeryID),
		"mFromP", msgpack.Raw(fromPMap),
		"mFromN", nil,
	)
	textMap := msgpack.Ordered(
		"mHeader", p.Header,
		"mBody", p.Body,
		"mFooter", p.Footer,
		"mInsertHeaderP", nil,
		"mInsertGender", nil,
	)
	rawBody := msgpack.Ordered(
		"mMeta", msgpack.Raw(meta),
		"mCommon", msgpack.Raw(commonMap),
		"mText", msgpack.Raw(textMap),
	)

	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err = zw.Write(rawBody); err != nil {
		_ = zw.Close()
		return nil, nil, "", fmt.Errorf("zlib compress postcard body: %w", err)
	}
	if err = zw.Close(); err != nil {
		return nil, nil, "", fmt.Errorf("zlib close postcard body: %w", err)
	}
	compressedBody = buf.Bytes()
	digest = sha1Hex(compressedBody)
	return meta, compressedBody, digest, nil
}

// DeliverGiftDrop validates, optionally dry-runs, and delivers an idempotent
// official ACNH gift drop (postcard via message_cards or item via rewards) to
// explicit targets or all active ACNH players, honoring per-account
// opt_out_official_gifts preferences in the account core.
func (s *Service) DeliverGiftDrop(ctx context.Context, req GiftDropRequest) (GiftDropResult, error) {
	req.EventID = strings.TrimSpace(req.EventID)
	if req.EventID == "" {
		return GiftDropResult{}, errors.New("event_id is required")
	}
	channel := strings.ToLower(strings.TrimSpace(req.Channel))
	if channel == "" {
		channel = GiftChannelMessageCards
	}
	if channel != GiftChannelMessageCards && channel != GiftChannelRewards {
		return GiftDropResult{}, fmt.Errorf("unsupported channel %q (want %q or %q)", channel, GiftChannelMessageCards, GiftChannelRewards)
	}
	senderUID := req.SenderUID
	if senderUID == 0 {
		senderUID = DefaultOfficialSwitchUID
	}
	remakeID := int16(-1)
	if req.RemakeID != nil {
		remakeID = *req.RemakeID
	}
	now := time.Now().UTC()

	var (
		metaBytes      []byte
		compressedBody []byte
		digest         string
		rewardBody     []byte
		payloadBytes   int
		err            error
	)
	switch channel {
	case GiftChannelMessageCards:
		metaBytes, compressedBody, digest, err = EncodePostcardPayload(PostcardParams{
			SenderUID:     senderUID,
			SenderName:    req.SenderName,
			IslandName:    req.IslandName,
			Lang:          req.Lang,
			Header:        req.Header,
			Body:          req.Body,
			Footer:        req.Footer,
			StationeryID:  req.StationeryID,
			ItemID:        req.ItemID,
			ItemFreeParam: req.ItemFreeParam,
			SentAt:        now,
		})
		if err != nil {
			return GiftDropResult{}, err
		}
		payloadBytes = len(compressedBody)
	case GiftChannelRewards:
		rewardBody, err = EncodeRewardBody(req.ItemID, remakeID, req.SenderName, req.MessageLabel, now)
		if err != nil {
			return GiftDropResult{}, err
		}
		payloadBytes = len(rewardBody)
	}

	candidates, existingDelivered, err := s.resolveGiftCandidates(req, senderUID)
	if err != nil {
		return GiftDropResult{}, err
	}

	var prefsChecker identity.OfficialPreferencesChecker
	if s.Core != nil && s.Core.Acct != nil {
		prefsChecker, _ = s.Core.Acct.(identity.OfficialPreferencesChecker)
	}

	eligible := make([]uint64, 0, len(candidates))
	alreadyDelivered := 0
	skippedOptOut := 0
	for _, uid := range candidates {
		if existingDelivered[uid] != 0 {
			alreadyDelivered++
			continue
		}
		if prefsChecker != nil {
			optOut, err := prefsChecker.OptOutOfficialGifts(ctx, uid)
			if err != nil {
				log.Printf("[acbaa] gift-drop %s: prefs check failed for %s: %v", req.EventID, redact.Tag(uid), redact.Err(err))
			} else if optOut {
				skippedOptOut++
				continue
			}
		}
		eligible = append(eligible, uid)
	}

	res := GiftDropResult{
		EventID:               req.EventID,
		Channel:               channel,
		DryRun:                req.DryRun,
		SenderUID:             senderUID,
		ItemID:                req.ItemID,
		CandidateCount:        len(candidates),
		EligibleCount:         len(eligible),
		TotalDeliveredCount:   len(existingDelivered),
		AlreadyDeliveredCount: alreadyDelivered,
		SkippedOptOutCount:    skippedOptOut,
		PayloadBytes:          payloadBytes,
		Digest:                digest,
	}
	if req.DryRun {
		return res, nil
	}

	// Deliver to each eligible recipient.
	deliveredNow := make(map[uint64]uint64, len(eligible))
	failed := 0
	sentUnix := now.Unix()

	switch channel {
	case GiftChannelMessageCards:
		for _, uid := range eligible {
			s.mu.Lock()
			if s.acbaaMessageCards == nil {
				s.acbaaMessageCards = map[uint64]acbaaMessageCard{}
			}
			// Re-check under lock in case of concurrent retry.
			if rec, ok := s.acbaaGiftDrops[req.EventID]; ok && rec.Delivered[uid] != 0 {
				s.mu.Unlock()
				res.AlreadyDeliveredCount++
				continue
			}
			id := acbaaRandomIDLocked(func(cand uint64) bool {
				_, exists := s.acbaaMessageCards[cand]
				return exists
			})
			// Reserve slot before blob write.
			s.acbaaMessageCards[id] = acbaaMessageCard{}
			s.mu.Unlock()

			if err := s.putBlob("msg/"+strconv.FormatUint(id, 10), uid, compressedBody); err != nil {
				log.Printf("[acbaa] gift-drop %s: blob write failed for %s: %v", req.EventID, redact.Tag(uid), redact.Err(err))
				s.mu.Lock()
				delete(s.acbaaMessageCards, id)
				s.mu.Unlock()
				failed++
				continue
			}
			s.mu.Lock()
			s.acbaaMessageCards[id] = acbaaMessageCard{
				ID:     id,
				From:   senderUID,
				To:     uid,
				SentAt: sentUnix,
				Digest: digest,
				Meta:   bytes.Clone(metaBytes),
			}
			deliveredNow[uid] = id
			s.mu.Unlock()
		}
	case GiftChannelRewards:
		s.mu.Lock()
		if s.acbaaRewardItems == nil {
			s.acbaaRewardItems = map[uint64]acbaaReward{}
		}
		for _, uid := range eligible {
			if rec, ok := s.acbaaGiftDrops[req.EventID]; ok && rec.Delivered[uid] != 0 {
				res.AlreadyDeliveredCount++
				continue
			}
			id := acbaaRandomIDLocked(func(cand uint64) bool {
				_, exists := s.acbaaRewardItems[cand]
				return exists
			})
			s.acbaaRewardItems[id] = acbaaReward{
				ID:        id,
				To:        uid,
				EventID:   req.EventID,
				CreatedAt: sentUnix,
				Body:      bytes.Clone(rewardBody),
			}
			deliveredNow[uid] = id
		}
		s.mu.Unlock()
	}

	s.mu.Lock()
	if s.acbaaGiftDrops == nil {
		s.acbaaGiftDrops = map[string]acbaaGiftDrop{}
	}
	rec, existed := s.acbaaGiftDrops[req.EventID]
	if !existed {
		rec = acbaaGiftDrop{
			EventID:    req.EventID,
			Channel:    channel,
			SenderUID:  senderUID,
			SenderName: req.SenderName,
			ItemID:     req.ItemID,
			RemakeID:   remakeID,
			CreatedAt:  sentUnix,
			Delivered:  map[uint64]uint64{},
		}
	}
	if rec.Delivered == nil {
		rec.Delivered = map[uint64]uint64{}
	}
	for uid, id := range deliveredNow {
		rec.Delivered[uid] = id
	}
	rec.UpdatedAt = sentUnix
	rec.SkippedOptOut = skippedOptOut
	rec.SkippedExisting = res.AlreadyDeliveredCount
	s.acbaaGiftDrops[req.EventID] = rec
	totalDelivered := len(rec.Delivered)
	s.acbaaSaveLocked()
	s.mu.Unlock()

	res.DeliveredCount = len(deliveredNow)
	res.TotalDeliveredCount = totalDelivered
	res.FailedCount = failed
	log.Printf("[acbaa] gift-drop event=%s channel=%s delivered=%d total=%d skipped_opt_out=%d already=%d failed=%d",
		req.EventID, channel, res.DeliveredCount, res.TotalDeliveredCount, res.SkippedOptOutCount, res.AlreadyDeliveredCount, res.FailedCount)
	return res, nil
}

// GiftDropStatus returns the persisted summary for a recorded gift drop event.
func (s *Service) GiftDropStatus(eventID string) (GiftDropStatusView, bool) {
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return GiftDropStatusView{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.acbaaGiftDrops[eventID]
	if !ok {
		return GiftDropStatusView{}, false
	}
	return GiftDropStatusView{
		EventID:         rec.EventID,
		Channel:         rec.Channel,
		SenderUID:       rec.SenderUID,
		SenderName:      rec.SenderName,
		ItemID:          rec.ItemID,
		RemakeID:        rec.RemakeID,
		CreatedAt:       rec.CreatedAt,
		UpdatedAt:       rec.UpdatedAt,
		DeliveredCount:  len(rec.Delivered),
		SkippedOptOut:   rec.SkippedOptOut,
		SkippedExisting: rec.SkippedExisting,
	}, true
}

func (s *Service) resolveGiftCandidates(req GiftDropRequest, senderUID uint64) ([]uint64, map[uint64]uint64, error) {
	mode := strings.ToLower(strings.TrimSpace(req.TargetMode))
	if mode == "" {
		if len(req.Targets) > 0 {
			mode = "explicit"
		} else {
			mode = "all_active"
		}
	}
	if mode != "explicit" && mode != "all_active" {
		return nil, nil, fmt.Errorf("unsupported target_mode %q (want \"explicit\" or \"all_active\")", mode)
	}
	if mode == "explicit" && len(req.Targets) == 0 {
		return nil, nil, errors.New("explicit target_mode requires at least one target uid")
	}

	seen := map[uint64]bool{}
	existing := map[uint64]uint64{}

	s.mu.Lock()
	if rec, ok := s.acbaaGiftDrops[req.EventID]; ok {
		for uid, id := range rec.Delivered {
			existing[uid] = id
		}
	}
	addUID := func(raw uint64) {
		if raw == 0 {
			return
		}
		uid := s.acbaaResolveUIDLocked(raw)
		if uid == 0 || uid == senderUID {
			return
		}
		seen[uid] = true
	}
	if mode == "explicit" {
		for _, raw := range req.Targets {
			addUID(raw)
		}
	} else {
		for uid := range s.acbaaProfiles {
			addUID(uid)
		}
		for uid := range s.acbaaNames {
			addUID(uid)
		}
		for uid := range s.acbaaResources {
			addUID(uid)
		}
		for uid := range s.acbaaUserLand {
			addUID(uid)
		}
		for _, d := range s.acbaaDreamLands {
			addUID(d.Owner)
		}
		for _, r := range s.acbaaResorts {
			addUID(r.Owner)
		}
		for _, d := range s.acbaaDesigns {
			addUID(d.Owner)
		}
	}
	s.mu.Unlock()

	out := make([]uint64, 0, len(seen))
	for uid := range seen {
		out = append(out, uid)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, existing, nil
}

func (s *Service) acbaaResolveUIDLocked(uid uint64) uint64 {
	if s.acbaaUIDMap == nil {
		return uid
	}
	for i := 0; i < 4; i++ {
		next, ok := s.acbaaUIDMap[uid]
		if !ok || next == 0 || next == uid {
			break
		}
		uid = next
	}
	return uid
}
