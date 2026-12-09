package authproxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// External token verification.
//
// A mapping can hand the "is this token still good?" question to another
// service instead of comparing against a token stored here. That service is
// where expiry, revocation and the user behind a token live: a token can be
// extended by using it, so no signature baked into the token could answer the
// question on its own.
//
// The answer carries a user, and that user is what the proxy tells the upstream
// application. The token itself never reaches it: it is consumed here, the same
// way a locally checked one is.

// UserHeader names the verified identity on the forwarded request.
//
// Only the mapping may set it. A client that sends its own copy has it removed
// before the request is forwarded, so "authenticated as X" cannot be turned into
// "server happened to see X".
const UserHeader = "X-Llm-Proxy-User"

// DefaultExternalCacheTTL bounds how long one verdict is reused. A page load
// makes dozens of requests; asking the auth server for each would put it on the
// critical path of every asset. Revocation lands within this window.
const DefaultExternalCacheTTL = 60 * time.Second

// externalVerdict is what the auth server said about one token.
type externalVerdict struct {
	User      string `json:"user"`
	ExpiresAt string `json:"expiresAt"`
	Valid     bool   `json:"valid"`
	State     string `json:"state,omitempty"`
}

// externalAuth verifies tokens against another service, with a short cache.
type externalAuth struct {
	url    string
	secret string
	ttl    time.Duration
	client *http.Client
	now    func() time.Time

	mu    sync.Mutex
	cache map[string]cacheEntry
}

type cacheEntry struct {
	verdict externalVerdict
	at      time.Time
}

func newExternalAuth(cfg Config) *externalAuth {
	ttl := cfg.AuthServerCacheTTL
	if ttl <= 0 {
		ttl = DefaultExternalCacheTTL
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &externalAuth{
		url:    strings.TrimSpace(cfg.AuthServer),
		secret: strings.TrimSpace(cfg.AuthServerSecret),
		ttl:    ttl,
		client: &http.Client{Timeout: 5 * time.Second},
		now:    now,
		cache:  map[string]cacheEntry{},
	}
}

// verify asks the auth server about one token.
//
// A transport failure is an error, not a "no": the caller answers 503, because a
// verification service that cannot be reached must not turn into an open door.
func (e *externalAuth) verify(ctx context.Context, token string) (externalVerdict, error) {
	key := tokenCacheKey(token)
	now := e.now()
	e.mu.Lock()
	if entry, ok := e.cache[key]; ok && now.Sub(entry.at) < e.ttl {
		e.mu.Unlock()
		return entry.verdict, nil
	}
	e.mu.Unlock()

	body, err := json.Marshal(map[string]string{"token": token})
	if err != nil {
		return externalVerdict{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url, bytes.NewReader(body))
	if err != nil {
		return externalVerdict{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	if e.secret != "" {
		request.Header.Set("X-Eluc-Packed-Secret", e.secret)
	}
	response, err := e.client.Do(request)
	if err != nil {
		return externalVerdict{}, fmt.Errorf("auth server: %w", err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		return externalVerdict{}, fmt.Errorf("auth server: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return externalVerdict{}, fmt.Errorf("auth server answered %s: %s", response.Status, strings.TrimSpace(string(raw)))
	}
	var verdict externalVerdict
	if err := json.Unmarshal(raw, &verdict); err != nil {
		return externalVerdict{}, fmt.Errorf("auth server answer is not JSON: %w", err)
	}
	e.mu.Lock()
	e.cache[key] = cacheEntry{verdict: verdict, at: now}
	e.mu.Unlock()
	return verdict, nil
}

func tokenCacheKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:16])
}
