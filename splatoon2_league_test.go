// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nx-baas/internal/core"
)

func TestSplatoon2LeagueRankingWebview(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"game":"s2","leagues":[{"league_id":"26121906P","teams":[{"tag_id":9001,"league_type":0,"rank":1,"point":21400,"best_point":21400,"members":2,"players":["Pearl","Marina"]}]}]}`)
	}))
	defer backend.Close()
	t.Setenv("SPLATOON2_LEAGUE_URL", backend.URL)

	s := &server{Core: &core.Core{}}
	for method, status := range map[string]int{"GET": 200, "HEAD": 200, "POST": 405} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(method, "https://app.splatoon2.nintendo.net/in_app/league_match_ranking/?secret=never-reflect", nil))
		if w.Code != status {
			t.Fatalf("%s: status=%d want=%d", method, w.Code, status)
		}
		if strings.Contains(w.Body.String(), "never-reflect") {
			t.Fatalf("%s reflected query parameter", method)
		}
		if method == "GET" {
			body := w.Body.String()
			if !strings.Contains(body, "26121906P") || !strings.Contains(body, "2140.0") || !strings.Contains(body, "Pair") || !strings.Contains(body, "Pearl, Marina") {
				t.Fatalf("unexpected league html: %s", body)
			}
		} else if w.Body.Len() != 0 {
			t.Errorf("%s returned unexpected body", method)
		}
	}
}
