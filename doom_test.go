package main

import (
	"net/http"
	"net/http/httptest"
	"nx-baas/internal/core"
	"strings"
	"testing"
)

func TestDoomForward(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"platform":{"code":2000,"response":{}}}`))
	}))
	defer upstream.Close()

	t.Setenv("NX_DOOM_URL", upstream.URL)
	s := &server{Core: &core.Core{}}
	s.forwardersFromEnv()

	for _, host := range []string{"api.bethesda.net", "ugcmods.bethesda.net"} {
		r := httptest.NewRequest(http.MethodGet, "https://"+host+"/ugcmods/v2/curated", nil)
		r.Host = host
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"code":2000`) {
			t.Fatalf("%s did not forward: status=%d body=%s", host, w.Code, w.Body.String())
		}
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}

	// Console hosts must never reach /internal/ routes on open-doom.
	r := httptest.NewRequest(http.MethodGet, "https://api.bethesda.net/internal/accounts/foo/data", nil)
	r.Host = "api.bethesda.net"
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound || calls != 2 {
		t.Fatalf("/internal/ was not blocked: status=%d calls=%d", w.Code, calls)
	}
}
