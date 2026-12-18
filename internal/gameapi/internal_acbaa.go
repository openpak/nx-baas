package gameapi

import (
	"encoding/json"
	"net/http"
	"nx-baas/internal/acbaa"
	"nx-baas/internal/httpx"
	"strconv"
	"strings"
)

// acbaaInternal serves internal Animal Crossing endpoints guarded by the shared
// internal key:
//
//	GET  /internal/acbaa/catalog
//	GET  /internal/acbaa/blobs/{design|resort}/{id}/{part}
//	POST /internal/acbaa/gift-drops
//	GET  /internal/acbaa/gift-drops/{event_id}
func (s *Service) acbaaInternal(w http.ResponseWriter, r *http.Request) {
	if !identityAuth(w, r) {
		return
	}
	if s.Acbaa == nil {
		httpx.APIErr(w, http.StatusServiceUnavailable, "acbaa unavailable")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/internal/acbaa/")
	switch {
	case rest == "gift-drops":
		if r.Method != http.MethodPost {
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req acbaa.GiftDropRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			httpx.APIErr(w, http.StatusBadRequest, "bad json: "+err.Error())
			return
		}
		res, err := s.Acbaa.DeliverGiftDrop(r.Context(), req)
		if err != nil {
			httpx.APIErr(w, http.StatusBadRequest, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(res)
	case strings.HasPrefix(rest, "gift-drops/"):
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		eventID := strings.TrimPrefix(rest, "gift-drops/")
		view, ok := s.Acbaa.GiftDropStatus(eventID)
		if !ok {
			httpx.APIErr(w, http.StatusNotFound, "gift drop not found")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(view)
		}
	case rest == "catalog":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		snap := s.Acbaa.Catalog()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(snap)
		}
	case strings.HasPrefix(rest, "blobs/"):
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			httpx.APIErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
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
