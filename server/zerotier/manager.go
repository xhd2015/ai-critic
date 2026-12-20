package zerotier

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

type Manager struct {
	tokenPath string
	portFile  string
	store     *TokenStore

	pollInterval time.Duration
	joinWaitCap  time.Duration

	runPrivileged func(ctx context.Context, password, action string) (string, error)
}

var defaultManager = NewManager(defaultTokenPath(), defaultPortPath())

func DefaultManager() *Manager { return defaultManager }

func NewManager(tokenPath, portFile string) *Manager {
	m := &Manager{
		tokenPath:    tokenPath,
		portFile:     portFile,
		pollInterval: 250 * time.Millisecond,
	}
	m.store = NewTokenStore(tokenPath, readTokenWithSudo)
	m.runPrivileged = runDaemonActionWithSudo
	return m
}

func (m *Manager) statusFor(ctx context.Context, token string) (StatusResponse, error) {
	installed := daemonInstalled(m.tokenPath)
	port, running := readDaemonPort(m.portFile)
	if running {
		running = daemonListening(port)
	}
	res := StatusResponse{
		Installed: installed,
		Access:    AccessLocked,
		Daemon: DaemonStatus{
			Running:   running,
			Port:      port,
			AutoStart: detectAutoStart(),
		},
		Networks: []Network{},
		Peers:    []Peer{},
	}
	if token != "" {
		res.Access = AccessReady
		res.TokenMasked = maskToken(token)
	}
	if !running || token == "" {
		return res, nil
	}

	c := newDaemonClient(port, token)
	info, err := c.nodeStatus(ctx)
	if err != nil {
		res.Daemon.Running = false
		res.LastError = "daemon unreachable"
		return res, nil
	}
	res.Daemon.Online = info.Online
	res.Daemon.Version = info.Version
	res.Daemon.NodeID = info.Address
	res.Daemon.TCPFallback = info.TCPFallbackActive
	if info.Port > 0 {
		res.Daemon.Port = info.Port
	}

	peers, peerErr := c.peers(ctx)
	if peerErr != nil {
		res.LastError = "peers unavailable"
	} else {
		res.Peers = peers
	}
	networks, netErr := c.networks(ctx, peers)
	if netErr != nil {
		res.LastError = "networks unavailable"
	} else {
		res.Networks = networks
	}
	return res, nil
}

// Status reports the daemon, networks and peers without running sudo. If the
// token is locked, only unprivileged file/port facts are returned.
func (m *Manager) Status(ctx context.Context) (StatusResponse, error) {
	token, _, _ := m.store.Access()
	return m.statusFor(ctx, token)
}

func (m *Manager) client(ctx context.Context) (*daemonClient, error) {
	token, _, ready := m.store.Access()
	if !ready {
		return nil, ErrTokenLocked
	}
	port, running := readDaemonPort(m.portFile)
	if !running {
		return nil, ErrDaemonNotRunning
	}
	return newDaemonClient(port, token), nil
}

func (m *Manager) Unlock(ctx context.Context, password string) (string, error) {
	return m.store.Unlock(ctx, password)
}

func normalizeNetworkID(raw string) (string, error) {
	id := strings.ToLower(strings.TrimSpace(raw))
	if !validNetworkID(id) {
		return "", fmt.Errorf("network id must be 16 hexadecimal characters, got %q", raw)
	}
	return id, nil
}

func (m *Manager) Join(ctx context.Context, networkID string) (string, error) {
	id, err := normalizeNetworkID(networkID)
	if err != nil {
		return "", err
	}
	c, err := m.client(ctx)
	if err != nil {
		return "", err
	}
	if err := c.join(ctx, id); err != nil {
		return "", fmt.Errorf("join %s: %w", id, err)
	}
	return id, nil
}

func (m *Manager) Leave(ctx context.Context, networkID string) (string, error) {
	id, err := normalizeNetworkID(networkID)
	if err != nil {
		return "", err
	}
	c, err := m.client(ctx)
	if err != nil {
		return "", err
	}
	if err := c.leave(ctx, id); err != nil {
		return "", fmt.Errorf("leave %s: %w", id, err)
	}
	return id, nil
}

func (m *Manager) NetworkState(ctx context.Context, networkID string) (Network, error) {
	id, err := normalizeNetworkID(networkID)
	if err != nil {
		return Network{}, err
	}
	c, err := m.client(ctx)
	if err != nil {
		return Network{}, err
	}
	return c.network(ctx, id)
}

func firstAssignment(network Network) string {
	if len(network.Assignments) > 0 {
		return network.Assignments[0]
	}
	return ""
}

// joinWaitTimeout resolves the requested wait, applying the default and test cap.
func (m *Manager) joinWaitTimeout(waitSeconds int) time.Duration {
	if waitSeconds <= 0 {
		waitSeconds = 30
	}
	if waitSeconds > 300 {
		waitSeconds = 300
	}
	d := time.Duration(waitSeconds) * time.Second
	if m.joinWaitCap > 0 && d > m.joinWaitCap {
		d = m.joinWaitCap
	}
	return d
}

func (m *Manager) DaemonAction(ctx context.Context, action, password string) error {
	switch action {
	case "start", "stop", "restart", "enable-autostart", "disable-autostart":
	default:
		return fmt.Errorf("unknown ZeroTier daemon action %q", action)
	}
	if password == "" {
		return ErrSudoPasswordRequired
	}
	if m.runPrivileged == nil {
		return fmt.Errorf("ZeroTier daemon actions are unavailable")
	}
	if _, err := m.runPrivileged(ctx, password, action); err != nil {
		return err
	}
	return nil
}

func runSudoFixed(ctx context.Context, password, name string, args ...string) (string, error) {
	cmdArgs := append([]string{"-S", "-p", "", name}, args...)
	cmd := exec.CommandContext(ctx, "sudo", cmdArgs...)
	cmd.Stdin = strings.NewReader(password + "\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		lower := strings.ToLower(string(out))
		if strings.Contains(lower, "sorry") || strings.Contains(lower, "incorrect password") || strings.Contains(lower, "try again") {
			return "", ErrSudoPasswordRejected
		}
		return string(out), err
	}
	return string(out), nil
}

// sudoRunFixed is the test seam for the fixed sudo commands.
var sudoRunFixed = runSudoFixed

func daemonActionFailed(action string, err error) error {
	if errors.Is(err, ErrSudoPasswordRejected) {
		return err
	}
	return fmt.Errorf("ZeroTier daemon %s failed", action)
}

const (
	darwinZeroTierLabel = "system/com.zerotier.one"
	darwinZeroTierPlist = "/Library/LaunchDaemons/com.zerotier.one.plist"
)

func darwinZeroTierStart(ctx context.Context, password string) (string, error) {
	// A disabled job cannot be bootstrapped or kickstarted; enable it first.
	if _, err := sudoRunFixed(ctx, password, "launchctl", "enable", darwinZeroTierLabel); err != nil {
		if errors.Is(err, ErrSudoPasswordRejected) {
			return "", err
		}
		// enable is best-effort; the bootstrap/kickstart below still reports the
		// real failure when the unit cannot be loaded.
	}
	if out, err := sudoRunFixed(ctx, password, "launchctl", "bootstrap", "system", darwinZeroTierPlist); err == nil {
		return out, nil
	} else if errors.Is(err, ErrSudoPasswordRejected) {
		return "", err
	}
	// Already loaded (or bootstrap unsupported): kickstart the existing job.
	if out, err := sudoRunFixed(ctx, password, "launchctl", "kickstart", darwinZeroTierLabel); err == nil {
		return out, nil
	} else if errors.Is(err, ErrSudoPasswordRejected) {
		return "", err
	}
	return "", fmt.Errorf("ZeroTier daemon start failed")
}

func runDaemonActionWithSudo(ctx context.Context, password, action string) (string, error) {
	if password == "" {
		return "", ErrSudoPasswordRequired
	}
	switch runtime.GOOS {
	case "darwin":
		switch action {
		case "start":
			return darwinZeroTierStart(ctx, password)
		case "stop":
			out, err := sudoRunFixed(ctx, password, "launchctl", "bootout", darwinZeroTierLabel)
			if err == nil {
				return out, nil
			}
			if errors.Is(err, ErrSudoPasswordRejected) {
				return "", err
			}
			lower := strings.ToLower(out)
			if strings.Contains(lower, "could not find service") || strings.Contains(lower, "no such process") || strings.Contains(lower, "bad request") {
				return "", nil // already stopped
			}
			return "", daemonActionFailed(action, err)
		case "restart":
			out, err := sudoRunFixed(ctx, password, "launchctl", "kickstart", "-k", darwinZeroTierLabel)
			if err == nil {
				return out, nil
			}
			if errors.Is(err, ErrSudoPasswordRejected) {
				return "", err
			}
			// Not loaded: bring it up through the same enable + bootstrap path.
			return darwinZeroTierStart(ctx, password)
		case "enable-autostart":
			out, err := sudoRunFixed(ctx, password, "launchctl", "enable", darwinZeroTierLabel)
			if err != nil {
				return "", daemonActionFailed(action, err)
			}
			return out, nil
		case "disable-autostart":
			out, err := sudoRunFixed(ctx, password, "launchctl", "disable", darwinZeroTierLabel)
			if err != nil {
				return "", daemonActionFailed(action, err)
			}
			return out, nil
		default:
			return "", fmt.Errorf("unknown ZeroTier daemon action %q", action)
		}
	case "linux":
		var args []string
		switch action {
		case "start":
			args = []string{"start", "zerotier-one.service"}
		case "stop":
			args = []string{"stop", "zerotier-one.service"}
		case "restart":
			args = []string{"restart", "zerotier-one.service"}
		case "enable-autostart":
			args = []string{"enable", "zerotier-one.service"}
		case "disable-autostart":
			args = []string{"disable", "zerotier-one.service"}
		default:
			return "", fmt.Errorf("unknown ZeroTier daemon action %q", action)
		}
		out, err := sudoRunFixed(ctx, password, "systemctl", args...)
		if err != nil {
			return "", daemonActionFailed(action, err)
		}
		return out, nil
	default:
		return "", fmt.Errorf("ZeroTier daemon actions are not supported on this platform")
	}
}
