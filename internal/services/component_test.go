package services

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

type deadlineWriter struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (w *deadlineWriter) SetReadDeadline(t time.Time) error { w.deadline = t; return nil }
func TestComponentDeadline(t *testing.T) {
	w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	reader := &componentReader{ReadCloser: io.NopCloser(strings.NewReader("component")), controller: http.NewResponseController(w)}
	if b, err := io.ReadAll(reader); err != nil || string(b) != "component" || !w.deadline.IsZero() {
		t.Fatal("failed to drain or reset deadline")
	}
	proxy := NewSavesProxy("http://storage.invalid")
	req := httptest.NewRequest("PUT", "/scsi/blob/1", nil)
	proxy.ErrorHandler(w, req, os.ErrDeadlineExceeded)
	if w.Code != 408 {
		t.Fatal(w.Code)
	}
}
