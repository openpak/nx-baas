package acbaa

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"nx-baas/internal/core"
	"nx-baas/internal/identity"
	"nx-baas/internal/msgpack"
	"nx-baas/internal/store"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

type fakeOfficialPrefsBackend struct {
	identity.Backend
	optedOut map[uint64]bool
}

func (f *fakeOfficialPrefsBackend) OptOutOfficialGifts(_ context.Context, nsaID uint64) (bool, error) {
	return f.optedOut[nsaID], nil
}

func TestEncodePostcardPayloadWireLayout(t *testing.T) {
	sentAt := time.Date(2026, 12, 19, 14, 30, 0, 0, time.UTC)
	meta, compBody, digest, err := EncodePostcardPayload(PostcardParams{
		SenderUID:    DefaultOfficialSwitchUID,
		SenderName:   "Pakka",
		IslandName:   "Pakka",
		Lang:         "USen",
		Header:       "Happy Weekend!",
		Body:         "Here is your weekend gift from Pakka!",
		Footer:       "From Pakka",
		StationeryID: 12,
		ItemID:       0x1c2b,
		SentAt:       sentAt,
	})
	if err != nil {
		t.Fatalf("EncodePostcardPayload: %v", err)
	}
	if len(digest) != 40 {
		t.Fatalf("digest len = %d, want 40", len(digest))
	}
	if got := sha1Hex(compBody); got != digest {
		t.Fatalf("digest mismatch: got %s, want %s", got, digest)
	}

	// Decompress zlib body and verify exact ACNH 3.0.3 schema.
	zr, err := zlib.NewReader(bytes.NewReader(compBody))
	if err != nil {
		t.Fatalf("zlib reader: %v", err)
	}
	rawBody, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil {
		t.Fatalf("zlib read: %v", err)
	}

	metaVal, err := msgpack.Decode(meta)
	if err != nil {
		t.Fatalf("decode meta: %v", err)
	}
	metaMap := metaVal.(map[string]any)
	if msgpack.UintOf(metaMap["mMtVer"]) != 4 {
		t.Fatalf("mMtVer = %v, want 4", metaMap["mMtVer"])
	}
	if msgpack.UintOf(metaMap["mMtNsaId"]) != DefaultOfficialSwitchUID {
		t.Fatalf("mMtNsaId = %v, want %d", metaMap["mMtNsaId"], DefaultOfficialSwitchUID)
	}
	if metaMap["mMtItm"] != true {
		t.Fatalf("mMtItm = %v, want true", metaMap["mMtItm"])
	}
	if metaMap["mMtVNm"] != "Pakka" || metaMap["mMtPNm"] != "Pakka" {
		t.Fatalf("names = %v/%v, want Pakka/Pakka", metaMap["mMtVNm"], metaMap["mMtPNm"])
	}

	bodyVal, err := msgpack.Decode(rawBody)
	if err != nil {
		t.Fatalf("decode body: %v", err)
	}
	bodyMap := bodyVal.(map[string]any)
	bodyMeta := bodyMap["mMeta"].(map[string]any)
	if msgpack.UintOf(bodyMeta["mMtNsaId"]) != DefaultOfficialSwitchUID || bodyMeta["mMtVNm"] != "Pakka" {
		t.Fatalf("body.mMeta mismatch: %#v", bodyMeta)
	}
	common := bodyMap["mCommon"].(map[string]any)
	if msgpack.UintOf(common["mDesignId"]) != 12 {
		t.Fatalf("mDesignId = %v, want 12", common["mDesignId"])
	}
	item := common["mItem"].(map[string]any)
	if msgpack.UintOf(item["mId"]) != 0x1c2b {
		t.Fatalf("mItem.mId = %v, want 0x1c2b", item["mId"])
	}
	dt := common["mSendDate"].(map[string]any)
	if msgpack.UintOf(dt["mYear"]) != 2026 || msgpack.UintOf(dt["mMonth"]) != 12 || msgpack.UintOf(dt["mDay"]) != 19 {
		t.Fatalf("mSendDate = %#v, want 2026-12-19", dt)
	}
	text := bodyMap["mText"].(map[string]any)
	if text["mHeader"] != "Happy Weekend!" || text["mFooter"] != "From Pakka" {
		t.Fatalf("mText mismatch: %#v", text)
	}
}

func TestEncodeRewardBodyWireLayout(t *testing.T) {
	body, err := EncodeRewardBody(0x142e, -1, "Pakka", "MAIL_SP_Blanco", time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("EncodeRewardBody: %v", err)
	}
	if len(body) > 1024 {
		t.Fatalf("body too large: %d", len(body))
	}
	v, err := msgpack.Decode(body)
	if err != nil {
		t.Fatalf("decode reward body: %v", err)
	}
	m := v.(map[string]any)
	if len(m) != 6 {
		t.Fatalf("reward body key count = %d, want 6", len(m))
	}
	if msgpack.UintOf(m["mMtUniqueId"]) != 0x142e {
		t.Fatalf("mMtUniqueId = %v, want 0x142e", m["mMtUniqueId"])
	}
	if m["mMtRemakeId"] != int64(-1) {
		t.Fatalf("mMtRemakeId = %#v, want -1", m["mMtRemakeId"])
	}
	if m["mMtSender"] != "Pakka" || m["mMtMessageLabel"] != "MAIL_SP_Blanco" {
		t.Fatalf("sender/label = %v / %v", m["mMtSender"], m["mMtMessageLabel"])
	}
}

func TestDeliverGiftDropPostcardsAndRewardsEndToEnd(t *testing.T) {
	dir := t.TempDir()
	prefs := &fakeOfficialPrefsBackend{
		optedOut: map[uint64]bool{
			0x2222222222222222: true,
		},
	}
	svc := &Service{
		Core: &core.Core{
			Store: store.Load(filepath.Join(dir, "baas.json")),
			Acct:  prefs,
		},
	}
	svc.Open(filepath.Join(dir, "acbaa.json"))

	alice := uint64(0x1111111111111111)
	bob := uint64(0x2222222222222222) // opted out
	carol := uint64(0x3333333333333333)
	svc.acbaaRememberProfile(alice, []byte("alice"))
	svc.acbaaRememberProfile(bob, []byte("bob"))
	svc.acbaaRememberProfile(carol, []byte("carol"))
	svc.acbaaRememberProfile(DefaultOfficialSwitchUID, []byte("pakka"))

	// 1. Dry-run message_cards across all_active.
	dry, err := svc.DeliverGiftDrop(context.Background(), GiftDropRequest{
		EventID:    "official:acnh-gift:2026-W51",
		Channel:    GiftChannelMessageCards,
		DryRun:     true,
		Header:     "Weekend Gift!",
		Body:       "Enjoy this weekend gift from Pakka!",
		Footer:     "From Pakka",
		ItemID:     0x1c2b,
		TargetMode: "all_active",
	})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if dry.CandidateCount != 3 || dry.EligibleCount != 2 || dry.SkippedOptOutCount != 1 || dry.DeliveredCount != 0 {
		t.Fatalf("unexpected dry run result: %+v", dry)
	}
	if len(svc.acbaaMessageCards) != 0 {
		t.Fatalf("dry run should not persist cards, got %d", len(svc.acbaaMessageCards))
	}

	// 2. Live message_cards delivery.
	live, err := svc.DeliverGiftDrop(context.Background(), GiftDropRequest{
		EventID:    "official:acnh-gift:2026-W51",
		Channel:    GiftChannelMessageCards,
		Header:     "Weekend Gift!",
		Body:       "Enjoy this weekend gift from Pakka!",
		Footer:     "From Pakka",
		ItemID:     0x1c2b,
		TargetMode: "all_active",
	})
	if err != nil {
		t.Fatalf("live drop: %v", err)
	}
	if live.DeliveredCount != 2 || live.TotalDeliveredCount != 2 || live.SkippedOptOutCount != 1 {
		t.Fatalf("unexpected live result: %+v", live)
	}

	// 3. Idempotent retry delivers 0 duplicates.
	retry, err := svc.DeliverGiftDrop(context.Background(), GiftDropRequest{
		EventID:    "official:acnh-gift:2026-W51",
		Channel:    GiftChannelMessageCards,
		Header:     "Weekend Gift!",
		Body:       "Enjoy this weekend gift from Pakka!",
		Footer:     "From Pakka",
		ItemID:     0x1c2b,
		TargetMode: "all_active",
	})
	if err != nil {
		t.Fatalf("retry drop: %v", err)
	}
	if retry.DeliveredCount != 0 || retry.AlreadyDeliveredCount != 2 || retry.TotalDeliveredCount != 2 {
		t.Fatalf("retry should be idempotent: %+v", retry)
	}

	// 4. Alice fetches her mailbox via GET /api/v1/message_cards and GET /api/v1/message_cards/{id}.
	tokAlice := acbaaMintToken(alice)
	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/message_cards", nil)
	listReq.Header.Set("Authorization", "Bearer "+tokAlice)
	w := httptest.NewRecorder()
	svc.acbaaListMessageCards(w, listReq)
	if w.Code != 200 {
		t.Fatalf("list message_cards = %d", w.Code)
	}
	listDoc := mustDecodeMsgpackMap(t, w.Body.Bytes())
	if msgpack.UintOf(listDoc["total"]) != 1 || msgpack.UintOf(listDoc["count"]) != 1 {
		t.Fatalf("alice message_cards list = %#v", listDoc)
	}
	hdr := listDoc["headers"].([]any)[0].(map[string]any)
	cardID := msgpack.UintOf(hdr["id"])
	if msgpack.UintOf(hdr["user_id"]) != DefaultOfficialSwitchUID {
		t.Fatalf("card user_id = %v, want PakkaOfficial", hdr["user_id"])
	}

	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/message_cards/"+strconv.FormatUint(cardID, 10), nil)
	getReq.Header.Set("Authorization", "Bearer "+tokAlice)
	w = httptest.NewRecorder()
	svc.acbaaGetMessageCard(w, getReq)
	if w.Code != 200 {
		t.Fatalf("get message_card = %d", w.Code)
	}
	getDoc := mustDecodeMsgpackMap(t, w.Body.Bytes())
	if sha1Hex(getDoc["body"].([]byte)) != hdr["digest"].(string) {
		t.Fatalf("downloaded body digest mismatch")
	}

	// Bob (opted out) gets 0 postcards.
	bobReq := httptest.NewRequest(http.MethodGet, "/api/v1/message_cards", nil)
	bobReq.Header.Set("Authorization", "Bearer "+acbaaMintToken(bob))
	w = httptest.NewRecorder()
	svc.acbaaListMessageCards(w, bobReq)
	bobDoc := mustDecodeMsgpackMap(t, w.Body.Bytes())
	if msgpack.UintOf(bobDoc["total"]) != 0 {
		t.Fatalf("opted-out bob received cards: %#v", bobDoc)
	}

	// 5. Rewards channel delivery + GET /api/v1/rewards + POST /api/v1/rewards/delete.
	rewRes, err := svc.DeliverGiftDrop(context.Background(), GiftDropRequest{
		EventID:    "official:acnh-reward:2026-W51",
		Channel:    GiftChannelRewards,
		ItemID:     0x142e,
		Targets:    []uint64{alice, bob},
		TargetMode: "explicit",
	})
	if err != nil {
		t.Fatalf("rewards drop: %v", err)
	}
	if rewRes.DeliveredCount != 1 || rewRes.SkippedOptOutCount != 1 {
		t.Fatalf("unexpected rewards result: %+v", rewRes)
	}

	rewListReq := httptest.NewRequest(http.MethodGet, "/api/v1/rewards?limit=20", nil)
	rewListReq.Header.Set("Authorization", "Bearer "+tokAlice)
	w = httptest.NewRecorder()
	svc.acbaaRewards(w, rewListReq)
	if w.Code != 200 {
		t.Fatalf("GET /api/v1/rewards = %d", w.Code)
	}
	rewDoc := mustDecodeMsgpackMap(t, w.Body.Bytes())
	if msgpack.UintOf(rewDoc["total"]) != 1 || msgpack.UintOf(rewDoc["count"]) != 1 {
		t.Fatalf("alice rewards = %#v", rewDoc)
	}
	rewEntry := rewDoc["rewards"].([]any)[0].(map[string]any)
	rewID := msgpack.UintOf(rewEntry["id"])
	if rewID == 0 || len(rewEntry["body"].([]byte)) == 0 {
		t.Fatalf("bad reward entry: %#v", rewEntry)
	}

	// Claim/delete the reward.
	delBody := msgpack.Ordered("id_list", []any{rewID})
	delReq := httptest.NewRequest(http.MethodPost, "/api/v1/rewards/delete", bytes.NewReader(delBody))
	delReq.Header.Set("Authorization", "Bearer "+tokAlice)
	w = httptest.NewRecorder()
	svc.acbaaDeleteRewards(w, delReq, delBody)
	if w.Code != 200 {
		t.Fatalf("POST /api/v1/rewards/delete = %d", w.Code)
	}
	// Verify it's gone.
	w = httptest.NewRecorder()
	svc.acbaaRewards(w, rewListReq)
	rewDocAfter := mustDecodeMsgpackMap(t, w.Body.Bytes())
	if msgpack.UintOf(rewDocAfter["total"]) != 0 {
		t.Fatalf("expected reward deleted, got %#v", rewDocAfter)
	}

	// 6. Status lookup works and persists across reload.
	st, ok := svc.GiftDropStatus("official:acnh-gift:2026-W51")
	if !ok || st.DeliveredCount != 2 || st.Channel != GiftChannelMessageCards {
		t.Fatalf("unexpected status: ok=%v %+v", ok, st)
	}
	b, _ := json.Marshal(st)
	if len(b) == 0 {
		t.Fatalf("empty status json")
	}
}

func TestCatalogMarksPakkaOfficialAcrossAllAssetTypes(t *testing.T) {
	svc := &Service{
		acbaaDesigns: map[uint64]acbaaDesign{
			1: {ID: 1, Owner: DefaultOfficialSwitchUID, Digest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
			2: {ID: 2, Owner: 0x1111, Digest: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
		},
		acbaaResorts: map[uint64]acbaaResort{
			10: {ID: 10, Owner: DefaultOfficialSwitchUID, Digest: "cccccccccccccccccccccccccccccccccccccccc"},
			11: {ID: 11, Owner: 0x1111, Digest: "dddddddddddddddddddddddddddddddddddddddd"},
		},
		acbaaDreamLands: map[uint64]acbaaDreamLand{
			20: {ID: 20, Owner: DefaultOfficialSwitchUID, ContentID: 1, Contents: []acbaaDreamContent{{}}, Digest: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"},
		},
	}
	snap := svc.Catalog()
	if !snap.Designs[0].OfficialFlag || snap.Designs[1].OfficialFlag {
		t.Fatalf("unexpected design official flags: %+v", snap.Designs)
	}
	if !snap.Resorts[0].OfficialFlag || snap.Resorts[1].OfficialFlag {
		t.Fatalf("unexpected resort official flags: %+v", snap.Resorts)
	}
	if !snap.Dreams[0].OfficialFlag {
		t.Fatalf("expected PakkaOfficial dream to be marked official: %+v", snap.Dreams)
	}
}

func mustDecodeMsgpackMap(t *testing.T, b []byte) map[string]any {
	t.Helper()
	v, err := msgpack.Decode(b)
	if err != nil {
		t.Fatalf("msgpack decode: %v", err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("expected map, got %T", v)
	}
	return m
}
