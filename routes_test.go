package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"nx-baas/internal/core"
)

// The ACNH web API is reached through the router, past the catch-all: before it was routed the
// game errored (2219-xxxx) before it ever reached NEX. A body the API cannot parse gets its own
// refusal, never the catch-all's 404 {}.
func TestAcbaaHostIsRoutedToTheACNHAPI(t *testing.T) {
	s := &server{Core: &core.Core{}}
	r := httptest.NewRequest("POST", "https://api.hac.lp1.acbaa.srv.nintendo.net/api/v1/lands", strings.NewReader("\xc1"))
	r.Header.Set("Content-Type", "application/x-msgpack")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "msgpack") {
		t.Fatalf("acbaa host answered %d %q: it did not reach the ACNH API", w.Code, w.Body)
	}
}

func TestPokemonNews(t *testing.T) {
	s := &server{Core: &core.Core{}}
	for method, status := range map[string]int{"GET": 200, "HEAD": 200, "POST": 405} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(method, "https://news-lp1.pokemon-home.com/1.0.0/login?lang=private-value", nil))
		if w.Code != status || w.Header().Get("Location") != "" || strings.Contains(w.Body.String(), "private-value") {
			t.Fatalf("%s: status=%d headers=%v", method, w.Code, w.Header())
		}
		if method == "GET" {
			if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(w.Body.String(), "OpenPak News") {
				t.Fatal("missing news page")
			}
		} else if w.Body.Len() != 0 {
			t.Errorf("%s returned a body", method)
		}
	}
}
