package services

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"nx-baas/internal/httpx"
)

const installationHeader = httpx.CommunityInstallationHeader

const (
	homeLampReceiver = "home"
	homeLampName     = "lhub_lamp"
)

// Official Nintendo Switch Account/eShop ISO-3166-1 alpha-2 country codes (53,
// well below qlaunch's 196-code parser cap). qlaunch matches against any linked
// console profile's local cached country code before lighting RdtBtnLR's L_New dot.
var homeChatLampCountries = []string{
	"AE", "AR", "AT", "AU", "BE", "BG", "BR", "CA", "CH", "CL",
	"CO", "CY", "CZ", "DE", "DK", "EE", "ES", "FI", "FR", "GB",
	"GR", "HK", "HR", "HU", "IE", "IL", "IT", "JP", "KR", "LT",
	"LU", "LV", "MT", "MX", "MY", "NL", "NO", "NZ", "PE", "PH",
	"PL", "PT", "RO", "RU", "SA", "SE", "SG", "SI", "SK", "TH",
	"TW", "US", "ZA",
}

func homeChatLampPayload(country string) string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	uuid := fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])

	codes := make([]string, 0, len(homeChatLampCountries)+1)
	seen := make(map[string]struct{}, len(homeChatLampCountries)+1)
	if cc := strings.ToUpper(strings.TrimSpace(country)); len(cc) == 2 &&
		cc[0] >= 'A' && cc[0] <= 'Z' && cc[1] >= 'A' && cc[1] <= 'Z' {
		codes = append(codes, cc)
		seen[cc] = struct{}{}
	}
	for _, cc := range homeChatLampCountries {
		if _, ok := seen[cc]; !ok {
			codes = append(codes, cc)
			seen[cc] = struct{}{}
		}
	}
	raw, _ := json.Marshal(struct {
		UUID                string   `json:"uuid"`
		CountryCodes        []string `json:"country_codes"`
		NSOMembershipStatus string   `json:"nso_membership_status"`
	}{
		UUID:                uuid,
		CountryCodes:        codes,
		NSOMembershipStatus: "all",
	})
	return string(raw)
}

func (s *Service) pushHomeChatLamp(pid uint64) {
	if s.Penne == nil || s.Store == nil || pid == 0 {
		return
	}
	player := s.Store.UserByPID(pid)
	if player == nil || player.ID == "" {
		return
	}
	s.Penne.DeviceMessage(player.ID, homeLampName, homeLampReceiver, homeChatLampPayload(player.Country))
}

var installationFormat = regexp.MustCompile("^[0-9a-f]{64}$")
var snapshotFormat = regexp.MustCompile("^[0-9a-f]{32}:[0-9a-f]{16}:[01]$")

// CommunityAlerts reads a current authorization decision over a private socket.
// Only the installation digest crosses the socket. The provider owns consent,
// revocation, Fluxer eligibility and suppression of read, blocked or muted DMs.
type CommunityAlerts struct{ client *http.Client }

func NewCommunityAlerts(socket string) *CommunityAlerts {
	if !filepath.IsAbs(socket) {
		return nil
	}
	return &CommunityAlerts{client: &http.Client{
		Timeout:       500 * time.Millisecond,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
			DisableCompression: true, MaxConnsPerHost: 16, IdleConnTimeout: 30 * time.Second,
			MaxResponseHeaderBytes: 4096,
		},
	}}
}

func (a *CommunityAlerts) snapshot(ctx context.Context, account, installation, link string, rich bool) (string, *communityPreview) {
	digest := sha256.Sum256([]byte(installation))
	path := "/v1/switch/snapshot"
	payload := map[string]string{"account": account, "installation_sha256": hex.EncodeToString(digest[:])}
	if link != "" {
		path = "/v1/switch/home"
		if rich {
			payload["preview"] = "1"
		}
		payload["link_sha256"] = link
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://community"+path, bytes.NewReader(body))
	if err != nil {
		return "", nil
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := a.client.Do(req)
	if err != nil {
		return "", nil
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", nil
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 2049))
	if err != nil || len(data) > 2048 {
		return "", nil
	}
	if snapshotFormat.Match(data) {
		return string(data), nil
	}
	var detail struct{ Signal, Name, Text, Avatar string }
	if link == "" || !rich || json.Unmarshal(data, &detail) != nil || !snapshotFormat.MatchString(detail.Signal) ||
		!strings.HasSuffix(detail.Signal, ":1") || len(detail.Avatar) != 16 || detail.Name == "" || len(detail.Name) > 192 || len(detail.Text) > 384 {
		return "", nil
	}
	avatar, err := strconv.ParseUint(detail.Avatar, 16, 64)
	if err != nil {
		return "", nil
	}
	return detail.Signal, &communityPreview{Name: detail.Name, Text: detail.Text, Avatar: avatar}
}

// The cached account mapping can survive an unlink and relink to the same
// player. Bind only the optional alert capability to the active link epoch.
func (s *Service) alertLink(ctx context.Context, account string, pid uint64) string {
	if s.CommunityAlerts == nil || s.Store == nil || pid == 0 || account == "" {
		return ""
	}
	links, ok := s.Acct.(interface {
		CommunityLink(context.Context, string, string) string
	})
	if !ok {
		return ""
	}
	player := s.Store.UserByPID(pid)
	if player == nil || player.ID == "" || player.PID != pid {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	link := links.CommunityLink(ctx, account, player.ID)
	if link == "" || ctx.Err() != nil {
		return ""
	}
	digest := sha256.Sum256([]byte("switch-alert-link-v1\x00" + link))
	return hex.EncodeToString(digest[:])
}

func (s *Service) communityAlert(r *http.Request, account string) (string, *communityPreview) {
	keys := r.Header.Values(installationHeader)
	auth := r.Header.Values("Authorization")
	if s.CommunityAlerts != nil && len(keys) == 1 && installationFormat.MatchString(strings.TrimPrefix(keys[0], "home-")) &&
		len(auth) == 1 && strings.HasPrefix(auth[0], "Bearer ") && s.Locks != nil && s.Locks.Src() != nil {
		sub, pid, link, valid := s.parseChatDeviceToken(strings.TrimPrefix(auth[0], "Bearer "))
		if valid && link != "" && sub == account && s.Locks.Src().AccountFor(pid) == account &&
			s.Locks.AccountLock(account) == "" && s.alertLink(r.Context(), account, pid) == link {
			key, home := strings.CutPrefix(keys[0], "home-")
			var binding string
			if home {
				binding = link
			}
			rich := home && r.Header.Get("X-OpenPak-Chat-Preview") == "1"
			signal, preview := s.CommunityAlerts.snapshot(r.Context(), account, key, binding, rich)
			if signal != "" && s.alertLink(r.Context(), account, pid) == link {
				if home && strings.HasSuffix(signal, ":1") {
					s.pushHomeChatLamp(pid)
				}
				return signal, preview
			}
		}
	}
	return "", nil
}

// Recheck the device identity at the end of the long poll. A lobby cookie
// or a normal account token can read chat but cannot request this field.
func (s *Service) writeChatEvents(w http.ResponseWriter, r *http.Request, account string, resp chatEventsResponseDTO) {
	w.Header().Set("Cache-Control", "private, no-store")
	if resp.CommunityDM == "" {
		resp.CommunityDM, resp.CommunityPreview = s.communityAlert(r, account)
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}
