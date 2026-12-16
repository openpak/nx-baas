package services

import (
	"context"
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

func TestInterruptedComponent(t *testing.T) {
	proxy := NewSavesProxy("http://storage.invalid")
	for _, tc := range []struct {
		path   string
		cancel bool
		want   int
	}{
		{"/scsi/blob/2", true, 408}, {"/scsi/blob/2", false, 502}, {"/scsi/api", true, 502},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		if tc.cancel {
			cancel()
		}
		req := httptest.NewRequest("PUT", tc.path, nil).WithContext(ctx)
		w := httptest.NewRecorder()
		proxy.ErrorHandler(w, req, context.Canceled)
		cancel()
		if w.Code != tc.want {
			t.Fatal(w.Code)
		}
	}
}
