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

func TestAcbaaDesignsFlow(t *testing.T) {
	s := testServer(t)
	const alice, bob = uint64(4001), uint64(4002)

	// Unauthenticated write rejected.
	if w := doAcbaa(t, s, http.MethodPost, "/api/v1/design_players", 0, map[string]any{"name": "Alice"}); w.Code != 401 {
		t.Fatalf("unauth register design_player = %d, want 401", w.Code)
	}
	if w := doAcbaa(t, s, http.MethodPost, "/api/v1/designs", 0, map[string]any{"body": []byte("x"), "meta": []byte("m")}); w.Code != 401 {
		t.Fatalf("unauth post design = %d, want 401", w.Code)
	}

	// Register land so address fields populate.
	s.mu.Lock()
	s.acbaaNames = map[uint64]acbaaNames{
		alice: {User: "Alice", Land: "Oakwood", DisplayID: 2},
	}
	s.acbaaUserLand = map[uint64]uint64{alice: 2720403009}
	s.mu.Unlock()

	// Register creator ID; idempotent and updates name.
	w := doAcbaa(t, s, http.MethodPost, "/api/v1/design_players", alice, map[string]any{"name": "Alice"})
	if w.Code != 200 {
		t.Fatalf("register design_player = %d", w.Code)
	}
	playerID := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"])
	assertTwelveDigitID(t, playerID)

	w = doAcbaa(t, s, http.MethodPost, "/api/v1/design_players", alice, map[string]any{"name": "AliceNew"})
	if w.Code != 200 {
		t.Fatalf("re-register design_player = %d", w.Code)
	}
	if got := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"]); got != playerID {
		t.Fatalf("re-register id = %d, want %d", got, playerID)
	}

	// Missing body/meta rejected.
	if w := doAcbaa(t, s, http.MethodPost, "/api/v1/designs", alice, map[string]any{"meta": []byte("m")}); w.Code != 400 {
		t.Fatalf("missing body = %d, want 400", w.Code)
	}

	// Post a standard design and a pro design.
	body1 := []byte("design-body-one")
	meta1 := msgpack.Encode(map[string]any{"title": "Brick Path", "pro": false, "type": "pattern", "lang": "en"})
	net1 := []byte("\x89PNG\r\n\x1a\nfake-png")
	prev1 := []byte("\xff\xd8\xff\xe0fake-jpg")
	w = doAcbaa(t, s, http.MethodPost, "/api/v1/designs", alice, map[string]any{
		"body":          body1,
		"meta":          meta1,
		"net_image":     net1,
		"preview_image": prev1,
	})
	if w.Code != 200 {
		t.Fatalf("post design 1 = %d", w.Code)
	}
	d1 := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"])
	assertTwelveDigitID(t, d1)

	body2 := []byte("design-body-two-pro")
	meta2 := msgpack.Encode(map[string]any{"title": "Cozy Hoodie", "pro": true, "type": "hoodie"})
	w = doAcbaa(t, s, http.MethodPost, "/api/v1/designs", alice, map[string]any{
		"body": body2,
		"meta": meta2,
	})
	if w.Code != 200 {
		t.Fatalf("post design 2 = %d", w.Code)
	}
	d2 := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"])

	// GET /api/v2/designs returns all 13 strict TaskGetMyDesignHeaderListV2 fields.
	w = doAcbaa(t, s, http.MethodGet, "https://api.hac.lp1.acbaa.srv.nintendo.net/api/v2/designs?offset=0&limit=10", bob, nil)
	if w.Code != 200 {
		t.Fatalf("search designs = %d", w.Code)
	}
	resp := decodeMap(t, w.Body.Bytes())
	if msgpack.IntOf(resp["total"]) != 2 || msgpack.IntOf(resp["count"]) != 2 {
		t.Fatalf("total/count = %v/%v, want 2/2", resp["total"], resp["count"])
	}
	headers, _ := resp["headers"].([]any)
	var h1 map[string]any
	for _, raw := range headers {
		m := raw.(map[string]any)
		if msgpack.UintOf(m["id"]) == d1 {
			h1 = m
		}
	}
	if h1 == nil {
		t.Fatalf("design %d missing from headers", d1)
	}
	wantDigest := fmt.Sprintf("%x", sha1.Sum(body1))
	if got := h1["digest"]; got != wantDigest {
		t.Fatalf("digest = %v, want %s", got, wantDigest)
	}
	if got := h1["design_player_name"]; got != "AliceNew" {
		t.Fatalf("design_player_name = %v, want AliceNew", got)
	}
	if msgpack.UintOf(h1["design_player_id"]) != playerID {
		t.Fatalf("design_player_id = %v, want %d", h1["design_player_id"], playerID)
	}
	if msgpack.IntOf(h1["created_at"]) == 0 || msgpack.IntOf(h1["updated_at"]) == 0 {
		t.Fatalf("timestamps zero: %#v", h1)
	}
	addr, _ := h1["address"].(map[string]any)
	if msgpack.UintOf(addr["user_id"]) != alice || msgpack.UintOf(addr["id"]) != 2720403009 ||
		addr["name"] != "Oakwood" || msgpack.UintOf(addr["display_id"]) != 2 || msgpack.UintOf(addr["in_app_id"]) != 2720403009 {
		t.Fatalf("unexpected address: %#v", addr)
	}
	metaURL, _ := h1["meta"].(string)
	bodyURL, _ := h1["body"].(string)
	if !strings.HasPrefix(metaURL, "https://api.hac.lp1.acbaa.srv.nintendo.net/resources/designs/") ||
		!strings.HasPrefix(bodyURL, "https://api.hac.lp1.acbaa.srv.nintendo.net/resources/designs/") {
		t.Fatalf("unexpected meta/body URLs: %q %q", metaURL, bodyURL)
	}

	// Resource URLs serve raw bytes without auth.
	u, _ := url.Parse(bodyURL)
	rw := httptest.NewRecorder()
	s.HandleStream(rw, httptest.NewRequest(http.MethodGet, u.Path, nil))
	if rw.Code != 200 || !bytes.Equal(rw.Body.Bytes(), body1) {
		t.Fatalf("GET %s = %d len=%d", u.Path, rw.Code, rw.Body.Len())
	}

	// with_binaries=false omits meta/body URLs.
	w = doAcbaa(t, s, http.MethodGet, "/api/v2/designs?offset=0&limit=10&with_binaries=false", bob, nil)
	hdrs := decodeMap(t, w.Body.Bytes())["headers"].([]any)
	if _, has := hdrs[0].(map[string]any)["body"]; has {
		t.Fatal("with_binaries=false should omit body URL")
	}

	// Filters: q[pro], q[design_id], q[player_id], q[title].
	w = doAcbaa(t, s, http.MethodGet, "/api/v2/designs?q[pro]=true", bob, nil)
	if msgpack.IntOf(decodeMap(t, w.Body.Bytes())["total"]) != 1 {
		t.Fatal("q[pro]=true should match 1 design")
	}
	w = doAcbaa(t, s, http.MethodGet, fmt.Sprintf("/api/v2/designs?q[design_id]=%d", d1), bob, nil)
	if msgpack.IntOf(decodeMap(t, w.Body.Bytes())["total"]) != 1 {
		t.Fatal("q[design_id] should match 1 design")
	}
	w = doAcbaa(t, s, http.MethodGet, fmt.Sprintf("/api/v2/designs?q[player_id]=%d", playerID), bob, nil)
	if msgpack.IntOf(decodeMap(t, w.Body.Bytes())["total"]) != 2 {
		t.Fatal("q[player_id] should match 2 designs")
	}
	w = doAcbaa(t, s, http.MethodGet, "/api/v2/designs?q[title]=hoodie", bob, nil)
	if msgpack.IntOf(decodeMap(t, w.Body.Bytes())["total"]) != 1 {
		t.Fatal("q[title]=hoodie should match 1 design")
	}

	// GET /api/v1/designs/<id>.
	w = doAcbaa(t, s, http.MethodGet, fmt.Sprintf("/api/v1/designs/%d", d1), bob, nil)
	if w.Code != 200 {
		t.Fatalf("get design body = %d", w.Code)
	}
	if got := decodeMap(t, w.Body.Bytes())["body"].([]byte); !bytes.Equal(got, body1) {
		t.Fatalf("get design body mismatch")
	}

	// PUT owner check + update.
	if w := doAcbaa(t, s, http.MethodPut, fmt.Sprintf("/api/v1/designs/%d", d1), bob, map[string]any{"meta": meta2}); w.Code != 403 {
		t.Fatalf("non-owner put = %d, want 403", w.Code)
	}
	newMeta := msgpack.Encode(map[string]any{"title": "Red Brick Path", "pro": false})
	if w := doAcbaa(t, s, http.MethodPut, fmt.Sprintf("/api/v1/designs/%d", d1), alice, map[string]any{"meta": newMeta}); w.Code != 200 {
		t.Fatalf("owner put = %d, want 200", w.Code)
	}

	// Feedback increments download_count.
	if w := doAcbaa(t, s, http.MethodPost, fmt.Sprintf("/api/v1/designs/%d/feedback", d1), bob, map[string]any{"type": "download"}); w.Code != 200 {
		t.Fatalf("feedback = %d, want 200", w.Code)
	}

	// Internal catalog + ReadPublicBlob allowlist.
	snap := s.Catalog()
	if len(snap.Designs) != 2 {
		t.Fatalf("catalog designs = %d, want 2", len(snap.Designs))
	}
	var foundD1 bool
	for _, cd := range snap.Designs {
		if cd.ID == d1 {
			foundD1 = true
			if cd.Title != "Red Brick Path" || cd.DownloadCount != 1 || cd.ImageBlob != fmt.Sprintf("design/%d/net_image", d1) {
				t.Fatalf("unexpected catalog design: %#v", cd)
			}
		}
	}
	if !foundD1 {
		t.Fatal("d1 missing from catalog")
	}
	if _, ok, _ := s.ReadPublicBlob(fmt.Sprintf("design/%d/body", d1)); ok {
		t.Fatal("ReadPublicBlob must reject design body")
	}
	if _, ok, _ := s.ReadPublicBlob("../etc/passwd"); ok {
		t.Fatal("ReadPublicBlob must reject traversal")
	}
	if got, ok, err := s.ReadPublicBlob(fmt.Sprintf("design/%d/net_image", d1)); err != nil || !ok || !bytes.Equal(got, net1) {
		t.Fatalf("ReadPublicBlob net_image failed: ok=%v err=%v", ok, err)
	}

	// Legacy design stubs.
	w = doAcbaa(t, s, http.MethodGet, "/api/v1/legacy_designs?offset=0&limit=10", bob, nil)
	if w.Code != 200 || msgpack.IntOf(decodeMap(t, w.Body.Bytes())["total"]) != 0 {
		t.Fatalf("legacy_designs list = %d", w.Code)
	}
	if w := doAcbaa(t, s, http.MethodGet, "/api/v1/legacy_designs/1", bob, nil); w.Code != 404 {
		t.Fatalf("legacy_designs get = %d, want 404", w.Code)
	}
	if w := doAcbaa(t, s, http.MethodDelete, "/api/v1/legacy_designs", alice, map[string]any{"id_list": []any{uint64(1)}}); w.Code != 200 {
		t.Fatalf("legacy_designs delete = %d, want 200", w.Code)
	}

	// DELETE owner check + cleanup.
	if w := doAcbaa(t, s, http.MethodDelete, fmt.Sprintf("/api/v1/designs/%d", d2), bob, nil); w.Code != 403 {
		t.Fatalf("non-owner delete = %d, want 403", w.Code)
	}
	if w := doAcbaa(t, s, http.MethodDelete, fmt.Sprintf("/api/v1/designs/%d", d2), alice, nil); w.Code != 200 {
		t.Fatalf("owner delete = %d, want 200", w.Code)
	}
	if w := doAcbaa(t, s, http.MethodGet, fmt.Sprintf("/api/v1/designs/%d", d2), bob, nil); w.Code != 404 {
		t.Fatalf("deleted design still returned %d", w.Code)
	}

	// UID migration.
	const aliceNew = uint64(4099)
	s.mu.Lock()
	moved := s.migrateUIDLocked(alice, aliceNew)
	s.mu.Unlock()
	if !moved {
		t.Fatal("expected migration to move design records")
	}
	if s.acbaaDesigns[d1].Owner != aliceNew || s.acbaaDesignPlayers[playerID].Owner != aliceNew {
		t.Fatal("migration did not update design owner")
	}
}

func TestAcbaaDesignsPersistenceAndErase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "acbaa.json")
	st := store.Load(filepath.Join(dir, "baas.json"))
	s := &Service{Core: &core.Core{Store: st}}
	s.Open(path)

	const uid = uint64(5005)
	w := doAcbaa(t, s, http.MethodPost, "/api/v1/designs", uid, map[string]any{
		"body":      []byte("persist-body"),
		"meta":      []byte("persist-meta"),
		"net_image": []byte("persist-img"),
	})
	if w.Code != 200 {
		t.Fatalf("post = %d", w.Code)
	}
	id := msgpack.UintOf(decodeMap(t, w.Body.Bytes())["id"])

	// Reload from disk.
	s2 := &Service{Core: &core.Core{Store: st}}
	s2.Open(path)
	if len(s2.Catalog().Designs) != 1 {
		t.Fatalf("reloaded designs = %d, want 1", len(s2.Catalog().Designs))
	}

	// Erase removes player, design, and blobs.
	rows, err := s2.Erase([]uint64{uid})
	if err != nil {
		t.Fatalf("Erase: %v", err)
	}
	if rows < 2 {
		t.Fatalf("Erase rows = %d, want >= 2", rows)
	}
	if len(s2.Catalog().Designs) != 0 {
		t.Fatal("design remained after Erase")
	}
	if _, ok, _ := s2.getBlob(fmt.Sprintf("design/%d/body", id)); ok {
		t.Fatal("design body blob remained after Erase")
	}
}

func TestAcbaaUpdatedAddressesLiveAndSince(t *testing.T) {
	s := testServer(t)
	const alice = uint64(6001)

	w := doAcbaa(t, s, http.MethodPost, "/api/v1/lands", alice, map[string]any{
		"name":       "Maple",
		"display_id": uint64(3),
		"in_app_id":  uint64(11223344),
		"region":     uint64(0),
		"hemisphere": uint64(0),
	})
	if w.Code != 200 {
		t.Fatalf("register land = %d", w.Code)
	}

	// since=0 returns Maple.
	w = doAcbaa(t, s, http.MethodPost, "/api/v1/lands/updated_addresses", alice, map[string]any{
		"user_ids": []any{alice, uint64(999999)},
		"since":    int64(0),
	})
	if w.Code != 200 {
		t.Fatalf("updated_addresses = %d", w.Code)
	}
	resp := decodeMap(t, w.Body.Bytes())
	addrs, _ := resp["addresses"].([]any)
	if len(addrs) != 1 {
		t.Fatalf("addrs len = %d, want 1", len(addrs))
	}
	a0 := addrs[0].(map[string]any)
	if a0["name"] != "Maple" || msgpack.UintOf(a0["id"]) != 11223344 || msgpack.UintOf(a0["display_id"]) != 3 {
		t.Fatalf("unexpected addr: %#v", a0)
	}

	// since=accessed_at filters it out.
	since := msgpack.IntOf(resp["accessed_at"])
	w = doAcbaa(t, s, http.MethodPost, "/api/v1/lands/updated_addresses", alice, map[string]any{
		"user_ids": []any{alice},
		"since":    since,
	})
	addrs, _ = decodeMap(t, w.Body.Bytes())["addresses"].([]any)
	if len(addrs) != 0 {
		t.Fatalf("expected 0 addrs after since=%d, got %d", since, len(addrs))
	}
}

func TestExtractDesignMetaACNHWireKeys(t *testing.T) {
	raw := msgpack.Encode(map[string]any{
		"mMtVer":             uint64(2306),
		"mAppReleaseVersion": uint64(34),
		"mMtVNm":             "Pakka",
		"mMtDNm":             "OpenPak Star",
		"mMtUse":             uint64(99),
		"mMtPro":             false,
		"mMtLang":            "en-GB",
	})
	title, landName, pro, designType, lang := extractDesignMeta(raw)
	if title != "OpenPak Star" || landName != "Pakka" || pro || designType != "99" || lang != "en-GB" {
		t.Fatalf("got (%q, %q, %v, %q, %q), want (OpenPak Star, Pakka, false, 99, en-GB)",
			title, landName, pro, designType, lang)
	}
}
