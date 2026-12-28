package httpx

import (
	"bytes"
	"log"
	"net/http/httptest"
	"nx-baas/redact"
	"strings"
	"testing"
)

func TestCommunityInstallationNeverLogged(t *testing.T) {
	prev, output := redact.Bodies, log.Writer()
	defer func() { redact.Bodies = prev; log.SetOutput(output) }()
	var b bytes.Buffer
	log.SetOutput(&b)
	r := httptest.NewRequest("GET", "https://example.test/", nil)
	key := strings.Repeat("cd", 32)
	r.Header.Set(CommunityInstallationHeader, key)
	for _, trace := range []bool{false, true} {
		redact.Bodies = trace
		Dump(r, nil, "test")
		if b.Len() == 0 || strings.Contains(b.String(), key) {
			t.Fatal("unexpected installation log")
		}
		b.Reset()
	}
}
