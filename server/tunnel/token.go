package tunnel

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xhd2015/ai-critic/server/tunnelauth"
)

// Token is one signed register token persisted on the Tunnel Service owner.
// The signed URL embeds Token verbatim; the server compares it on register.
type Token struct {
	ID        string `json:"id"`
	Token     string `json:"token"`
	CreatedAt string `json:"createdAt"`
	ExpiresAt string `json:"expiresAt,omitempty"`
	Name      string `json:"name,omitempty"`
}

// tokenFile is the on-disk shape of the Tunnel Service data file.
type tokenFile struct {
	Tokens    []Token `json:"tokens"`
	AutoStart *bool   `json:"autoStart,omitempty"`
}

var (
	// ErrInvalidToken means the token is unknown or malformed.
	ErrInvalidToken = errors.New("invalid token")
	// ErrTokenExpired means the token exists but is past its expiry.
	ErrTokenExpired = errors.New("token expired")
	// ErrNameMismatch means the token is bound to a different peer name.
	ErrNameMismatch = errors.New("token is bound to another peer name")
)

// Store owns the Tunnel Service data file. All access is process-local; the
// file is rewritten atomically with mode 0600.
type Store struct {
	path string

	mu        sync.Mutex
	tokens    []Token
	autoStart *bool
}

// NewStore returns a store backed by path. The file is loaded lazily on first
// use so tests can create it empty without touching disk.
func NewStore(path string) *Store { return &Store{path: path} }

// Path returns the backing file path.
func (s *Store) Path() string { return s.path }

func (s *Store) ensureLoadedLocked() error {
	if s.tokens != nil || s.autoStart != nil {
		return nil
	}
	if s.path == "" {
		return nil
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			s.tokens = []Token{}
			return nil
		}
		return err
	}
	var tf tokenFile
	if len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &tf); err != nil {
			return fmt.Errorf("tunnel token file %s: %w", s.path, err)
		}
	}
	if tf.Tokens == nil {
		tf.Tokens = []Token{}
	}
	s.tokens = tf.Tokens
	s.autoStart = tf.AutoStart
	return nil
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0755); err != nil {
		return err
	}
	tf := tokenFile{Tokens: s.tokens, AutoStart: s.autoStart}
	data, err := json.MarshalIndent(tf, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Sign mints a new token. When keep is false every previous token is dropped
// first, so re-signing rotates the signed URL. name optionally binds the token
// to one peer name; ttl <= 0 means no expiry.
func (s *Store) Sign(name string, ttl time.Duration, keep bool) (Token, error) {
	if name != "" && !tunnelauth.ValidName(name) {
		return Token{}, fmt.Errorf("invalid peer name %q", name)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Token{}, fmt.Errorf("token: random source: %w", err)
	}
	now := time.Now().UTC()
	tok := Token{
		ID:        "tk_" + shortID(now),
		Token:     base64.RawURLEncoding.EncodeToString(raw),
		CreatedAt: now.Format(time.RFC3339),
		Name:      name,
	}
	if ttl > 0 {
		tok.ExpiresAt = now.Add(ttl).Format(time.RFC3339)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return Token{}, err
	}
	if !keep {
		s.tokens = nil
	}
	s.tokens = append(s.tokens, tok)
	if err := s.saveLocked(); err != nil {
		return Token{}, err
	}
	return tok, nil
}

func shortID(now time.Time) string {
	buf := make([]byte, 3)
	_, _ = rand.Read(buf)
	return fmt.Sprintf("%s%x", now.Format("150405"), buf)
}

// List returns a copy of the persisted tokens.
func (s *Store) List() ([]Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return nil, err
	}
	out := make([]Token, len(s.tokens))
	copy(out, s.tokens)
	return out, nil
}

// Revoke removes one token by id, or every token when id is empty.
func (s *Store) Revoke(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return err
	}
	if id == "" {
		s.tokens = nil
	} else {
		kept := s.tokens[:0]
		for _, t := range s.tokens {
			if t.ID != id {
				kept = append(kept, t)
			}
		}
		s.tokens = kept
	}
	return s.saveLocked()
}

// Authorize checks that token is active and allowed to register as name.
func (s *Store) Authorize(token, name string) error {
	if !tunnelauth.ValidTokenShape(token) {
		return ErrInvalidToken
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return err
	}
	now := time.Now().UTC()
	var matched *Token
	// Constant-time compare against every stored token.
	for i := range s.tokens {
		if subtle.ConstantTimeCompare([]byte(s.tokens[i].Token), []byte(token)) == 1 {
			matched = &s.tokens[i]
		}
	}
	if matched == nil {
		return ErrInvalidToken
	}
	if matched.ExpiresAt != "" {
		exp, err := time.Parse(time.RFC3339, matched.ExpiresAt)
		if err == nil && now.After(exp) {
			return ErrTokenExpired
		}
	}
	if matched.Name != "" && matched.Name != name {
		return ErrNameMismatch
	}
	return nil
}

// AutoStart reports whether the Tunnel Service accepts registrations at boot.
// It defaults to true.
func (s *Store) AutoStart() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return true
	}
	if s.autoStart == nil {
		return true
	}
	return *s.autoStart
}

// SetAutoStart persists the boot auto-start switch.
func (s *Store) SetAutoStart(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return err
	}
	s.autoStart = &enabled
	return s.saveLocked()
}

// BuildSignedURL joins baseURL with RegisterPath and the token query.
func BuildSignedURL(baseURL, token, name string) (string, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return "", fmt.Errorf("no base URL")
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid base URL %q", baseURL)
	}
	q := u.Query()
	q.Set(tunnelauth.TokenQuery, token)
	if name != "" {
		q.Set(tunnelauth.NameQuery, name)
	}
	u.Path = strings.TrimRight(u.Path, "/") + tunnelauth.RegisterPath
	u.RawQuery = q.Encode()
	return u.String(), nil
}
