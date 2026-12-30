package services

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNsoRewardsEndToEnd(t *testing.T) {
	const wantKey = "test-rewards-internal-key-0123456789"

	var lastIdem, lastAccount, lastPath, lastMethod string
	bigImg := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	for y := 0; y < 512; y++ {
		for x := 0; x < 512; x++ {
			bigImg.SetNRGBA(x, y, color.NRGBA{R: 83, G: 211, B: 196, A: 255})
		}
	}
	var bigPNG bytes.Buffer
	if err := png.Encode(&bigPNG, bigImg); err != nil {
		t.Fatal(err)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastMethod = r.Method
		lastPath = r.URL.Path
		lastAccount = r.Header.Get("X-OpenPak-Account")
		lastIdem = r.Header.Get("Idempotency-Key")

		if strings.HasPrefix(r.URL.Path, "/internal/v1/console/") {
			if r.Header.Get("X-Internal-Key") != wantKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if lastAccount == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}

		switch r.URL.Path {
		case "/internal/v1/console/me":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"account":{"account_id":"acc-me","balance":120},"today":{"play_points":3,"play_cap":8}}`))
		case "/internal/v1/console/catalog":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[
				{"id":"badge-1","kind":"badge","name":"First Steps","description":"Starter badge","price":10,"owned":true,"affordable":true},
				{"id":"fg-hat","kind":"game_cosmetic","name":"Crown Hat","description":"Golden crown","price":50,"owned":false,"affordable":true,"game":{"game_id":"fall-guys"}},
				{"id":"fg-cape","kind":"game_cosmetic","name":"Expensive Cape","description":"Rare cape","price":500,"owned":false,"affordable":false,"game":{"game_id":"fall-guys"}}
			]}`))
		case "/internal/v1/console/missions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"missions":[{"id":"daily-1","title":"Play 30m","claimable":true}]}`))
		case "/internal/v1/console/missions/daily-1/claim":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"mission_id":"daily-1","points":5,"balance":125}`))
		case "/internal/v1/console/redeem":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":9,"item_id":"fg-hat","balance":70}`))
		case "/internal/v1/console/inventory":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[{"id":"badge-1","kind":"badge","name":"First Steps","equipped":true}]}`))
		case "/internal/v1/console/equipped/badge":
			w.WriteHeader(http.StatusNoContent)
		case "/v1/items/fg-hat/preview":
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("ETag", `"abc123"`)
			_, _ = w.Write(bigPNG.Bytes())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	e := newChatTestEnv(t)
	e.svc.RewardsURL = upstream.URL
	e.svc.RewardsKey = wantKey
	e.svc.RewardsHTTP = upstream.Client()

	// 1. Exchange NA id_token for rewards device token
	naTok := e.naToken("na-me")
	w := e.req(http.MethodPost, "/_openpak/rewards/device-token", naTok, "", nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("device-token: got %d (%s)", w.Code, w.Body.String())
	}
	var tokResp rewardsDeviceTokenDTO
	if err := json.Unmarshal(w.Body.Bytes(), &tokResp); err != nil {
		t.Fatal(err)
	}
	if tokResp.Token == "" || tokResp.AccountID != "acc-me" {
		t.Fatalf("unexpected token response: %+v", tokResp)
	}

	// 2. Scope isolation: rewards token cannot access chat, chat token cannot access rewards
	chatTok, _ := e.svc.mintChatDeviceToken(t.Context(), "acc-me", 7)
	if w2 := e.req(http.MethodGet, "/_openpak/rewards/me", chatTok, "", nil, nil); w2.Code != http.StatusUnauthorized {
		t.Fatalf("chat token should not access rewards: got %d", w2.Code)
	}
	if w2 := e.req(http.MethodGet, "/_openpak/chat/conversations", tokResp.Token, "", nil, nil); w2.Code != http.StatusUnauthorized {
		t.Fatalf("rewards token should not access chat: got %d", w2.Code)
	}

	// 3. /me works with rewards device token
	w = e.req(http.MethodGet, "/_openpak/rewards/me", tokResp.Token, "", nil, nil)
	if w.Code != http.StatusOK || lastAccount != "acc-me" {
		t.Fatalf("me: code=%d acct=%q body=%s", w.Code, lastAccount, w.Body.String())
	}

	// 4. /catalog filters by game + affordable + hide_owned + search + returns facets
	w = e.req(http.MethodGet, "/_openpak/rewards/catalog?game=fall-guys&affordable=1&hide_owned=1&q=crown&page=1&limit=10", tokResp.Token, "", nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("catalog: code=%d body=%s", w.Code, w.Body.String())
	}
	var cat rewardsPagedDTO
	if err := json.Unmarshal(w.Body.Bytes(), &cat); err != nil {
		t.Fatal(err)
	}
	if cat.Total != 1 || len(cat.Items) != 1 || cat.Items[0]["id"] != "fg-hat" {
		t.Fatalf("filtered catalog mismatch: %+v", cat)
	}
	if len(cat.Kinds) != 2 || len(cat.Games) != 1 || cat.Games[0].ID != "fall-guys" || cat.Games[0].Count != 2 {
		t.Fatalf("facets mismatch: kinds=%+v games=%+v", cat.Kinds, cat.Games)
	}

	// 5. /missions/{id}/claim & /redeem forward Idempotency-Key
	w = e.req(http.MethodPost, "/_openpak/rewards/missions/daily-1/claim", tokResp.Token, `{}`, nil, nil)
	if w.Code != http.StatusOK || lastPath != "/internal/v1/console/missions/daily-1/claim" {
		t.Fatalf("claim: code=%d path=%s", w.Code, lastPath)
	}
	w = e.req(http.MethodPost, "/_openpak/rewards/redeem", tokResp.Token, `{"item_id":"fg-hat"}`, nil, map[string]string{"Idempotency-Key": "idem-42"})
	if w.Code != http.StatusCreated || lastIdem != "idem-42" {
		t.Fatalf("redeem: code=%d idem=%q body=%s", w.Code, lastIdem, w.Body.String())
	}

	// 6. /equipped/{slot} PUT + DELETE
	w = e.req(http.MethodPut, "/_openpak/rewards/equipped/badge", tokResp.Token, `{"item_id":"badge-1"}`, nil, nil)
	if w.Code != http.StatusNoContent || lastMethod != http.MethodPut {
		t.Fatalf("equip put: code=%d method=%s", w.Code, lastMethod)
	}
	w = e.req(http.MethodDelete, "/_openpak/rewards/equipped/badge", tokResp.Token, "", nil, nil)
	if w.Code != http.StatusNoContent || lastMethod != http.MethodDelete {
		t.Fatalf("equip delete: code=%d method=%s", w.Code, lastMethod)
	}

	// 7. /items/{id}/preview downscales 512x512 -> <=128x128
	w = e.req(http.MethodGet, "/_openpak/rewards/items/fg-hat/preview?size=128", "", "", nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("preview: code=%d", w.Code)
	}
	img, _, err := image.Decode(bytes.NewReader(w.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if img.Bounds().Dx() != 128 || img.Bounds().Dy() != 128 {
		t.Fatalf("preview dims = %dx%d, want 128x128", img.Bounds().Dx(), img.Bounds().Dy())
	}
}
