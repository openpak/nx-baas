package services

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"log"
	"net/http"
	"net/url"
	"nx-baas/internal/httpx"
	"nx-baas/internal/token"
	"nx-baas/redact"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	rewardsTokenIssuer  = "https://lp1.nso.nintendo.net"
	rewardsTokenType    = "rewards_device"
	rewardsTokenScope   = "rewards:console"
	rewardsTokenTTL     = 24 * time.Hour
	rewardsDefaultLimit = 24
	rewardsMaxLimit     = 60
	rewardsMaxPreviewSz = 512
	rewardsDefPreviewSz = 256
)

type rewardsDeviceTokenDTO struct {
	Token     string `json:"token"`
	ExpiresAt string `json:"expires_at"`
	AccountID string `json:"account_id"`
}

type rewardsFacetDTO struct {
	ID    string `json:"id"`
	Count int    `json:"count"`
}

type rewardsCatalogRaw struct {
	Items []map[string]any `json:"items"`
}

type rewardsPagedDTO struct {
	Items []map[string]any  `json:"items"`
	Total int               `json:"total"`
	Page  int               `json:"page"`
	Limit int               `json:"limit"`
	Pages int               `json:"pages"`
	Kinds []rewardsFacetDTO `json:"kinds,omitempty"`
	Games []rewardsFacetDTO `json:"games,omitempty"`
}

func (s *Service) nsoRewards(w http.ResponseWriter, r *http.Request, body []byte) {
	if s.RewardsURL == "" || s.RewardsKey == "" {
		httpx.APIErr(w, http.StatusServiceUnavailable, "rewards unavailable")
		return
	}
	p := r.URL.Path
	switch {
	case p == "/_openpak/rewards/device-token":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.rewardsMintDeviceTokenHandler(w, r)

	case p == "/_openpak/rewards/me":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.rewardsProxyJSON(w, r, http.MethodGet, "/internal/v1/console/me", "", nil)

	case p == "/_openpak/rewards/ledger":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.rewardsProxyJSON(w, r, http.MethodGet, "/internal/v1/console/ledger", r.URL.RawQuery, nil)

	case p == "/_openpak/rewards/missions":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.rewardsProxyJSON(w, r, http.MethodGet, "/internal/v1/console/missions", "", nil)

	case strings.HasPrefix(p, "/_openpak/rewards/missions/") && strings.HasSuffix(p, "/claim"):
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		mid := strings.TrimSuffix(strings.TrimPrefix(p, "/_openpak/rewards/missions/"), "/claim")
		if mid == "" || strings.Contains(mid, "/") {
			httpx.APIErr(w, http.StatusNotFound, "not found")
			return
		}
		s.rewardsProxyJSON(w, r, http.MethodPost, "/internal/v1/console/missions/"+url.PathEscape(mid)+"/claim", "", body)

	case p == "/_openpak/rewards/catalog":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.rewardsCatalogPaged(w, r, "/internal/v1/console/catalog", true)

	case p == "/_openpak/rewards/redeem":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.rewardsProxyJSON(w, r, http.MethodPost, "/internal/v1/console/redeem", "", body)

	case p == "/_openpak/rewards/inventory":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.rewardsCatalogPaged(w, r, "/internal/v1/console/inventory", false)

	case strings.HasPrefix(p, "/_openpak/rewards/equipped/"):
		slot := strings.TrimPrefix(p, "/_openpak/rewards/equipped/")
		if slot == "" || strings.Contains(slot, "/") {
			httpx.APIErr(w, http.StatusNotFound, "not found")
			return
		}
		if r.Method != http.MethodPut && r.Method != http.MethodDelete {
			w.Header().Set("Allow", "PUT, DELETE")
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.rewardsProxyJSON(w, r, r.Method, "/internal/v1/console/equipped/"+url.PathEscape(slot), "", body)

	case strings.HasPrefix(p, "/_openpak/rewards/items/") && strings.HasSuffix(p, "/preview"):
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		itemID := strings.TrimSuffix(strings.TrimPrefix(p, "/_openpak/rewards/items/"), "/preview")
		if itemID == "" || strings.Contains(itemID, "/") {
			httpx.APIErr(w, http.StatusNotFound, "not found")
			return
		}
		s.rewardsItemPreview(w, r, itemID)

	default:
		httpx.APIErr(w, http.StatusNotFound, "not found")
	}
}

func (s *Service) mintRewardsDeviceToken(account string, pid uint64) (string, time.Time) {
	if s.Key == nil || account == "" {
		return "", time.Time{}
	}
	now := time.Now().UTC().Truncate(time.Second)
	exp := now.Add(rewardsTokenTTL)
	claims := map[string]any{
		"iss":   rewardsTokenIssuer,
		"sub":   account,
		"typ":   rewardsTokenType,
		"scope": rewardsTokenScope,
		"iat":   now.Unix(),
		"exp":   exp.Unix(),
	}
	if pid != 0 {
		claims["pid"] = strconv.FormatUint(pid, 10)
	}
	tok := token.SignJWT(
		map[string]any{"alg": "RS256", "typ": "JWT", "kid": s.AccKid},
		claims,
		s.Key,
	)
	return tok, exp
}

func (s *Service) parseRewardsDeviceToken(raw string) (account string, pid uint64, ok bool) {
	if s.Key == nil || raw == "" {
		return "", 0, false
	}
	claims, err := token.ParseJWT(raw, &s.Key.PublicKey)
	if err != nil {
		return "", 0, false
	}
	if httpx.Str(claims, "iss") != rewardsTokenIssuer ||
		httpx.Str(claims, "typ") != rewardsTokenType ||
		httpx.Str(claims, "scope") != rewardsTokenScope {
		return "", 0, false
	}
	exp, hasExp := claims["exp"].(float64)
	if !hasExp || int64(exp) <= time.Now().Unix() {
		return "", 0, false
	}
	sub := httpx.Str(claims, "sub")
	if sub == "" {
		return "", 0, false
	}
	if pStr := httpx.Str(claims, "pid"); pStr != "" {
		pid, _ = strconv.ParseUint(pStr, 10, 64)
	}
	return sub, pid, true
}

func (s *Service) rewardsIdentity(r *http.Request) (account string, pid uint64, reason string) {
	account, pid, reason = s.lobbyIdentity(r)
	if account != "" || reason == "locked" || reason == "header_mismatch" {
		return account, pid, reason
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if raw, ok := strings.CutPrefix(auth, "Bearer "); ok {
		raw = strings.TrimSpace(raw)
		if sub, tpid, valid := s.parseRewardsDeviceToken(raw); valid {
			if s.Locks != nil && s.Locks.AccountLock(sub) != "" {
				return "", 0, "locked"
			}
			return sub, tpid, ""
		}
		return "", 0, "bad_token"
	}
	return "", 0, reason
}

func (s *Service) rewardsMintDeviceTokenHandler(w http.ResponseWriter, r *http.Request) {
	account, pid, reason := s.lobbyIdentity(r)
	if account == "" {
		writeChatAuthErr(w, reason)
		return
	}
	tok, exp := s.mintRewardsDeviceToken(account, pid)
	if tok == "" {
		httpx.APIErr(w, http.StatusServiceUnavailable, "rewards unavailable")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rewardsDeviceTokenDTO{
		Token:     tok,
		ExpiresAt: exp.Format(time.RFC3339),
		AccountID: account,
	})
}

func (s *Service) rewardsHTTPClient() *http.Client {
	if s.RewardsHTTP != nil {
		return s.RewardsHTTP
	}
	return &http.Client{Timeout: 8 * time.Second}
}

func (s *Service) callRewards(ctx context.Context, method, upstreamPath, rawQuery, account, idemKey string, body []byte) (*http.Response, error) {
	base := strings.TrimRight(s.RewardsURL, "/")
	target := base + upstreamPath
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	var rd io.Reader
	if len(body) > 0 {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return nil, err
	}
	if account != "" {
		req.Header.Set("X-Internal-Key", s.RewardsKey)
		req.Header.Set("X-OpenPak-Account", account)
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	return s.rewardsHTTPClient().Do(req)
}

func (s *Service) rewardsProxyJSON(w http.ResponseWriter, r *http.Request, method, upstreamPath, rawQuery string, body []byte) {
	account, _, reason := s.rewardsIdentity(r)
	if account == "" {
		writeChatAuthErr(w, reason)
		return
	}
	resp, err := s.callRewards(r.Context(), method, upstreamPath, rawQuery, account, r.Header.Get("Idempotency-Key"), body)
	if err != nil {
		log.Printf("[nso] rewards %s %s failed: %v", method, upstreamPath, redact.Err(err))
		httpx.APIErr(w, http.StatusServiceUnavailable, "rewards unavailable")
		return
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		httpx.APIErr(w, http.StatusBadGateway, "rewards read error")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if resp.StatusCode == http.StatusNoContent {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json"
	}
	w.Header().Set("Content-Type", ct)
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		w.Header().Set("Retry-After", ra)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(raw)
}

func (s *Service) rewardsCatalogPaged(w http.ResponseWriter, r *http.Request, upstreamPath string, includeFacets bool) {
	account, _, reason := s.rewardsIdentity(r)
	if account == "" {
		writeChatAuthErr(w, reason)
		return
	}
	resp, err := s.callRewards(r.Context(), http.MethodGet, upstreamPath, "", account, "", nil)
	if err != nil {
		log.Printf("[nso] rewards %s failed: %v", upstreamPath, redact.Err(err))
		httpx.APIErr(w, http.StatusServiceUnavailable, "rewards unavailable")
		return
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		httpx.APIErr(w, http.StatusBadGateway, "rewards read error")
		return
	}
	if resp.StatusCode != http.StatusOK {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(raw)
		return
	}

	var parsed rewardsCatalogRaw
	if err := json.Unmarshal(raw, &parsed); err != nil {
		httpx.APIErr(w, http.StatusBadGateway, "rewards decode error")
		return
	}

	q := r.URL.Query()
	wantKind := strings.TrimSpace(strings.ToLower(q.Get("kind")))
	wantGame := strings.TrimSpace(strings.ToLower(q.Get("game")))
	wantSearch := strings.TrimSpace(strings.ToLower(q.Get("q")))
	affordableOnly := q.Get("affordable") == "1" || q.Get("affordable") == "true"
	hideOwned := q.Get("hide_owned") == "1" || q.Get("hide_owned") == "true"

	page := 1
	if v, err := strconv.Atoi(q.Get("page")); err == nil && v > 0 {
		page = v
	}
	limit := rewardsDefaultLimit
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 {
		if v > rewardsMaxLimit {
			v = rewardsMaxLimit
		}
		limit = v
	}

	kindCounts := map[string]int{}
	gameCounts := map[string]int{}
	filtered := make([]map[string]any, 0, len(parsed.Items))

	for _, it := range parsed.Items {
		kind := strings.ToLower(httpx.Str(it, "kind"))
		gameID := ""
		if gm, ok := it["game"].(map[string]any); ok {
			gameID = strings.ToLower(httpx.Str(gm, "game_id"))
		}
		if includeFacets {
			if kind != "" {
				kindCounts[kind]++
			}
			if gameID != "" {
				gameCounts[gameID]++
			}
		}

		if wantKind != "" && kind != wantKind {
			continue
		}
		if wantGame != "" && gameID != wantGame {
			continue
		}
		if affordableOnly {
			aff, _ := it["affordable"].(bool)
			if !aff {
				continue
			}
		}
		if hideOwned {
			owned, _ := it["owned"].(bool)
			if owned {
				continue
			}
		}
		if wantSearch != "" {
			name := strings.ToLower(httpx.Str(it, "name"))
			desc := strings.ToLower(httpx.Str(it, "description"))
			id := strings.ToLower(httpx.Str(it, "id"))
			if !strings.Contains(name, wantSearch) && !strings.Contains(desc, wantSearch) && !strings.Contains(id, wantSearch) {
				continue
			}
		}
		filtered = append(filtered, it)
	}

	total := len(filtered)
	pages := (total + limit - 1) / limit
	if pages == 0 {
		pages = 1
	}
	if page > pages {
		page = pages
	}
	start := (page - 1) * limit
	end := start + limit
	if start > total {
		start = total
	}
	if end > total {
		end = total
	}

	out := rewardsPagedDTO{
		Items: filtered[start:end],
		Total: total,
		Page:  page,
		Limit: limit,
		Pages: pages,
	}
	if includeFacets {
		out.Kinds = sortedFacets(kindCounts)
		out.Games = sortedFacets(gameCounts)
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, out)
}

func sortedFacets(counts map[string]int) []rewardsFacetDTO {
	res := make([]rewardsFacetDTO, 0, len(counts))
	for k, c := range counts {
		res = append(res, rewardsFacetDTO{ID: k, Count: c})
	}
	sort.Slice(res, func(i, j int) bool {
		if res[i].Count != res[j].Count {
			return res[i].Count > res[j].Count
		}
		return res[i].ID < res[j].ID
	})
	return res
}

func (s *Service) rewardsItemPreview(w http.ResponseWriter, r *http.Request, itemID string) {
	maxDim := rewardsDefPreviewSz
	if v, err := strconv.Atoi(r.URL.Query().Get("size")); err == nil && v >= 64 {
		if v > rewardsMaxPreviewSz {
			v = rewardsMaxPreviewSz
		}
		maxDim = v
	}

	resp, err := s.callRewards(r.Context(), http.MethodGet, "/v1/items/"+url.PathEscape(itemID)+"/preview", "", "", "", nil)
	if err != nil {
		log.Printf("[nso] rewards preview %s failed: %v", redact.IDs(itemID), redact.Err(err))
		httpx.APIErr(w, http.StatusServiceUnavailable, "rewards unavailable")
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		w.WriteHeader(resp.StatusCode)
		return
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}

	ct := resp.Header.Get("Content-Type")
	outBytes, outCT := downscalePreview(raw, ct, maxDim)
	w.Header().Set("Content-Type", outCT)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	if etag := resp.Header.Get("ETag"); etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(outBytes)
}

// downscalePreview shrinks oversized PNG/JPEG artwork to fit within maxDim x maxDim
// so Switch Library Applet RAM stays low; images already small or in other formats pass through.
func downscalePreview(raw []byte, origCT string, maxDim int) ([]byte, string) {
	img, format, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		if origCT == "" {
			origCT = http.DetectContentType(raw)
		}
		return raw, origCT
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || (w <= maxDim && h <= maxDim && len(raw) <= 64*1024) {
		if origCT == "" {
			if format == "jpeg" {
				origCT = "image/jpeg"
			} else {
				origCT = "image/png"
			}
		}
		return raw, origCT
	}

	nw, nh := w, h
	if w > maxDim || h > maxDim {
		if w >= h {
			nw = maxDim
			nh = max(1, (h*maxDim+w/2)/w)
		} else {
			nh = maxDim
			nw = max(1, (w*maxDim+h/2)/h)
		}
	}

	dst := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	hasAlpha := false
	for y := 0; y < nh; y++ {
		sy := b.Min.Y + (y*h)/nh
		for x := 0; x < nw; x++ {
			sx := b.Min.X + (x*w)/nw
			c := color.NRGBAModel.Convert(img.At(sx, sy)).(color.NRGBA)
			if c.A < 250 {
				hasAlpha = true
			}
			dst.SetNRGBA(x, y, c)
		}
	}

	var buf bytes.Buffer
	if hasAlpha {
		if err := png.Encode(&buf, dst); err == nil {
			return buf.Bytes(), "image/png"
		}
	} else {
		if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 84}); err == nil {
			return buf.Bytes(), "image/jpeg"
		}
	}
	if origCT == "" {
		origCT = "image/png"
	}
	return raw, origCT
}
