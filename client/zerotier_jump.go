package client

import (
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/xhd2015/ai-critic/server/zerotier/jump"
)

// ZeroTierJumpStatus reads the Jump service status, zones, certs and activity.
func (c *Client) ZeroTierJumpStatus() (*jump.Status, error) {
	var out jump.Status
	if err := c.getJSON("/api/zerotier/jump/status", &out); err != nil {
		return nil, fmt.Errorf("zerotier jump status: %w", err)
	}
	return &out, nil
}

// ZeroTierJumpConfig reads the persisted Jump config.
func (c *Client) ZeroTierJumpConfig() (*jump.Config, error) {
	var out jump.Config
	if err := c.getJSON("/api/zerotier/jump/config", &out); err != nil {
		return nil, fmt.Errorf("zerotier jump config: %w", err)
	}
	return &out, nil
}

// ZeroTierJumpUpdateConfig saves a full Jump config.
func (c *Client) ZeroTierJumpUpdateConfig(cfg jump.Config) (*jump.Config, error) {
	var out jump.Config
	if err := c.sendJSON(http.MethodPut, "/api/zerotier/jump/config", cfg, &out); err != nil {
		return nil, fmt.Errorf("zerotier jump config: %w", err)
	}
	return &out, nil
}

// ZeroTierJumpUpdateZones saves the zone list, restarting a running service.
func (c *Client) ZeroTierJumpUpdateZones(zones []string) (*jump.Config, error) {
	var out jump.Config
	if err := c.postJSON("/api/zerotier/jump/zones", map[string]any{"zones": zones}, &out); err != nil {
		return nil, fmt.Errorf("zerotier jump zones: %w", err)
	}
	return &out, nil
}

// ZeroTierJumpCheck runs the server-side Jump diagnostics.
func (c *Client) ZeroTierJumpCheck() (*jump.CheckResult, error) {
	var out jump.CheckResult
	if err := c.postJSON("/api/zerotier/jump/check", map[string]any{}, &out); err != nil {
		return nil, fmt.Errorf("zerotier jump check: %w", err)
	}
	return &out, nil
}

func (c *Client) zeroTierJumpDownload(path string) ([]byte, error) {
	req, err := c.NewRequest(http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, readAPIError(resp)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// ZeroTierJumpProfile downloads a mobileconfig for mode (all-in-one, ca, dot).
func (c *Client) ZeroTierJumpProfile(mode jump.ProfileMode) ([]byte, error) {
	if mode == "" {
		mode = jump.ProfileAllInOne
	}
	path := "/api/zerotier/jump/profile.mobileconfig?mode=" + url.QueryEscape(string(mode))
	data, err := c.zeroTierJumpDownload(path)
	if err != nil {
		return nil, fmt.Errorf("zerotier jump profile: %w", err)
	}
	return data, nil
}

// ZeroTierJumpCA downloads the raw root CA certificate.
func (c *Client) ZeroTierJumpCA() ([]byte, error) {
	data, err := c.zeroTierJumpDownload("/api/zerotier/jump/ca.crt")
	if err != nil {
		return nil, fmt.Errorf("zerotier jump ca: %w", err)
	}
	return data, nil
}
