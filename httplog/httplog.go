// Package httplog (a copy of nx-common/httplog: nx-baas does not consume nx-common) writes one access line per HTTP request:
//
//	[prefix] http <method> <host> <path> -> <status> <duration>ms
//
// The query string, headers, cookies and bodies are never logged: they carry tokens, ids and
// device certificates. The status writer keeps http.Flusher, http.Hijacker and http.Pusher
// working (HTTP/2 push, websockets, streaming), and exposes Unwrap for http.ResponseController.
package httplog

import (
	"bufio"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Options tunes Wrap. The zero value logs the raw path and no user agent.
type Options struct {
	// Path rewrites the path before it is logged (id masking). nil logs it as is.
	Path func(path string) string
	// UserAgent, when set, appends ` ua=%q` of its result. Give it a redacting function.
	UserAgent func(ua string) string
	// Skip reports paths that are not logged (health checks, noisy polling). nil skips /healthz.
	Skip func(path string) bool
	// Aggregate reports requests whose fast (<1s) non-error (<400) responses should be
	// folded into periodic summary lines instead of logged individually. Errors (>=400)
	// and slow (>=1s) responses are always logged immediately.
	Aggregate func(r *http.Request) bool
	// SummaryInterval controls how often aggregated counts flush. Zero defaults to 60s.
	SummaryInterval time.Duration
}

type aggKey struct {
	method, host, path string
	status             int
}

type aggStats struct {
	count   int64
	totalMs int64
	maxMs   int64
}

type aggregator struct {
	mu        sync.Mutex
	interval  time.Duration
	lastFlush time.Time
	counts    map[aggKey]*aggStats
}

func (a *aggregator) record(prefix string, k aggKey, ms int64, now time.Time) {
	a.mu.Lock()
	if a.counts == nil {
		a.counts = make(map[aggKey]*aggStats)
		a.lastFlush = now
	}
	st := a.counts[k]
	if st == nil {
		st = &aggStats{}
		a.counts[k] = st
	}
	st.count++
	st.totalMs += ms
	if ms > st.maxMs {
		st.maxMs = ms
	}
	if now.Sub(a.lastFlush) < a.interval {
		a.mu.Unlock()
		return
	}
	flushed := a.counts
	elapsed := int64(now.Sub(a.lastFlush).Seconds())
	if elapsed < 1 {
		elapsed = 1
	}
	a.counts = make(map[aggKey]*aggStats)
	a.lastFlush = now
	a.mu.Unlock()

	keys := make([]aggKey, 0, len(flushed))
	for fk := range flushed {
		keys = append(keys, fk)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].host != keys[j].host {
			return keys[i].host < keys[j].host
		}
		if keys[i].path != keys[j].path {
			return keys[i].path < keys[j].path
		}
		if keys[i].method != keys[j].method {
			return keys[i].method < keys[j].method
		}
		return keys[i].status < keys[j].status
	})
	for _, fk := range keys {
		s := flushed[fk]
		log.Printf("%shttp summary (%ds) %s %s %s -> %d count=%d avg=%dms max=%dms",
			prefix, elapsed, fk.method, fk.host, fk.path, fk.status, s.count, s.totalMs/s.count, s.maxMs)
	}
}

// Wrap logs every request served by next, once, after it finishes.
func Wrap(prefix string, o Options, next http.Handler) http.Handler {
	if o.Skip == nil {
		o.Skip = func(p string) bool { return p == "/healthz" }
	}
	if prefix != "" && !strings.HasSuffix(prefix, " ") {
		prefix += " "
	}
	var agg *aggregator
	if o.Aggregate != nil {
		iv := o.SummaryInterval
		if iv <= 0 {
			iv = 60 * time.Second
		}
		agg = &aggregator{interval: iv}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o.Skip(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			dur := time.Since(start)
			ms := dur.Milliseconds()
			p := r.URL.Path
			if o.Path != nil {
				p = o.Path(p)
			}
			cp := clean(p)
			if agg != nil && sw.status < 400 && dur < time.Second && o.Aggregate(r) {
				agg.record(prefix, aggKey{method: r.Method, host: clean(r.Host), path: cp, status: sw.status}, ms, time.Now())
				return
			}
			ua := ""
			if o.UserAgent != nil {
				ua = " ua=" + quote(o.UserAgent(r.UserAgent()))
			}
			log.Printf("%shttp %s %s %s -> %d %dms%s", prefix, r.Method, clean(r.Host), cp, sw.status, ms, ua)
		}()
		next.ServeHTTP(sw, r)
	})
}

// clean keeps a path on one line, whatever the client sent.
func clean(s string) string {
	if strings.ContainsAny(s, "\r\n") {
		return strings.NewReplacer("\r", "?", "\n", "?").Replace(s)
	}
	return s
}

func quote(s string) string { return `"` + strings.ReplaceAll(clean(s), `"`, `'`) + `"` }

type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (s *statusWriter) WriteHeader(code int) {
	// 1xx informational headers do not end the response.
	if !s.wrote && (code < 100 || code > 199 || code == http.StatusSwitchingProtocols) {
		s.status, s.wrote = code, true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	s.wrote = true
	return s.ResponseWriter.Write(b)
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusWriter) Flush() {
	s.wrote = true
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := s.ResponseWriter.(http.Hijacker); ok {
		s.status, s.wrote = http.StatusSwitchingProtocols, true
		return h.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

func (s *statusWriter) Push(target string, opts *http.PushOptions) error {
	if p, ok := s.ResponseWriter.(http.Pusher); ok {
		return p.Push(target, opts)
	}
	return http.ErrNotSupported
}
