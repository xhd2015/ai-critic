package client

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"github.com/xhd2015/ai-critic/server/tools"
)

// GetTools asks the server which tools of its catalog it sees, with the
// installed state, path and version of each.
func (c *Client) GetTools() (*tools.ToolsResponse, error) {
	req, err := c.NewRequest(http.MethodGet, "/api/tools", nil)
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
	var out tools.ToolsResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode tools: %w", err)
	}
	return &out, nil
}

// InstallTool runs one tool's install script on the server, streaming its log
// lines through handler. It returns when the script finished (done event) or
// when it failed (error event).
func (c *Client) InstallTool(name string, handler func(ServerStreamEvent)) error {
	_, err := c.StreamSSEWithDone("/api/tools/install?name="+url.QueryEscape(name), nil, handler)
	return err
}
