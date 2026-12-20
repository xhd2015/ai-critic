package client

import (
	"fmt"

	"github.com/xhd2015/ai-critic/server/zerotier"
)

// ZeroTierStatus reads the local ZeroTier daemon, its networks and peers.
func (c *Client) ZeroTierStatus() (*zerotier.StatusResponse, error) {
	var out zerotier.StatusResponse
	if err := c.getJSON("/api/zerotier/status", &out); err != nil {
		return nil, fmt.Errorf("zerotier status: %w", err)
	}
	return &out, nil
}

// ZeroTierLeave removes a network from the local ZeroTier daemon.
func (c *Client) ZeroTierLeave(networkID string) error {
	if err := c.postJSON("/api/zerotier/leave", map[string]string{"networkId": networkID}, nil); err != nil {
		return fmt.Errorf("zerotier leave: %w", err)
	}
	return nil
}

// ZeroTierJoinStream joins a network and streams progress frames.
func (c *Client) ZeroTierJoinStream(networkID string, waitSeconds int, handler func(ServerStreamEvent)) (*SSEStreamResult, error) {
	body := map[string]any{"networkId": networkID}
	if waitSeconds > 0 {
		body["waitSeconds"] = waitSeconds
	}
	return c.StreamSSEWithDone("/api/zerotier/join/stream", body, handler)
}
