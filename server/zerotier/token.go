package zerotier

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	AccessLocked = "locked"
	AccessReady  = "ready"
)

var (
	ErrTokenLocked          = errors.New("ZeroTier token is locked; unlock it in the web UI: Services → ZeroTier → Unlock token")
	ErrSudoPasswordRequired = errors.New("sudo password is required")
	ErrSudoPasswordRejected = errors.New("sudo password was rejected")
	ErrTokenUnreadable      = errors.New("ZeroTier token could not be read")
	ErrDaemonNotRunning     = errors.New("ZeroTier daemon is not running")
)

const (
	tokenPathDarwin = "/Library/Application Support/ZeroTier/One/authtoken.secret"
	tokenPathLinux  = "/var/lib/zerotier-one/authtoken.secret"
	portPathDarwin  = "/Library/Application Support/ZeroTier/One/zerotier-one.port"
	portPathLinux   = "/var/lib/zerotier-one/zerotier-one.port"
)

func defaultTokenPath() string {
	switch runtime.GOOS {
	case "darwin":
		return tokenPathDarwin
	case "linux":
		return tokenPathLinux
	default:
		return ""
	}
}

func defaultPortPath() string {
	switch runtime.GOOS {
	case "darwin":
		return portPathDarwin
	case "linux":
		return portPathLinux
	default:
		return ""
	}
}

// TokenStore keeps the ZeroTier authtoken in memory only. A readable token is
// picked up without privilege; otherwise Unlock reads it once with the sudo
// password supplied by the user in the web UI.
type TokenStore struct {
	mu      sync.Mutex
	token   string
	masked  string
	path    string
	read    func(ctx context.Context, path, password string) (string, error)
	timeout time.Duration
}

func NewTokenStore(path string, read func(context.Context, string, string) (string, error)) *TokenStore {
	s := &TokenStore{
		path:    path,
		read:    read,
		timeout: 30 * time.Second,
	}
	if path != "" {
		if data, err := os.ReadFile(path); err == nil {
			if token, err := normalizeToken(string(data)); err == nil {
				s.token = token
				s.masked = maskToken(token)
			}
		}
	}
	return s
}

func normalizeToken(raw string) (string, error) {
	token := strings.TrimSpace(raw)
	if token == "" || len(token) < 8 || len(token) > 256 {
		return "", ErrTokenUnreadable
	}
	for _, r := range token {
		if r <= ' ' || r > '~' {
			return "", ErrTokenUnreadable
		}
	}
	return token, nil
}

func maskToken(token string) string {
	const bullets = 20
	if len(token) <= 4 {
		return strings.Repeat("•", bullets)
	}
	return strings.Repeat("•", bullets) + token[len(token)-4:]
}

func (s *TokenStore) Access() (token, masked string, ready bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token == "" {
		return "", "", false
	}
	return s.token, s.masked, true
}

// Unlock performs the one privileged read. It is only called from the explicit
// POST /api/zerotier/access handler.
func (s *TokenStore) Unlock(ctx context.Context, password string) (string, error) {
	if password == "" {
		return "", ErrSudoPasswordRequired
	}
	readPath := s.path
	s.mu.Lock()
	read := s.read
	s.mu.Unlock()
	if read == nil {
		return "", ErrTokenUnreadable
	}
	callCtx := ctx
	var cancel context.CancelFunc
	if s.timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, s.timeout)
		defer cancel()
	}
	raw, err := read(callCtx, readPath, password)
	if err != nil {
		return "", err
	}
	token, err := normalizeToken(raw)
	if err != nil {
		return "", err
	}
	masked := maskToken(token)
	s.mu.Lock()
	s.token = token
	s.masked = masked
	s.mu.Unlock()
	return masked, nil
}

// resetForTest clears the in-memory token.
func (s *TokenStore) resetForTest() {
	s.mu.Lock()
	s.token = ""
	s.masked = ""
	s.mu.Unlock()
}

// readTokenWithSudo runs a fixed cat command through sudo -S. The password is
// passed on stdin only and never appears in argv, logs or errors.
func readTokenWithSudo(ctx context.Context, path, password string) (string, error) {
	if path == "" {
		return "", ErrTokenUnreadable
	}
	cat := "/bin/cat"
	if _, err := os.Stat(cat); err != nil {
		cat = "/usr/bin/cat"
	}
	cmd := exec.CommandContext(ctx, "sudo", "-S", "-p", "", cat, path)
	cmd.Stdin = strings.NewReader(password + "\n")
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			stderr := strings.ToLower(string(exitErr.Stderr))
			if strings.Contains(stderr, "sorry") || strings.Contains(stderr, "incorrect password") || strings.Contains(stderr, "try again") {
				return "", ErrSudoPasswordRejected
			}
		}
		return "", fmt.Errorf("%w", ErrTokenUnreadable)
	}
	if _, err := normalizeToken(string(out)); err != nil {
		return "", ErrTokenUnreadable
	}
	return string(out), nil
}
