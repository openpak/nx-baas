package main

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/json"
	"math/big"
	"net"
	"net/http"
	"nx-baas/internal/core"
	"testing"
	"time"
)

func buildProxyV2TCP4(srcIP net.IP, srcPort uint16, dstIP net.IP, dstPort uint16) []byte {
	var b bytes.Buffer
	b.Write(proxyV2Sig)
	b.WriteByte(0x21) // version 2, PROXY
	b.WriteByte(0x11) // AF_INET, STREAM
	_ = binary.Write(&b, binary.BigEndian, uint16(12))
	b.Write(srcIP.To4())
	b.Write(dstIP.To4())
	_ = binary.Write(&b, binary.BigEndian, srcPort)
	_ = binary.Write(&b, binary.BigEndian, dstPort)
	return b.Bytes()
}

func buildProxyV2TCP6(srcIP net.IP, srcPort uint16, dstIP net.IP, dstPort uint16) []byte {
	var b bytes.Buffer
	b.Write(proxyV2Sig)
	b.WriteByte(0x21) // version 2, PROXY
	b.WriteByte(0x21) // AF_INET6, STREAM
	_ = binary.Write(&b, binary.BigEndian, uint16(36))
	b.Write(srcIP.To16())
	b.Write(dstIP.To16())
	_ = binary.Write(&b, binary.BigEndian, srcPort)
	_ = binary.Write(&b, binary.BigEndian, dstPort)
	return b.Bytes()
}

func testSelfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "api.hac.lp1.ctest.srv.nintendo.net"},
		DNSNames:     []string{"api.hac.lp1.ctest.srv.nintendo.net"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// TestProxyProtocolNetdiagTLS verifies the full Traefik SNI-passthrough path:
// proxyListener -> http.Server.ServeTLS -> /v1/ip returns the console's real WAN IP
// for PROXY v2 and v1, and still works without a PROXY header (zero-downtime rollout).
func TestProxyProtocolNetdiagTLS(t *testing.T) {
	s := &server{Core: &core.Core{}}
	cert := testSelfSignedCert(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler:   http.HandlerFunc(s.consoleSvc().Netdiag),
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
	}
	go srv.ServeTLS(proxyListener{ln}, "", "")
	t.Cleanup(func() { _ = srv.Close() })

	call := func(prefix []byte) string {
		t.Helper()
		raw, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if len(prefix) > 0 {
			if _, err := raw.Write(prefix); err != nil {
				raw.Close()
				t.Fatal(err)
			}
		}
		tr := &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			Dial: func(_, _ string) (net.Conn, error) {
				return raw, nil
			},
		}
		defer tr.CloseIdleConnections()
		req, _ := http.NewRequest("GET", "https://api.hac.lp1.ctest.srv.nintendo.net/v1/ip", nil)
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatalf("roundtrip failed: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return body["global_ip"]
	}

	// PROXY v2 IPv4: reports the console's real public IP, not loopback/Traefik.
	v2 := buildProxyV2TCP4(net.ParseIP("198.51.100.42"), 54321, net.ParseIP("145.241.199.19"), 443)
	if got := call(v2); got != "198.51.100.42" {
		t.Fatalf("v2 IPv4 global_ip = %q, want 198.51.100.42", got)
	}

	// PROXY v2 IPv6.
	v2v6 := buildProxyV2TCP6(net.ParseIP("2001:db8::7"), 54322, net.ParseIP("2001:db8::1"), 443)
	if got := call(v2v6); got != "2001:db8::7" {
		t.Fatalf("v2 IPv6 global_ip = %q, want 2001:db8::7", got)
	}

	// PROXY v1 TCP4.
	if got := call([]byte("PROXY TCP4 203.0.113.9 145.241.199.19 51234 443\r\n")); got != "203.0.113.9" {
		t.Fatalf("v1 TCP4 global_ip = %q, want 203.0.113.9", got)
	}

	// PROXY v2 LOCAL (health check) keeps peer's own address.
	local := append(append([]byte{}, proxyV2Sig...), 0x20, 0x00, 0x00, 0x00)
	if got := call(local); got != "127.0.0.1" {
		t.Fatalf("v2 LOCAL global_ip = %q, want 127.0.0.1", got)
	}

	// Headerless TLS (before Traefik enables proxyProtocol) still works seamlessly.
	if got := call(nil); got != "127.0.0.1" {
		t.Fatalf("headerless global_ip = %q, want 127.0.0.1", got)
	}
}

// TestProxyListenerNoAcceptHeadOfLine verifies that an idle peer never stalls Accept
// for other incoming connections.
func TestProxyListenerNoAcceptHeadOfLine(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pl := proxyListener{ln}
	defer pl.Close()

	stalled, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()

	c1, err := pl.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()

	fast, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer fast.Close()
	_, _ = fast.Write(buildProxyV2TCP4(net.ParseIP("198.51.100.77"), 40000, net.ParseIP("145.241.199.19"), 443))

	start := time.Now()
	c2, err := pl.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if got := c2.RemoteAddr().String(); got != "198.51.100.77:40000" {
		t.Fatalf("c2 RemoteAddr = %q, want 198.51.100.77:40000", got)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Accept blocked on stalled peer (%v)", elapsed)
	}
}

func TestIsTrustedProxyPeer(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"127.0.0.1", true},
		{"::1", true},
		{"10.89.2.96", true},
		{"172.16.0.1", true},
		{"192.168.1.1", true},
		{"169.254.1.1", true},
		{"198.51.100.1", false},
		{"145.241.199.19", false},
		{"2001:db8::1", false},
	}
	for _, tc := range cases {
		got := isTrustedProxyPeer(&net.TCPAddr{IP: net.ParseIP(tc.ip), Port: 1234})
		if got != tc.want {
			t.Errorf("isTrustedProxyPeer(%s) = %v, want %v", tc.ip, got, tc.want)
		}
	}
}

func TestReadProxyHeaderErrorsAndPassThrough(t *testing.T) {
	// Malformed v1
	if _, err := readProxyHeader(bufio.NewReader(bytes.NewBufferString("PROXY TCP4 badip 1.1.1.1 1 2\r\n"))); err == nil {
		t.Fatal("expected error for malformed v1 ip")
	}
	// v1 UNKNOWN -> nil addr, nil error
	addr, err := readProxyHeader(bufio.NewReader(bytes.NewBufferString("PROXY UNKNOWN\r\nhello")))
	if err != nil || addr != nil {
		t.Fatalf("v1 UNKNOWN = (%v, %v), want (nil, nil)", addr, err)
	}
	// HTTP POST starts with 'P' but is not "PROXY " -> untouched
	br := bufio.NewReader(bytes.NewBufferString("POST /v1/ip HTTP/1.1\r\n"))
	addr, err = readProxyHeader(br)
	if err != nil || addr != nil {
		t.Fatalf("POST pass-through = (%v, %v), want (nil, nil)", addr, err)
	}
	line, _ := br.ReadString('\n')
	if line != "POST /v1/ip HTTP/1.1\r\n" {
		t.Fatalf("POST bytes corrupted: %q", line)
	}
	// Oversized v2 payload rejected
	big := append(append([]byte{}, proxyV2Sig...), 0x21, 0x11, 0xFF, 0xFF)
	if _, err := readProxyHeader(bufio.NewReader(bytes.NewReader(big))); err == nil {
		t.Fatal("expected error for oversized v2 header")
	}
	// Unknown v2 command rejected
	badCmd := append(append([]byte{}, proxyV2Sig...), 0x22, 0x11, 0x00, 0x00)
	if _, err := readProxyHeader(bufio.NewReader(bytes.NewReader(badCmd))); err == nil {
		t.Fatal("expected error for unknown v2 command")
	}
}
