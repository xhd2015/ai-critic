package client

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/xhd2015/ai-critic/server/install"
	"github.com/xhd2015/ai-critic/server/pod"
	"github.com/xhd2015/ai-critic/server/projectinfo"
)

// PodProfile asks the server for the login environment of some users, and — with
// Apply — for the spec's differences to be written into their shell profiles.
// The request carries names and key/values only; the server decides what runs.
func (c *Client) PodProfile(req pod.ProfileRequest, handler func(ServerStreamEvent)) ([]pod.ProfileUser, error) {
	result, err := c.StreamSSEWithDone("/api/remote-agent/pod/profile/stream", req, handler)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Users []pod.ProfileUser `json:"users"`
	}
	if err := decodeDoneDocument(result.Done, &doc); err != nil {
		return nil, err
	}
	return doc.Users, nil
}

// PodToolchains observes — or installs — the toolchains and user-scoped packages
// of some users. The request names tools and versions only; the server resolves
// them and downloads as that user.
func (c *Client) PodToolchains(req pod.ToolchainRequest, handler func(ServerStreamEvent)) ([]pod.ToolchainUser, int, error) {
	result, err := c.StreamSSEWithDone("/api/remote-agent/pod/toolchains/stream", req, handler)
	if err != nil {
		return nil, 0, err
	}
	var doc struct {
		Users  []pod.ToolchainUser `json:"users"`
		Failed int                 `json:"failed"`
	}
	if err := decodeDoneDocument(result.Done, &doc); err != nil {
		return nil, 0, err
	}
	return doc.Users, doc.Failed, nil
}

// PodUsers creates the accounts a spec names, as the server's own user can.
func (c *Client) PodUsers(dryRun bool, users []pod.UserRequest, handler func(ServerStreamEvent)) ([]pod.UserResult, error) {
	body := map[string]any{"dry_run": dryRun, "users": users}
	result, err := c.StreamSSEWithDone("/api/remote-agent/pod/users/stream", body, handler)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Users []pod.UserResult `json:"users"`
	}
	if err := decodeDoneDocument(result.Done, &doc); err != nil {
		return nil, err
	}
	return doc.Users, nil
}

// InstallOnServer asks the server to place one binary it receives for a pod user:
// the destination is planned there, the file is written as that user, and the
// PATH checker follows.
func (c *Client) InstallOnServer(meta install.Meta, remotePath string, handler func(ServerStreamEvent)) (install.Result, error) {
	encoded, err := json.Marshal(meta)
	if err != nil {
		return install.Result{}, err
	}
	body := newMultipartBody()
	body.addField("meta", string(encoded))
	if remotePath != "" {
		if err := body.addFile("binary", remotePath); err != nil {
			return install.Result{}, err
		}
	}
	req, err := c.NewRequest(http.MethodPost, "/api/remote-agent/install/stream", body.reader())
	if err != nil {
		return install.Result{}, err
	}
	req.Header.Set("Content-Type", body.contentType())
	req.Header.Set("Accept", "text/event-stream")
	result, err := c.streamSSERequest(req, handler)
	if err != nil {
		return install.Result{}, err
	}
	var res install.Result
	if err := decodeDoneDocument(result.Done, &res); err != nil {
		return install.Result{}, err
	}
	return res, nil
}

// ProjectGitInfo asks for the facts about a checkout on the server.
func (c *Client) ProjectGitInfo(req projectinfo.Request) (*projectinfo.Response, error) {
	var out projectinfo.Response
	err := c.postJSON("/api/remote-agent/project/git/info", req, &out)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// decodeDoneDocument pulls the document out of a done frame: the stream endpoints
// answer with {"document": …}, and a plain object is accepted too.
func decodeDoneDocument(done map[string]any, into any) error {
	if done == nil {
		return fmt.Errorf("the stream ended without a document")
	}
	doc, ok := done["document"]
	if !ok {
		doc = done
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return json.Unmarshal(encoded, into)
}
