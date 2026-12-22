package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// StreamEvent is one decoded SSE JSON payload from a streaming endpoint.
// IsKeepaliveEvent reports whether a frame exists only to keep the connection
// alive (an SSE progress frame with status "keepalive", or an NDJSON heartbeat).
// Callers never see these.
func IsKeepaliveEvent(ev StreamEvent) bool {
	if ev.Type == "heartbeat" || ev.Type == "keepalive" {
		return true
	}
	return ev.Type == "progress" && ev.Status == "keepalive"
}

type StreamEvent struct {
	Type         string
	Message      string
	Verbatim     bool
	ID           string
	Layer        string
	Name         string
	Status       string
	Detail       string
	Hint         string
	TryURL       string
	ServerStatus map[string]any
}

// StreamResult is returned by Client.Stream after a successful SSE session.
type StreamResult struct {
	Events []StreamEvent
	Done   map[string]any
}

// Stream consumes an SSE response, collecting events until done or error.
func (c *Client) Stream(method, path string, body any) (*StreamResult, error) {
	var result StreamResult
	err := c.consumeStream(method, path, body, func(ev StreamEvent, raw map[string]any) error {
		result.Events = append(result.Events, ev)
		switch ev.Type {
		case "error":
			msg := ev.Message
			if msg == "" {
				msg = "stream failed"
			}
			return errors.New(msg)
		case "done":
			result.Done = raw
		}
		return nil
	})
	if err != nil {
		return &result, err
	}
	if result.Done == nil {
		return &result, fmt.Errorf("stream ended without completion event")
	}
	return &result, nil
}

// StreamRawBody sends a non-JSON request body for streaming endpoints.
type StreamRawBody struct {
	Reader      io.Reader
	ContentType string
}

func (c *Client) consumeStream(method, path string, body any, onEvent func(StreamEvent, map[string]any) error) error {
	bodyReader, contentType, err := streamBody(body)
	if err != nil {
		return err
	}
	_, err = c.consumeRawStream(context.Background(), method, path, contentType, bodyReader, onEvent)
	return err
}

// streamBody turns ConsumeStream's body argument into a reader and its
// content type: a raw body keeps its own, anything else is JSON.
func streamBody(body any) (io.Reader, string, error) {
	if body == nil {
		return nil, "", nil
	}
	if raw, ok := body.(StreamRawBody); ok {
		return raw.Reader, raw.ContentType, nil
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, "", fmt.Errorf("marshal request: %w", err)
	}
	return bytes.NewReader(payload), "application/json", nil
}

// ConsumeRawStream is ConsumeStream for a body that is already bytes with its
// own content type (a gitp2p multipart bundle) and for a caller with a context.
func (c *Client) ConsumeRawStream(ctx context.Context, method, path, contentType string, body io.Reader, onEvent func(StreamEvent, map[string]any) error) (map[string]any, error) {
	return c.consumeRawStream(ctx, method, path, contentType, body, onEvent)
}

func (c *Client) consumeRawStream(ctx context.Context, method, path, contentType string, body io.Reader, onEvent func(StreamEvent, map[string]any) error) (map[string]any, error) {
	req, err := c.NewRequest(method, path, body)
	if err != nil {
		return nil, err
	}
	req = req.WithContext(ctx)
	req.Header.Set("Accept", "text/event-stream")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, readAPIError(resp)
	}

	return ConsumeEventStream(resp.Body, onEvent)
}

// ConsumeEventStream decodes an SSE body: onEvent sees every frame in order,
// keepalives are dropped, and the "done" frame's fields are returned. A body
// that ends without a done frame is an error, so a cut connection is never
// mistaken for a completed run. Callers that got the body over another
// transport (gitp2p's tunnel peer) use this instead of a Client.
func ConsumeEventStream(r io.Reader, onEvent func(StreamEvent, map[string]any) error) (map[string]any, error) {
	scanner := bufio.NewScanner(r)
	// Large homes can produce multi-MB SSE data: lines: cap at 32 MiB per frame.
	scanner.Buffer(make([]byte, 256*1024), 32*1024*1024)

	var done map[string]any
	var sawDone bool
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		ev, raw, err := decodeStreamEvent(payload)
		if err != nil {
			return nil, fmt.Errorf("decode stream event: %w", err)
		}
		if IsKeepaliveEvent(ev) {
			// A keepalive only keeps the connection alive between real frames; it is
			// not something a caller can act on, so it never reaches one.
			continue
		}
		if onEvent != nil {
			if err := onEvent(ev, raw); err != nil {
				return nil, err
			}
		}
		if ev.Type == "done" {
			sawDone = true
			done = raw
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read stream: %w", err)
	}
	if !sawDone {
		return nil, fmt.Errorf("stream ended without completion event")
	}
	return done, nil
}

// ConsumeStream invokes onEvent for each frame as it arrives, enabling incremental handlers.
func (c *Client) ConsumeStream(method, path string, body any, onEvent func(StreamEvent, map[string]any) error) (map[string]any, error) {
	bodyReader, contentType, err := streamBody(body)
	if err != nil {
		return nil, err
	}
	return c.consumeRawStream(context.Background(), method, path, contentType, bodyReader, onEvent)
}

func decodeStreamEvent(payload string) (StreamEvent, map[string]any, error) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		return StreamEvent{}, nil, err
	}

	ev := StreamEvent{
		Type:     stringField(raw, "type"),
		Message:  stringField(raw, "message"),
		Verbatim: boolField(raw, "verbatim"),
		ID:       stringField(raw, "id"),
		Layer:    stringField(raw, "layer"),
		Name:     stringField(raw, "name"),
		Status:   stringField(raw, "status"),
		Detail:   stringField(raw, "detail"),
		Hint:     stringField(raw, "hint"),
		TryURL:   stringField(raw, "try_url"),
	}

	switch t := raw["type"]; t {
	case "log":
		ev.Type = "log"
		if ev.Message == "" {
			ev.Message = stringField(raw, "message")
		}
	case "progress":
		ev.Type = "progress"
	case "section":
		ev.Type = "section"
	case "meta":
		ev.Type = "meta"
		if status, ok := raw["server_status"].(map[string]any); ok {
			ev.ServerStatus = status
		}
	case "done":
		ev.Type = "done"
	case "error":
		ev.Type = "error"
	}

	return ev, raw, nil
}

func stringField(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func boolField(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	b, _ := v.(bool)
	return b
}
