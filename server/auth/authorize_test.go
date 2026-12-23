package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/ai-critic/server/config"
)

func withCredentials(t *testing.T, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server-credentials")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	restore := config.CredentialsFile
	SetCredentialsFile(path)
	t.Cleanup(func() { SetCredentialsFile(restore) })
}

func requestWithCookieAndBearer(cookieVal, bearerVal string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/anything", nil)
	if cookieVal != "" {
		r.AddCookie(&http.Cookie{Name: CookieName(), Value: cookieVal})
	}
	if bearerVal != "" {
		r.Header.Set("Authorization", "Bearer "+bearerVal)
	}
	return r
}

func TestAuthorizeRequest(t *testing.T) {
	const token = "session-token"

	t.Run("valid bearer", func(t *testing.T) {
		withCredentials(t, token+"\n")
		got := AuthorizeRequest(requestWithCookieAndBearer("", token))
		if !got.Initialized || !got.Authorized {
			t.Fatalf("got %+v, want initialized and authorized", got)
		}
	})

	t.Run("valid cookie", func(t *testing.T) {
		withCredentials(t, token+"\n")
		got := AuthorizeRequest(requestWithCookieAndBearer(token, ""))
		if !got.Initialized || !got.Authorized {
			t.Fatalf("got %+v, want initialized and authorized", got)
		}
	})

	t.Run("no credentials when a token exists", func(t *testing.T) {
		withCredentials(t, token+"\n")
		got := AuthorizeRequest(requestWithCookieAndBearer("", ""))
		if !got.Initialized || got.Authorized {
			t.Fatalf("got %+v, want initialized but not authorized", got)
		}
	})

	t.Run("wrong token", func(t *testing.T) {
		withCredentials(t, token+"\n")
		got := AuthorizeRequest(requestWithCookieAndBearer("", "other"))
		if !got.Initialized || got.Authorized {
			t.Fatalf("got %+v, want initialized but not authorized", got)
		}
	})

	t.Run("cookie and bearer must agree", func(t *testing.T) {
		withCredentials(t, token+"\n")
		got := AuthorizeRequest(requestWithCookieAndBearer(token, "other"))
		if got.Authorized {
			t.Fatalf("got %+v, want a mismatch to carry no usable token", got)
		}
	})

	t.Run("not initialized", func(t *testing.T) {
		withCredentials(t, "")
		got := AuthorizeRequest(requestWithCookieAndBearer("", token))
		if got.Initialized || got.Authorized {
			t.Fatalf("got %+v, want not initialized", got)
		}
	})

	t.Run("credentials file missing", func(t *testing.T) {
		withCredentials(t, "")
		SetCredentialsFile(filepath.Join(t.TempDir(), "gone"))
		got := AuthorizeRequest(requestWithCookieAndBearer(token, ""))
		if got.Initialized || got.Authorized {
			t.Fatalf("got %+v, want not initialized", got)
		}
	})
}

// TestMiddlewareStillAnswersTheSameWayAfterTheRefactor pins the two error
// bodies the frontend depends on, through the middleware itself.
func TestMiddlewareStillAnswersTheSameWayAfterTheRefactor(t *testing.T) {
	const token = "session-token"
	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), nil)

	call := func(r *http.Request) (int, string) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		var body map[string]string
		json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, body["error"]
	}

	withCredentials(t, token+"\n")
	if code, reason := call(requestWithCookieAndBearer("", "")); code != http.StatusUnauthorized || reason != "unauthorized" {
		t.Fatalf("no token: %d %q, want 401 unauthorized", code, reason)
	}
	if code, reason := call(requestWithCookieAndBearer(token, "other")); code != http.StatusUnauthorized || reason != "unauthorized" {
		t.Fatalf("mismatch: %d %q, want 401 unauthorized", code, reason)
	}
	if code, reason := call(requestWithCookieAndBearer("", token)); code != http.StatusOK || reason != "" {
		t.Fatalf("valid token: %d %q, want 200", code, reason)
	}

	withCredentials(t, "")
	if code, reason := call(requestWithCookieAndBearer("", token)); code != http.StatusUnauthorized || reason != "not_initialized" {
		t.Fatalf("uninitialized: %d %q, want 401 not_initialized", code, reason)
	}
}
