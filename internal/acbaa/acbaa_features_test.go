package acbaa

import (
	"bytes"
	"crypto/sha1"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"nx-baas/internal/core"
	"nx-baas/internal/msgpack"
	"nx-baas/internal/store"
)

func doAcbaa(t *testing.T, s *Service, method, rawURL string, uid uint64, payload any) *httptest.ResponseRecorder {
	t.Helper()
	var body []byte
	if payload != nil {
		body = msgpack.Encode(payload)
	}
	r := httptest.NewRequest(method, rawURL, bytes.NewReader(body))
	if uid != 0 {
		r.Header.Set("Authorization", "Bearer "+acbaaMintToken(uid))
	}
	w := httptest.NewRecorder()
	s.HandleStream(w, r)
	return w
}

func decodeMap(t *testing.T, b []byte) map[string]any {
	t.Helper()
	v, err := msgpack.Decode(b)
	if err != nil {
		t.Fatalf("msgpack.Decode: %v", err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("decoded %T, want map[string]any", v)
	}
	return m
}

func assertTwelveDigitID(t *testing.T, id uint64) {
	t.Helper()
	if id < minPublicID || id > maxPublicID {
		t.Fatalf("id %d outside 12-digit range [%d, %d]", id, minPublicID, maxPublicID)
	}
}

func TestAcbaaMessageCardsFlow(t *testing.T) {
	s := testServer(t)
	const alice, bob, carol = uint64(1001), uint64(1002), uint64(1003)

	// Unauthenticated send/get/delete rejected.
	if w := doAcbaa(t, s, http.MethodPost, "/api/v1/message_cards", 0, map[string]any{"target_id": bob, "body": []byte("hi")}); w.Code != 401 {
		t.Fatalf("unauth send = %d, want 401", w.Code)
	}
	if w := doAcbaa(t, s, http.MethodGet, "/api/v1/message_cards/123", 0, nil); w.Code != 401 {
		t.Fatalf("unauth get = %d, want 401", w.Code)
	}
	if w := doAcbaa(t, s, http.MethodPost, "/api/v1/message_cards/delete", 0, map[string]any{"id_list": []any{uint64(123)}}); w.Code != 401 {
		t.Fatalf("unauth delete = %d, want 401", w.Code)
	}

	// Send two postcards: one without meta, one with meta.
	body1 := []byte("hello from alice")
	w := doAcbaa(t, s, http.MethodPost, "/api/v1/message_cards", alice, map[string]any{
		"target_id": bob,
		"body":      body1,
	})
	if w.Code != 200 {
		t.Fatalf("send 1 = %d", w.Code)
	}
	id1 := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"])
	if id1 == 0 {
		t.Fatal("send 1 returned id 0")
	}

	body2 := []byte("second postcard")
	meta2 := []byte{0x01, 0x02, 0x03}
	w = doAcbaa(t, s, http.MethodPost, "/api/v1/message_cards", alice, map[string]any{
		"target_id": bob,
		"body":      body2,
		"meta":      meta2,
	})
	if w.Code != 200 {
		t.Fatalf("send 2 = %d", w.Code)
	}
	id2 := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"])

	// Bob lists cards with pagination.
	w = doAcbaa(t, s, http.MethodGet, "/api/v1/message_cards?offset=0&limit=1", bob, nil)
	if w.Code != 200 {
		t.Fatalf("list paged = %d", w.Code)
	}
	page := decodeMap(t, w.Body.Bytes())
	if msgpack.IntOf(page["total"]) != 2 || msgpack.IntOf(page["count"]) != 1 {
		t.Fatalf("page counts = total %v count %v, want 2 / 1", page["total"], page["count"])
	}

	// Full list checks all 5 required fields, 40-char SHA-1 digest, non-nil empty meta.
	w = doAcbaa(t, s, http.MethodGet, "/api/v1/message_cards", bob, nil)
	headers := decodeMap(t, w.Body.Bytes())["headers"].([]any)
	if len(headers) != 2 {
		t.Fatalf("got %d headers, want 2", len(headers))
	}
	wantDigest1 := fmt.Sprintf("%x", sha1.Sum(body1))
	found1 := false
	for _, raw := range headers {
		h := raw.(map[string]any)
		if len(h) != 5 {
			t.Fatalf("header has %d fields, want 5: %v", len(h), h)
		}
		if msgpack.UintOf(h["user_id"]) != alice || msgpack.IntOf(h["sent_at"]) == 0 {
			t.Fatalf("bad header metadata: %v", h)
		}
		metaBytes, ok := h["meta"].([]byte)
		if !ok {
			t.Fatalf("meta is %T, want []byte", h["meta"])
		}
		if msgpack.UintOf(h["id"]) == id1 {
			found1 = true
			if h["digest"] != wantDigest1 || len(metaBytes) != 0 {
				t.Fatalf("card 1 digest=%v meta=%x", h["digest"], metaBytes)
			}
		}
	}
	if !found1 {
		t.Fatal("card 1 missing from list")
	}

	// Carol cannot read or delete Bob's card.
	if w := doAcbaa(t, s, http.MethodGet, fmt.Sprintf("/api/v1/message_cards/%d", id1), carol, nil); w.Code != 404 {
		t.Fatalf("carol get = %d, want 404", w.Code)
	}
	if w := doAcbaa(t, s, http.MethodPost, "/api/v1/message_cards/delete", carol, map[string]any{"id_list": []any{id1}}); w.Code != 200 {
		t.Fatalf("carol delete = %d", w.Code)
	}

	// Bob reads card 1 body (still present after carol's no-op delete).
	w = doAcbaa(t, s, http.MethodGet, fmt.Sprintf("/api/v1/message_cards/%d", id1), bob, nil)
	if w.Code != 200 {
		t.Fatalf("bob get = %d, want 200", w.Code)
	}
	if got := decodeMap(t, w.Body.Bytes())["body"].([]byte); !bytes.Equal(got, body1) {
		t.Fatalf("body mismatch: %q", got)
	}

	// Bob deletes both cards.
	if w := doAcbaa(t, s, http.MethodPost, "/api/v1/message_cards/delete", bob, map[string]any{"id_list": []any{id1, id2}}); w.Code != 200 {
		t.Fatalf("bob delete = %d", w.Code)
	}
	if w := doAcbaa(t, s, http.MethodGet, fmt.Sprintf("/api/v1/message_cards/%d", id1), bob, nil); w.Code != 404 {
		t.Fatalf("deleted card get = %d, want 404", w.Code)
	}
}

func TestAcbaaDreamLandsFlow(t *testing.T) {
	s := testServer(t)
	const alice, bob, landID = uint64(2001), uint64(2002), uint64(777)
	const base = "https://api.hac.lp1.acbaa.srv.nintendo.net"

	// Create dream land (12-digit ID, idempotent per owner+land).
	w := doAcbaa(t, s, http.MethodPost, base+"/api/v1/dream_lands", alice, map[string]any{"land_id": landID})
	if w.Code != 200 {
		t.Fatalf("create dream = %d", w.Code)
	}
	dreamID := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"])
	assertTwelveDigitID(t, dreamID)

	w = doAcbaa(t, s, http.MethodPost, base+"/api/v1/dream_lands", alice, map[string]any{"land_id": landID})
	if got := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"]); got != dreamID {
		t.Fatalf("create dream not idempotent: %d != %d", got, dreamID)
	}

	// Unpublished dream does not show up in search.
	w = doAcbaa(t, s, http.MethodGet, fmt.Sprintf("%s/api/v1/dream_lands?q[id]=%d", base, dreamID), bob, nil)
	if msgpack.IntOf(decodeMap(t, w.Body.Bytes())["total"]) != 0 {
		t.Fatal("unpublished dream appeared in search")
	}

	// Count bounds check (1..8).
	if w := doAcbaa(t, s, http.MethodPost, fmt.Sprintf("%s/api/v1/dream_lands/%d/storage", base, dreamID), alice, map[string]any{"count": 0}); w.Code != 400 {
		t.Fatalf("count 0 = %d, want 400", w.Code)
	}
	if w := doAcbaa(t, s, http.MethodPost, fmt.Sprintf("%s/api/v1/dream_lands/%d/storage", base, dreamID), alice, map[string]any{"count": 9}); w.Code != 400 {
		t.Fatalf("count 9 = %d, want 400", w.Code)
	}

	// Issue 2 upload URLs.
	w = doAcbaa(t, s, http.MethodPost, fmt.Sprintf("%s/api/v1/dream_lands/%d/storage", base, dreamID), alice, map[string]any{"count": 2})
	if w.Code != 200 {
		t.Fatalf("issue urls = %d", w.Code)
	}
	urls := decodeMap(t, w.Body.Bytes())["urls"].([]any)
	if len(urls) != 2 {
		t.Fatalf("got %d urls, want 2", len(urls))
	}
	u0, u1 := urls[0].(string), urls[1].(string)
	if !strings.HasPrefix(u0, "https://") || !strings.HasPrefix(u1, "https://") {
		t.Fatalf("upload urls must start with https://: %q %q", u0, u1)
	}

	// Invalid upload token rejected without auth.
	badReq := httptest.NewRequest(http.MethodPut, base+"/resources/dreams/upload/deadbeef", bytes.NewReader([]byte("x")))
	badW := httptest.NewRecorder()
	s.HandleStream(badW, badReq)
	if badW.Code != http.StatusForbidden {
		t.Fatalf("invalid token PUT = %d, want 403", badW.Code)
	}

	// Upload chunks via HandleStream without Authorization header (TaskUploadFile).
	chunk0 := bytes.Repeat([]byte("A"), 2048)
	chunk1 := bytes.Repeat([]byte("B"), 1024)
	for i, pair := range []struct {
		u string
		b []byte
	}{{u0, chunk0}, {u1, chunk1}} {
		req := httptest.NewRequest(http.MethodPut, pair.u, bytes.NewReader(pair.b))
		req.Header.Set("Content-Type", "application/octet-stream")
		rec := httptest.NewRecorder()
		s.HandleStream(rec, req)
		if rec.Code != 200 {
			t.Fatalf("PUT chunk %d = %d", i, rec.Code)
		}
	}

	// Commit dream contents (POST).
	meta := msgpack.Encode(map[string]any{
		"mMtVNm":                 "Moonbay",
		"mMtLang":                "en-US",
		"mMtIsDiscloseRecommend": true,
	})
	w = doAcbaa(t, s, http.MethodPost, fmt.Sprintf("%s/api/v1/dream_lands/%d", base, dreamID), alice, map[string]any{
		"meta": meta,
		"contents": []any{
			map[string]any{"purpose": "main", "number": 0, "url": u0, "size": len(chunk0)},
			map[string]any{"purpose": "design", "number": 1, "url": u1, "size": len(chunk1)},
		},
	})
	if w.Code != 200 {
		t.Fatalf("commit dream = %d", w.Code)
	}

	// Search by ID, name, and recommend.
	for _, query := range []string{
		fmt.Sprintf("q[id]=%d", dreamID),
		"q[search_type]=name&q[land_name]=" + url.QueryEscape("moon"),
		"q[search_type]=recommend&q[lang]=en-US",
	} {
		w = doAcbaa(t, s, http.MethodGet, base+"/api/v1/dream_lands?"+query, bob, nil)
		if w.Code != 200 {
			t.Fatalf("search %s = %d", query, w.Code)
		}
		dreams := decodeMap(t, w.Body.Bytes())["dreams"].([]any)
		if len(dreams) != 1 {
			t.Fatalf("search %s returned %d dreams, want 1", query, len(dreams))
		}
		d := dreams[0].(map[string]any)
		if len(d) != 7 {
			t.Fatalf("dream entry has %d fields, want 7", len(d))
		}
		if len(d["digest"].(string)) != 40 {
			t.Fatalf("bad digest %q", d["digest"])
		}
		if msgpack.UintOf(d["content_id"]) != 1 {
			t.Fatalf("content_id = %v, want 1", d["content_id"])
		}
		// Download meta & first chunk without Authorization header.
		metaURL := d["meta"].(string)
		req := httptest.NewRequest(http.MethodGet, metaURL, nil)
		rec := httptest.NewRecorder()
		s.HandleStream(rec, req)
		if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), meta) {
			t.Fatalf("GET meta = %d len=%d", rec.Code, rec.Body.Len())
		}
		c0URL := d["contents"].([]any)[0].(map[string]any)["url"].(string)
		req = httptest.NewRequest(http.MethodGet, c0URL, nil)
		rec = httptest.NewRecorder()
		s.HandleStream(rec, req)
		if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), chunk0) {
			t.Fatalf("GET chunk0 = %d len=%d", rec.Code, rec.Body.Len())
		}
	}

	// Update metadata only (PUT).
	metaUpdated := msgpack.Encode(map[string]any{
		"mMtVNm":                 "Starbay",
		"mMtLang":                "ja-JP",
		"mMtIsDiscloseRecommend": false,
	})
	if w := doAcbaa(t, s, http.MethodPut, fmt.Sprintf("%s/api/v1/dream_lands/%d", base, dreamID), alice, map[string]any{"meta": metaUpdated}); w.Code != 200 {
		t.Fatalf("update meta = %d", w.Code)
	}
	w = doAcbaa(t, s, http.MethodGet, base+"/api/v1/dream_lands?q[search_type]=recommend", bob, nil)
	if msgpack.IntOf(decodeMap(t, w.Body.Bytes())["total"]) != 0 {
		t.Fatal("non-disclosed dream appeared in recommend")
	}

	// Feedback and history add/remove.
	if w := doAcbaa(t, s, http.MethodPost, fmt.Sprintf("%s/api/v1/dream_lands/%d/feedback", base, dreamID), bob, map[string]any{"kind": "visit"}); w.Code != 200 {
		t.Fatalf("feedback = %d", w.Code)
	}
	if w := doAcbaa(t, s, http.MethodPost, fmt.Sprintf("%s/api/v1/dream_land_histories/%d", base, bob), bob, map[string]any{"dream_land_id": dreamID}); w.Code != 200 {
		t.Fatalf("history add = %d", w.Code)
	}
	if w := doAcbaa(t, s, http.MethodDelete, fmt.Sprintf("%s/api/v1/dream_land_histories/%d", base, bob), bob, map[string]any{"dream_land_id": dreamID}); w.Code != 200 {
		t.Fatalf("history delete = %d", w.Code)
	}

	// Bob cannot delete Alice's dream.
	if w := doAcbaa(t, s, http.MethodDelete, fmt.Sprintf("%s/api/v1/dream_lands/%d", base, dreamID), bob, nil); w.Code != 404 {
		t.Fatalf("bob delete dream = %d, want 404", w.Code)
	}

	// Alice deletes dream; blobs removed.
	if w := doAcbaa(t, s, http.MethodDelete, fmt.Sprintf("%s/api/v1/dream_lands/%d", base, dreamID), alice, nil); w.Code != 200 {
		t.Fatalf("alice delete dream = %d", w.Code)
	}
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s/resources/dreams/%d/meta", base, dreamID), nil)
	rec := httptest.NewRecorder()
	s.HandleStream(rec, req)
	if rec.Code != 404 {
		t.Fatalf("deleted meta GET = %d, want 404", rec.Code)
	}
}

func TestAcbaaHappyHomeNetworkAndAuxFlow(t *testing.T) {
	s := testServer(t)
	const alice, bob = uint64(3001), uint64(3002)
	const base = "https://api.hac.lp1.acbaa.srv.nintendo.net"

	// Create planner (12-digit, idempotent).
	w := doAcbaa(t, s, http.MethodPost, base+"/api/v1/resort_planners", alice, nil)
	if w.Code != 200 {
		t.Fatalf("create planner = %d", w.Code)
	}
	plannerID := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"])
	assertTwelveDigitID(t, plannerID)
	w = doAcbaa(t, s, http.MethodPost, base+"/api/v1/resort_planners", alice, nil)
	if msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"]) != plannerID {
		t.Fatal("create planner not idempotent")
	}

	// Upload user icon and update profile.
	icon := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9}
	if w := doAcbaa(t, s, http.MethodPut, fmt.Sprintf("%s/api/v1/users/%d/icon", base, alice), alice, map[string]any{"body": icon}); w.Code != 200 {
		t.Fatalf("update icon = %d", w.Code)
	}
	if w := doAcbaa(t, s, http.MethodPut, fmt.Sprintf("%s/api/v1/resort_planners/%d/profile", base, plannerID), alice, map[string]any{
		"name":            "Alice",
		"gender":          uint64(1),
		"grade":           uint64(4),
		"promotion_color": uint64(2),
	}); w.Code != 200 {
		t.Fatalf("update profile = %d", w.Code)
	}
	w = doAcbaa(t, s, http.MethodGet, fmt.Sprintf("%s/api/v1/resort_planners/%d/profile", base, plannerID), bob, nil)
	if w.Code != 200 {
		t.Fatalf("get profile = %d", w.Code)
	}
	prof := decodeMap(t, w.Body.Bytes())
	if prof["name"] != "Alice" || !bytes.Equal(prof["user_icon"].([]byte), icon) || msgpack.UintOf(prof["total_visit_count"]) != 0 {
		t.Fatalf("unexpected profile: %v", prof)
	}

	// Real ACNH PUTs PascalCase/prefixed keys (mPNm, mGender, mCoordinatorGrade,
	// mPromotionColor, mDesignAuthorId). Verify both direct GET and hydration of
	// an already-stored record whose struct fields are zero.
	if w := doAcbaa(t, s, http.MethodPut, fmt.Sprintf("%s/api/v1/resort_planners/%d/profile", base, plannerID), alice, map[string]any{
		"mPNm":                 "Sploob",
		"mGender":              uint64(2),
		"mCoordinatorGrade":    uint64(3),
		"mPromotionColor":      uint64(5),
		"mDesignAuthorId":      uint64(999900001111),
		"mIsDiscloseRecommend": true,
	}); w.Code != 200 {
		t.Fatalf("update PascalCase profile = %d", w.Code)
	}
	s.mu.Lock()
	p := s.acbaaResortPlanners[plannerID]
	p.Name, p.Gender, p.Grade, p.PromotionColor, p.DesignAuthorID = "", 0, 0, 0, 0
	s.acbaaResortPlanners[plannerID] = p
	s.mu.Unlock()
	w = doAcbaa(t, s, http.MethodGet, fmt.Sprintf("%s/api/v1/resort_planners/%d/profile", base, plannerID), bob, nil)
	if w.Code != 200 {
		t.Fatalf("get hydrated profile = %d", w.Code)
	}
	prof = decodeMap(t, w.Body.Bytes())
	if prof["name"] != "Sploob" || msgpack.UintOf(prof["gender"]) != 2 || msgpack.UintOf(prof["grade"]) != 3 || msgpack.UintOf(prof["promotion_color"]) != 5 {
		t.Fatalf("unexpected hydrated profile: %v", prof)
	}

	// Follows: remove on nil map is safe (no panic), add, list, remove.
	if w := doAcbaa(t, s, http.MethodDelete, fmt.Sprintf("%s/api/v1/resort_planner_follows/%d", base, bob), bob, map[string]any{"ids": []any{plannerID}}); w.Code != 200 {
		t.Fatalf("empty unfollow = %d", w.Code)
	}
	w = doAcbaa(t, s, http.MethodPost, fmt.Sprintf("%s/api/v1/resort_planner_follows/%d", base, bob), bob, map[string]any{"id": plannerID})
	if w.Code != 200 || msgpack.IntOf(decodeMap(t, w.Body.Bytes())["follow_count"]) != 1 {
		t.Fatalf("follow = %d body=%v", w.Code, w.Body.Bytes())
	}
	w = doAcbaa(t, s, http.MethodGet, fmt.Sprintf("%s/api/v1/resort_planner_follows/%d", base, bob), bob, nil)
	if msgpack.IntOf(decodeMap(t, w.Body.Bytes())["total"]) != 1 {
		t.Fatal("follow list expected 1")
	}

	// Create resort with >1 MiB body via HandleStream (proves 1 MiB shared cap bypass).
	bigBody := bytes.Repeat([]byte{0x42}, (1<<20)+128*1024)
	meta1 := msgpack.Encode(map[string]any{"mStructureKind": uint64(3), "mMtLang": "en-US"})
	w = doAcbaa(t, s, http.MethodPost, base+"/api/v1/resorts", alice, map[string]any{
		"slot":       0,
		"body":       bigBody,
		"meta":       meta1,
		"image1":     []byte("jpg1"),
		"web_image1": []byte("wjpg1"),
	})
	if w.Code != 200 {
		t.Fatalf("create resort 1 (>1MiB) = %d", w.Code)
	}
	r1 := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"])

	// Create second resort with image2.
	w = doAcbaa(t, s, http.MethodPost, base+"/api/v1/resorts", alice, map[string]any{
		"slot":       1,
		"body":       []byte("small"),
		"meta":       meta1,
		"image1":     []byte("jpg1"),
		"image2":     []byte("jpg2"),
		"web_image1": []byte("wjpg1"),
	})
	if w.Code != 200 {
		t.Fatalf("create resort 2 = %d", w.Code)
	}
	r2 := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"])

	// Search by id_search and verify fields + optional image2 + GET resource blob.
	w = doAcbaa(t, s, http.MethodGet, fmt.Sprintf("%s/api/v1/resorts?q[search_type]=id_search&q[resort_planner_id]=%d", base, plannerID), bob, nil)
	headers := decodeMap(t, w.Body.Bytes())["headers"].([]any)
	if len(headers) != 2 {
		t.Fatalf("id_search = %d headers, want 2", len(headers))
	}
	h1 := headers[0].(map[string]any)
	h2 := headers[1].(map[string]any)
	if _, has := h1["image2"]; has {
		t.Fatal("resort 1 should omit image2")
	}
	if _, has := h2["image2"]; !has {
		t.Fatal("resort 2 should include image2")
	}
	req := httptest.NewRequest(http.MethodGet, h1["body"].(string), nil)
	rec := httptest.NewRecorder()
	s.HandleStream(rec, req)
	if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), bigBody) {
		t.Fatalf("GET resort 1 body = %d len=%d", rec.Code, rec.Body.Len())
	}

	// Pickup search works.
	w = doAcbaa(t, s, http.MethodGet, base+"/api/v1/resorts?q[search_type]=pickup&q[language]=en-US", bob, nil)
	if msgpack.IntOf(decodeMap(t, w.Body.Bytes())["total"]) != 2 {
		t.Fatal("pickup search expected 2")
	}

	// Reorder resorts.
	if w := doAcbaa(t, s, http.MethodPut, base+"/api/v1/resorts/orders", alice, map[string]any{"orders": []any{r2, r1}}); w.Code != 200 {
		t.Fatalf("reorder = %d", w.Code)
	}
	w = doAcbaa(t, s, http.MethodGet, fmt.Sprintf("%s/api/v1/resorts?q[search_type]=id_search&q[resort_planner_id]=%d", base, plannerID), bob, nil)
	headers = decodeMap(t, w.Body.Bytes())["headers"].([]any)
	if msgpack.UintOf(headers[0].(map[string]any)["id"]) != r2 {
		t.Fatal("reorder did not place r2 first")
	}

	// Update metadata.
	metaUpdated := msgpack.Encode(map[string]any{"mStructureKind": uint64(5), "mMtLang": "ja-JP"})
	if w := doAcbaa(t, s, http.MethodPut, fmt.Sprintf("%s/api/v1/resorts/%d", base, r1), alice, map[string]any{"meta": metaUpdated}); w.Code != 200 {
		t.Fatalf("update resort meta = %d", w.Code)
	}

	// Visit feedback increments both resort visit_count and planner total_visit_count.
	if w := doAcbaa(t, s, http.MethodPost, fmt.Sprintf("%s/api/v1/resorts/%d/feedback", base, r1), bob, map[string]any{"kind": "visit"}); w.Code != 200 {
		t.Fatalf("resort feedback = %d", w.Code)
	}
	w = doAcbaa(t, s, http.MethodGet, fmt.Sprintf("%s/api/v1/resort_planners/%d/profile", base, plannerID), bob, nil)
	if msgpack.UintOf(decodeMap(t, w.Body.Bytes())["total_visit_count"]) != 1 {
		t.Fatal("total_visit_count not incremented")
	}

	// Re-uploading same slot preserves visit_count.
	if w := doAcbaa(t, s, http.MethodPost, base+"/api/v1/resorts", alice, map[string]any{
		"slot":       0,
		"body":       []byte("replaced"),
		"meta":       meta1,
		"image1":     []byte("jpg1"),
		"web_image1": []byte("wjpg1"),
	}); w.Code != 200 {
		t.Fatalf("replace resort = %d", w.Code)
	}
	w = doAcbaa(t, s, http.MethodGet, fmt.Sprintf("%s/api/v1/resorts?q[search_type]=id_search&q[resort_planner_id]=%d", base, plannerID), bob, nil)
	for _, raw := range decodeMap(t, w.Body.Bytes())["headers"].([]any) {
		m := raw.(map[string]any)
		if msgpack.UintOf(m["id"]) == r1 && msgpack.UintOf(m["visit_count"]) != 1 {
			t.Fatalf("visit_count reset on slot replace: %v", m["visit_count"])
		}
	}

	// Delete resort.
	if w := doAcbaa(t, s, http.MethodDelete, fmt.Sprintf("%s/api/v1/resorts/%d", base, r2), alice, nil); w.Code != 200 {
		t.Fatalf("delete resort = %d", w.Code)
	}

	// Unfollow.
	w = doAcbaa(t, s, http.MethodDelete, fmt.Sprintf("%s/api/v1/resort_planner_follows/%d", base, bob), bob, map[string]any{"ids": []any{plannerID}})
	if w.Code != 200 || msgpack.IntOf(decodeMap(t, w.Body.Bytes())["follow_count"]) != 0 {
		t.Fatalf("unfollow = %d", w.Code)
	}

	// Auxiliary endpoints: delete friend (nil-safe), report, web_service_status, rewards ("rewards" key), rewards/delete.
	if w := doAcbaa(t, s, http.MethodDelete, fmt.Sprintf("%s/api/v1/friends/%d", base, bob), alice, nil); w.Code != 200 {
		t.Fatalf("delete friend = %d", w.Code)
	}
	w = doAcbaa(t, s, http.MethodPost, base+"/api/v1/reports", alice, map[string]any{"reason": "spam"})
	if w.Code != 200 {
		t.Fatalf("report = %d", w.Code)
	}
	if rid := decodeMap(t, w.Body.Bytes())["report_id"].(string); rid == "" || len(rid) > 40 {
		t.Fatalf("bad report_id %q", rid)
	}
	if w := doAcbaa(t, s, http.MethodPut, fmt.Sprintf("%s/api/v1/users/%d/web_service_status", base, alice), alice, map[string]any{"enabled": true}); w.Code != 200 {
		t.Fatalf("web_service_status = %d", w.Code)
	}
	w = doAcbaa(t, s, http.MethodGet, base+"/api/v1/rewards", alice, nil)
	if w.Code != 200 {
		t.Fatalf("rewards = %d", w.Code)
	}
	if _, has := decodeMap(t, w.Body.Bytes())["rewards"]; !has {
		t.Fatal("rewards response missing 'rewards' key")
	}
	if w := doAcbaa(t, s, http.MethodPost, base+"/api/v1/rewards/delete", alice, map[string]any{"ids": []any{}}); w.Code != 200 {
		t.Fatalf("rewards/delete = %d", w.Code)
	}
}

func TestAcbaaPersistenceAndErase(t *testing.T) {
	dir := t.TempDir()
	acbaaFile := filepath.Join(dir, "acbaa.json")
	newSvc := func() *Service {
		s := &Service{Core: &core.Core{Store: store.Load(filepath.Join(dir, "baas.json"))}}
		s.Open(acbaaFile)
		return s
	}

	const alice, bob = uint64(4001), uint64(4002)
	s := newSvc()

	// Create postcard, planner, follow from bob, resort.
	w := doAcbaa(t, s, http.MethodPost, "/api/v1/message_cards", alice, map[string]any{"target_id": bob, "body": []byte("persisted")})
	cardID := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"])
	w = doAcbaa(t, s, http.MethodPost, "/api/v1/resort_planners", alice, nil)
	plannerID := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"])
	doAcbaa(t, s, http.MethodPost, fmt.Sprintf("/api/v1/resort_planner_follows/%d", bob), bob, map[string]any{"id": plannerID})
	w = doAcbaa(t, s, http.MethodPost, "/api/v1/resorts", alice, map[string]any{
		"slot": 0, "body": []byte("rbody"), "meta": []byte("rmeta"), "image1": []byte("i1"), "web_image1": []byte("w1"),
	})
	resortID := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"])

	// Reopen from disk and confirm everything persisted.
	s2 := newSvc()
	w = doAcbaa(t, s2, http.MethodGet, fmt.Sprintf("/api/v1/message_cards/%d", cardID), bob, nil)
	if w.Code != 200 || !bytes.Equal(decodeMap(t, w.Body.Bytes())["body"].([]byte), []byte("persisted")) {
		t.Fatalf("persisted card missing: %d", w.Code)
	}
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/resources/resorts/%d/body", resortID), nil)
	rec := httptest.NewRecorder()
	s2.HandleStream(rec, req)
	if rec.Code != 200 || string(rec.Body.Bytes()) != "rbody" {
		t.Fatalf("persisted resort blob missing: %d", rec.Code)
	}

	// Erase Alice: removes card, planner, resort, blobs, and removes Alice's planner from Bob's follow list.
	if _, err := s2.Erase([]uint64{alice}); err != nil {
		t.Fatalf("Erase: %v", err)
	}
	s3 := newSvc()
	if w := doAcbaa(t, s3, http.MethodGet, fmt.Sprintf("/api/v1/message_cards/%d", cardID), bob, nil); w.Code != 404 {
		t.Fatalf("erased card still readable: %d", w.Code)
	}
	if w := doAcbaa(t, s3, http.MethodGet, fmt.Sprintf("/api/v1/resort_planners/%d/profile", plannerID), bob, nil); w.Code != 404 {
		t.Fatalf("erased planner still readable: %d", w.Code)
	}
	w = doAcbaa(t, s3, http.MethodGet, fmt.Sprintf("/api/v1/resort_planner_follows/%d", bob), bob, nil)
	if msgpack.IntOf(decodeMap(t, w.Body.Bytes())["total"]) != 0 {
		t.Fatal("erased planner still in bob's follow list")
	}
	req = httptest.NewRequest(http.MethodGet, fmt.Sprintf("/resources/resorts/%d/body", resortID), nil)
	rec = httptest.NewRecorder()
	s3.HandleStream(rec, req)
	if rec.Code != 404 {
		t.Fatalf("erased resort blob still readable: %d", rec.Code)
	}
}
