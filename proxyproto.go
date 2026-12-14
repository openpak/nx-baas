package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Optional PROXY protocol (v1 text and v2 binary) unwrap for connections arriving
// through Traefik's SNI-passthrough TCP router.
//
// Only private, loopback, or link-local peers (Traefik / local proxies) are trusted
// to supply a PROXY header. Public peers and headerless streams (direct connections,
// health checks, or deployments before Traefik enables proxyProtocol) pass through
// untouched. Header parsing is deferred to the connection's own goroutine (on the
// first RemoteAddr or Read call) so a slow peer never stalls Accept.

const (
	proxyHeaderWait   = 3 * time.Second
	proxyV2MaxPayload = 4096
)

var proxyV2Sig = []byte("\r\n\r\n\x00\r\nQUIT\n")

type proxyListener struct{ net.Listener }

func (l proxyListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if !isTrustedProxyPeer(c.RemoteAddr()) {
		return c, nil
	}
	return &proxiedConn{Conn: c, r: bufio.NewReader(c)}, nil
}

func isTrustedProxyPeer(addr net.Addr) bool {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok || tcp.IP == nil {
		return false
	}
	return tcp.IP.IsLoopback() || tcp.IP.IsPrivate() || tcp.IP.IsLinkLocalUnicast()
}

type proxiedConn struct {
	net.Conn
	r            *bufio.Reader
	once         sync.Once
	remote       *net.TCPAddr
	err          error
	mu           sync.Mutex
	readDeadline time.Time
}

func (c *proxiedConn) init() {
	c.once.Do(func() {
		c.mu.Lock()
		saved := c.readDeadline
		c.mu.Unlock()

		_ = c.Conn.SetReadDeadline(time.Now().Add(proxyHeaderWait))
		c.remote, c.err = readProxyHeader(c.r)
		_ = c.Conn.SetReadDeadline(saved)
	})
}

func (c *proxiedConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.readDeadline = t
	c.mu.Unlock()
	return c.Conn.SetDeadline(t)
}

func (c *proxiedConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.readDeadline = t
	c.mu.Unlock()
	return c.Conn.SetReadDeadline(t)
}

func (c *proxiedConn) Read(b []byte) (int, error) {
	c.init()
	if c.err != nil {
		return 0, c.err
	}
	return c.r.Read(b)
}

func (c *proxiedConn) RemoteAddr() net.Addr {
	c.init()
	if c.remote != nil {
		return c.remote
	}
	return c.Conn.RemoteAddr()
}

// readProxyHeader consumes a PROXY v1 or v2 header if one starts the stream.
// Returns (nil, nil) when no header is present (the peeked bytes stay buffered
// for TLS/HTTP) or for LOCAL/UNKNOWN health-check headers.
func readProxyHeader(br *bufio.Reader) (*net.TCPAddr, error) {
	first, err := br.Peek(1)
	if err != nil {
		return nil, err
	}
	switch first[0] {
	case 'P':
		return readProxyV1(br)
	case '\r':
		return readProxyV2(br)
	}
	return nil, nil
}

func readProxyV1(br *bufio.Reader) (*net.TCPAddr, error) {
	head, err := br.Peek(6)
	if err != nil || string(head) != "PROXY " {
		return nil, nil
	}
	var line []byte
	for len(line) < 108 { // spec maximum including CRLF
		b, err := br.ReadByte()
		if err != nil {
			return nil, err
		}
		line = append(line, b)
		if b == '\n' {
			break
		}
	}
	if len(line) == 0 || line[len(line)-1] != '\n' {
		return nil, errors.New("proxy: v1 header too long")
	}
	f := strings.Fields(strings.TrimSpace(string(line)))
	if len(f) >= 2 && f[1] == "UNKNOWN" {
		return nil, nil
	}
	if len(f) != 6 || (f[1] != "TCP4" && f[1] != "TCP6") {
		return nil, errors.New("proxy: malformed v1 header")
	}
	ip := net.ParseIP(f[2])
	port, perr := strconv.Atoi(f[4])
	if ip == nil || perr != nil || port < 0 || port > 65535 {
		return nil, errors.New("proxy: malformed v1 address")
	}
	return &net.TCPAddr{IP: ip, Port: port}, nil
}

func readProxyV2(br *bufio.Reader) (*net.TCPAddr, error) {
	head, err := br.Peek(16)
	if err != nil || !bytes.Equal(head[:12], proxyV2Sig) {
		return nil, nil
	}
	n := int(binary.BigEndian.Uint16(head[14:16]))
	if n > proxyV2MaxPayload {
		return nil, errors.New("proxy: v2 header too large")
	}
	buf := make([]byte, 16+n)
	if _, err := io.ReadFull(br, buf); err != nil {
		return nil, err
	}
	verCmd, fam, body := buf[12], buf[13], buf[16:]
	if verCmd>>4 != 2 {
		return nil, errors.New("proxy: unknown v2 version")
	}
	switch verCmd & 0x0F {
	case 0: // LOCAL (health check)
		return nil, nil
	case 1: // PROXY
	default:
		return nil, errors.New("proxy: unknown v2 command")
	}
	switch fam >> 4 {
	case 1: // AF_INET: src(4) dst(4) srcport(2) dstport(2)
		if len(body) < 12 {
			return nil, errors.New("proxy: short v2 inet header")
		}
		return &net.TCPAddr{
			IP:   net.IP(append([]byte(nil), body[0:4]...)),
			Port: int(binary.BigEndian.Uint16(body[8:10])),
		}, nil
	case 2: // AF_INET6: src(16) dst(16) srcport(2) dstport(2)
		if len(body) < 36 {
			return nil, errors.New("proxy: short v2 inet6 header")
		}
		return &net.TCPAddr{
			IP:   net.IP(append([]byte(nil), body[0:16]...)),
			Port: int(binary.BigEndian.Uint16(body[32:34])),
		}, nil
	}
	return nil, nil // AF_UNSPEC / AF_UNIX
}
