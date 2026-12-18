package gameapi

import (
	"encoding/json"
	"net/http"
	"nx-baas/internal/httpx"
	"strconv"
	"strings"
)

// acbaaInternal serves read-only Animal Crossing catalog endpoints for
// OpenCrossing, guarded by the shared internal key:
//
//	GET /internal/acbaa/catalog
//	GET /internal/acbaa/blobs/{design|resort}/{id}/{part}
func (s *Service) acbaaInternal(w http.ResponseWriter, r *http.Request) {
	if !identityAuth(w, r) {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.Acbaa == nil {
		httpx.APIErr(w, http.StatusServiceUnavailable, "acbaa unavailable")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/internal/acbaa/")
	switch {
	case rest == "catalog":
		snap := s.Acbaa.Catalog()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(snap)
		}
	case strings.HasPrefix(rest, "blobs/"):
		rel := strings.TrimPrefix(rest, "blobs/")
		data, ok, err := s.Acbaa.ReadPublicBlob(rel)
		if err != nil {
			httpx.APIErr(w, http.StatusInternalServerError, "blob read failed")
			return
		}
		if !ok {
			httpx.APIErr(w, http.StatusNotFound, "blob not found")
			return
		}
		ct := http.DetectContentType(data)
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
	default:
		httpx.APIErr(w, http.StatusNotFound, "not found")
	}
}
