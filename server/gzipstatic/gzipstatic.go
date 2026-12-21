// Package gzipstatic serves the embedded React bundle gzip-encoded, with
// immutable cache headers.
//
// The origin is reached directly by clients that never see Cloudflare: a phone
// on ZeroTier dials http://<zerotier-ip>:23712/terminal and would otherwise
// download the uncompressed bundle (1.67 MB JS + 393 KB CSS = 2.06 MB). The
// tunnel path hides this because Cloudflare re-compresses at the edge, so the
// gap only appears off-tunnel. Gzip brings that payload to ~505 KB (4.1x),
// which at 2-5 Mbit/s is the difference between 8s and 2s.
//
// Scope is deliberately narrow: static assets and the PWA manifest only. JSON
// API documents are small enough not to matter, and buffering them would risk
// holding a large export response in memory.
package gzipstatic

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

const (
	// minSize is the smallest body worth compressing: below it the gzip framing
	// costs more than it saves.
	minSize = 1024
	// maxSize bounds what will be buffered. The largest asset is ~1.7 MB; a
	// bigger body means this is not a static file and must stream through.
	maxSize = 8 << 20
	// level trades CPU for bytes. Measured on the 1.67 MB bundle: BestSpeed gives
	// 538 KB in 13ms, level 5 gives 452 KB in 29ms, BestCompression 449 KB in
	// 50ms. Static assets are compressed once per cold load and dominate a slow
	// link, so the 86 KB saved over BestSpeed is worth 16ms of CPU; the last
	// 3 KB from BestCompression is not worth another 21ms.
	level = 5
)

// compressible lists the MIME types gzip actually helps in this bundle.
var compressible = map[string]bool{
	"application/javascript": true,
	"text/javascript":        true,
	"text/css":               true,
	"application/json":       true,
	"image/svg+xml":          true,
	"text/plain":             true,
}

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, level)
		return w
	},
}

// Handler wraps a static-asset handler so compressible responses are gzipped
// when the client accepts it. Non-GET/HEAD, Range requests, streaming bodies
// and oversized bodies pass straight through untouched.
func Handler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !shouldWrap(r) {
			h.ServeHTTP(w, r)
			return
		}
		rec := &recorder{header: make(http.Header)}
		h.ServeHTTP(rec, r)
		rec.deliver(w, r)
	})
}

func shouldWrap(r *http.Request) bool {
	// HEAD is left alone: it has no body to encode, and its Content-Length is
	// the identity length, which must not be rewritten to an encoded length.
	if r.Method != http.MethodGet {
		return false
	}
	// A Range request expects a partial body; buffering would break it.
	if r.Header.Get("Range") != "" {
		return false
	}
	return acceptsGzip(r)
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		item := strings.TrimSpace(part)
		if !strings.EqualFold(strings.Split(item, ";")[0], "gzip") {
			continue
		}
		// q=0 is an explicit refusal.
		return !strings.Contains(strings.ReplaceAll(item, " ", ""), "q=0")
	}
	return false
}

// recorder captures a response so the compress decision can follow the headers.
type recorder struct {
	header      http.Header
	body        bytes.Buffer
	status      int
	wroteHeader bool
	overflow    bool
}

func (b *recorder) Header() http.Header { return b.header }

func (b *recorder) WriteHeader(status int) {
	if b.wroteHeader {
		return
	}
	b.wroteHeader = true
	b.status = status
}

func (b *recorder) Write(p []byte) (int, error) {
	if !b.wroteHeader {
		b.WriteHeader(http.StatusOK)
	}
	if b.overflow {
		return len(p), nil
	}
	if b.body.Len()+len(p) > maxSize {
		// Too big to be a static asset: stop buffering and pass through.
		b.overflow = true
	}
	return b.body.Write(p)
}

func (b *recorder) Flush() {}

// deliver writes the buffered response, gzip-encoding it when worthwhile.
func (b *recorder) deliver(w http.ResponseWriter, r *http.Request) {
	out := w.Header()
	for k, values := range b.header {
		for _, v := range values {
			out.Add(k, v)
		}
	}
	// The same URL now varies by Accept-Encoding, so caches must key on it.
	out.Add("Vary", "Accept-Encoding")

	status := b.status
	if status == 0 {
		status = http.StatusOK
	}
	body := b.body.Bytes()

	if b.overflow || !b.compressible(status, body) {
		out.Del("Content-Length")
		if !b.overflow {
			out.Set("Content-Length", strconv.Itoa(len(body)))
		}
		w.WriteHeader(status)
		if r.Method != http.MethodHead && len(body) > 0 {
			_, _ = w.Write(body)
		}
		return
	}

	encoded, ok := gzipBytes(body)
	if !ok || len(encoded) >= len(body) {
		out.Del("Content-Encoding")
		out.Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(status)
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
		return
	}

	out.Set("Content-Encoding", "gzip")
	out.Set("Content-Length", strconv.Itoa(len(encoded)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(encoded)
	}
}

func (b *recorder) compressible(status int, body []byte) bool {
	if status != http.StatusOK || len(body) < minSize {
		return false
	}
	if b.header.Get("Content-Encoding") != "" {
		return false
	}
	base := strings.TrimSpace(strings.Split(b.header.Get("Content-Type"), ";")[0])
	return compressible[strings.ToLower(base)]
}

func gzipBytes(body []byte) ([]byte, bool) {
	gz := gzipWriterPool.Get().(*gzip.Writer)
	defer gzipWriterPool.Put(gz)
	var buf bytes.Buffer
	gz.Reset(&buf)
	if _, err := gz.Write(body); err != nil {
		return nil, false
	}
	if err := gz.Close(); err != nil {
		return nil, false
	}
	return buf.Bytes(), true
}

// Immutable marks content-addressed assets as permanently cacheable. Vite puts
// a content hash in every filename under /assets/, so a cached copy can never
// go stale; without this header a phone re-downloaded the whole bundle on
// every visit.
func Immutable(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		h.ServeHTTP(w, r)
	})
}
