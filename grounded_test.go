package main

import (
	"net/http"
	"net/http/httptest"
	"nx-baas/internal/core"
	"testing"
)

func TestGroundedForwarding(t *testing.T) {
	var gotHost, gotPath string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer up.Close()

	t.Setenv("NX_GROUNDED_URL", up.URL)
	s := &server{Core: &core.Core{}}
	s.forwardersFromEnv()

	for _, host := range []string{
		"as-maine-sharedsave-prod.azurewebsites.net",
		"as-maine-playground-prod.azurewebsites.net",
	} {
		gotHost, gotPath = "", ""
		r := httptest.NewRequest(http.MethodGet, "https://"+host+"/config", nil)
		r.Host = host
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK || gotHost != host || gotPath != "/config" {
			t.Fatalf("host=%s: code=%d gotHost=%q gotPath=%q", host, rec.Code, gotHost, gotPath)
		}

		// /internal/ on forwarded hosts must be refused.
		rInt := httptest.NewRequest(http.MethodDelete, "https://"+host+"/internal/accounts/x/data", nil)
		rInt.Host = host
		recInt := httptest.NewRecorder()
		s.ServeHTTP(recInt, rInt)
		if recInt.Code != http.StatusNotFound {
			t.Fatalf("host=%s /internal/: expected 404, got %d", host, recInt.Code)
		}
	}
}
