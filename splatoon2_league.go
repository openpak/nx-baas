// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const defaultS2LeagueURL = "http://host.containers.internal:22322/api/v1/league.json"

type s2LeagueResp struct {
	Leagues []struct {
		LeagueID string `json:"league_id"`
		Teams    []struct {
			TagID      uint64   `json:"tag_id"`
			LeagueType uint8    `json:"league_type"`
			Rank       uint32   `json:"rank"`
			Point      uint32   `json:"point"`
			BestPoint  uint32   `json:"best_point"`
			Members    int      `json:"members"`
			Players    []string `json:"players"`
		} `json:"teams"`
	} `json:"leagues"`
}

func splat2LeagueURL() string {
	if v := strings.TrimSpace(os.Getenv("SPLATOON2_LEAGUE_URL")); v != "" {
		return v
	}
	return defaultS2LeagueURL
}

func isSplat2AppHost(host string) bool {
	return host == "app.splatoon2.nintendo.net" || host == "app-dd1.splatoon2.nintendo.net"
}

// serveSplat2App answers Splatoon 2's in-game League Battle rankings WebApplet
// (https://app.splatoon2.nintendo.net/in_app/league_match_ranking/...).
// Never reflects raw query strings or forwards console cookies/tokens.
func serveSplat2App(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}

	data := fetchSplat2Leagues(r.Context(), splat2LeagueURL())
	var b strings.Builder
	b.WriteString(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>OpenPak — Splatoon 2 League Rankings</title>
<style>
body{background:#121826;color:#f4f7fb;margin:32px;font:20px/1.45 sans-serif}
h1{color:#c7ff3d;margin:0 0 8px}
h2{color:#ff3d8b;margin:24px 0 8px;font-size:22px}
p.sub{color:#9fb0c7;margin:0 0 20px}
table{width:100%;border-collapse:collapse;background:#1b2438;border-radius:10px;overflow:hidden}
th,td{padding:10px 14px;text-align:left;border-bottom:1px solid #2b3854}
th{color:#c7ff3d;font-size:16px;text-transform:uppercase;letter-spacing:.04em}
.num{text-align:right;font-variant-numeric:tabular-nums}
.empty{background:#1b2438;padding:20px;border-radius:10px;color:#b8c7dc}
</style>
<h1>Splatoon 2 League Battle Rankings</h1>
<p class="sub">OpenPak live rankings (also on splat.openpak.org/splatoon2). Press B or Close to return to Inkopolis Square.</p>`)

	if data == nil || len(data.Leagues) == 0 {
		b.WriteString(`<div class="empty">No League Battle results recorded yet. Finish a Pair or Team League rotation to appear here.</div></html>`)
		_, _ = io.WriteString(w, b.String())
		return
	}

	shown := 0
	for _, lg := range data.Leagues {
		if len(lg.Teams) == 0 {
			continue
		}
		fmt.Fprintf(&b, `<h2>Rotation %s</h2><table><thead><tr><th>Rank</th><th>Mode</th><th>Team</th><th class="num">Best Power</th><th class="num">Current</th><th class="num">Players</th></tr></thead><tbody>`,
			html.EscapeString(lg.LeagueID))
		for i, tm := range lg.Teams {
			if i >= 100 {
				break
			}
			mode := "Pair"
			if tm.LeagueType == 1 || (tm.LeagueType == 0 && strings.HasSuffix(lg.LeagueID, "T")) {
				mode = "Team"
			}
			teamLabel := fmt.Sprintf("#%d", tm.TagID)
			if len(tm.Players) > 0 {
				teamLabel = html.EscapeString(strings.Join(tm.Players, ", "))
			}
			fmt.Fprintf(&b, `<tr><td>#%d</td><td>%s</td><td>%s</td><td class="num">%.1f</td><td class="num">%.1f</td><td class="num">%d</td></tr>`,
				tm.Rank, mode, teamLabel, float64(tm.BestPoint)/10.0, float64(tm.Point)/10.0, tm.Members)
		}
		b.WriteString(`</tbody></table>`)
		shown++
		if shown >= 6 {
			break
		}
	}
	if shown == 0 {
		b.WriteString(`<div class="empty">No League Battle results recorded yet.</div>`)
	}
	b.WriteString(`</html>`)
	_, _ = io.WriteString(w, b.String())
}

func fetchSplat2Leagues(ctx context.Context, endpoint string) *s2LeagueResp {
	cctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil
	}
	var out s2LeagueResp
	if err := json.NewDecoder(io.LimitReader(res.Body, 512<<10)).Decode(&out); err != nil {
		return nil
	}
	return &out
}
