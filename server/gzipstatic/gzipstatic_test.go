package gzipstatic

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// body returns a compressible payload larger than minSize.
func body() []byte {
	return []byte(strings.Repeat("console.log('ai-critic');\n", 400))
}

// serve runs one request through Handler around a fixed responder.
func serve(t *testing.T, method, acceptEncoding string, status int, contentType string, payload []byte, extra map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	h := Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		for k, v := range extra {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		if method != http.MethodHead {
			_, _ = w.Write(payload)
		}
	}))
	req := httptest.NewRequest(method, "/assets/index-abc123.js", nil)
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func gunzip(t *testing.T, data []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer zr.Close()
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	return out
}

// The phone-on-ZeroTier path downloads the bundle straight from the origin, so
// an uncompressed 1.67 MB JS file is what made it slow. A gzip-accepting client
// must get an encoded body that still decompresses to the exact bytes.
func TestCompressesWhenClientAcceptsGzip(t *testing.T) {
	original := body()
	rec := serve(t, http.MethodGet, "gzip, deflate, br", http.StatusOK, "application/javascript", original, nil)

	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if rec.Body.Len() >= len(original) {
		t.Fatalf("compressed %d bytes, not smaller than %d", rec.Body.Len(), len(original))
	}
	if !bytes.Equal(gunzip(t, rec.Body.Bytes()), original) {
		t.Fatal("decompressed body differs from the served file")
	}
	// Same URL, different encoding per request: caches must key on it.
	if vary := rec.Header().Get("Vary"); !strings.Contains(vary, "Accept-Encoding") {
		t.Fatalf("Vary = %q, want it to include Accept-Encoding", vary)
	}
	if cl := rec.Header().Get("Content-Length"); cl != fmt.Sprint(rec.Body.Len()) {
		t.Fatalf("Content-Length = %q, want %d", cl, rec.Body.Len())
	}
}

// A client that does not ask for gzip must get the file verbatim, which is what
// curl/scripts and the tunnel's own origin fetch rely on.
func TestServesIdentityWhenGzipNotAccepted(t *testing.T) {
	original := body()
	for _, enc := range []string{"", "identity", "br"} {
		rec := serve(t, http.MethodGet, enc, http.StatusOK, "application/javascript", original, nil)
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("Accept-Encoding %q: Content-Encoding = %q, want none", enc, got)
		}
		if !bytes.Equal(rec.Body.Bytes(), original) {
			t.Fatalf("Accept-Encoding %q: body altered", enc)
		}
	}
}

// "gzip;q=0" is an explicit refusal and must not be compressed.
func TestGzipRefusedByQZero(t *testing.T) {
	original := body()
	rec := serve(t, http.MethodGet, "gzip;q=0, identity", http.StatusOK, "application/javascript", original, nil)
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q for gzip;q=0, want none", got)
	}
}

// Small documents and already-compressed/incompressible types must pass through:
// encoding them costs CPU and can grow the body.
func TestSkipsSmallOrIncompressibleBodies(t *testing.T) {
	small := []byte("{}")
	rec := serve(t, http.MethodGet, "gzip", http.StatusOK, "application/javascript", small, nil)
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatal("small body was compressed")
	}

	png := bytes.Repeat([]byte{0x89, 0x50, 0x4e, 0x47}, 1000)
	rec = serve(t, http.MethodGet, "gzip", http.StatusOK, "image/png", png, nil)
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatal("image/png was compressed")
	}

	rec = serve(t, http.MethodGet, "gzip", http.StatusNotFound, "application/javascript", body(), nil)
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatal("a non-200 status was compressed")
	}
}

// A Range request expects a partial body; wrapping it would break seeking.
func TestRangeRequestPassesThrough(t *testing.T) {
	h := Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "" {
			t.Fatal("Range header was dropped")
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write(body())
	}))
	req := httptest.NewRequest(http.MethodGet, "/assets/index-abc.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("Range", "bytes=0-99")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q for a Range request, want none", got)
	}
}

// HEAD has no body to encode, so it is passed through untouched: rewriting its
// Content-Length to an encoded length would misreport the resource size.
func TestHeadPassesThrough(t *testing.T) {
	h := Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
	}))
	req := httptest.NewRequest(http.MethodHead, "/assets/index-abc.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("HEAD Content-Encoding = %q, want none", got)
	}
}

// Vite hashes asset filenames, so they can be cached forever; without this a
// phone re-downloaded the entire bundle on every visit.
func TestImmutableSetsCacheControl(t *testing.T) {
	h := Immutable(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/index-abc123.js", nil))
	if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, "immutable") {
		t.Fatalf("Cache-Control = %q, want immutable", got)
	}
}

// Composed the way server.Static registers it: the immutable header and the
// encoding decision must both survive.
func TestImmutableAndGzipCompose(t *testing.T) {
	original := body()
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write(original)
	})
	h := Immutable(Handler(inner))
	req := httptest.NewRequest(http.MethodGet, "/assets/index-abc.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("headers = %v, want gzip + immutable", rec.Header())
	}
	if !bytes.Equal(gunzip(t, rec.Body.Bytes()), original) {
		t.Fatal("body did not round-trip")
	}
}
