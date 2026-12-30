package services

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"nx-baas/internal/httpx"
)

const installationHeader = httpx.CommunityInstallationHeader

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

func (a *CommunityAlerts) snapshot(ctx context.Context, account, installation, link string) string {
	digest := sha256.Sum256([]byte(installation))
	path := "/v1/switch/snapshot"
	payload := map[string]string{"account": account, "installation_sha256": hex.EncodeToString(digest[:])}
	if link != "" {
		path = "/v1/switch/home"
		payload["link_sha256"] = link
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://community"+path, bytes.NewReader(body))
	if err != nil {
		return ""
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := a.client.Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 52))
	if err != nil || !snapshotFormat.Match(data) {
		return ""
	}
	return string(data)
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

// Recheck the device identity at the end of the long poll. A lobby cookie
// or a normal account token can read chat but cannot request this field.
func (s *Service) writeChatEvents(w http.ResponseWriter, r *http.Request, account string, resp chatEventsResponseDTO) {
	w.Header().Set("Cache-Control", "private, no-store")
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
			signal := s.CommunityAlerts.snapshot(r.Context(), account, key, binding)
			if signal != "" && s.alertLink(r.Context(), account, pid) == link {
				resp.CommunityDM = signal
			}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}
