package portforward

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// Combined port stream.
//
// The web client used to hold two permanent EventSource connections: one for the
// port-forward list and one for local listening ports. A browser opens at most
// six HTTP/1.1 connections per origin, and the origin speaks HTTP/1.1 (no h2
// multiplexing), so those two streams permanently consumed a third of the pool
// and the page's other requests queued behind them. That is invisible over the
// Cloudflare tunnel (h2) but costs 200-500ms per request on a direct ZeroTier
// connection to the origin, where RTT is ~160ms.
//
// One stream carrying both snapshots frees a slot. Each event is a normal SSE
// `data:` frame whose payload names the section it replaces, so a client that
// only cares about one of them can ignore the other.

// portsSnapshot is one frame of the combined stream. The two sections arrive
// independently: a change in forwards must not force a re-send of the local
// port list, which is produced by an lsof scan.
type portsSnapshot struct {
	// Forwards is the managed port-forward list. Nil when unchanged.
	Forwards *json.RawMessage `json:"forwards,omitempty"`
	// Local is the local listening port list. Nil when unchanged.
	Local *json.RawMessage `json:"local,omitempty"`
	// LocalError reports why the local port scan could not run, e.g. a missing
	// lsof. Fatal means the client should stop retrying.
	LocalError string `json:"localError,omitempty"`
	LocalFatal bool   `json:"localFatal,omitempty"`
}

// handleCombinedPortEvents streams both snapshots over a single SSE connection.
func handleCombinedPortEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// Prevent a proxy from buffering the stream; without this an idle stream
	// delivers nothing until it closes, which never happens.
	w.Header().Set("X-Accel-Buffering", "no")

	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}

	// Last payload sent per section, so an unchanged section is not re-sent.
	var lastForward, lastLocal string
	sendForwards := func(force bool) bool {
		data, err := json.Marshal(defaultManager.List())
		if err != nil {
			return true
		}
		if !force && string(data) == lastForward {
			return true
		}
		lastForward = string(data)
		raw := json.RawMessage(data)
		frame, err := json.Marshal(portsSnapshot{Forwards: &raw})
		if err != nil {
			return true
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", frame); err != nil {
			return false
		}
		flush()
		return true
	}
	sendLocal := func(force bool) bool {
		ports, err := getListeningPorts()
		if err != nil {
			if lastLocal == "" {
				// Report the failure once so the UI can explain the empty list.
				frame, _ := json.Marshal(portsSnapshot{LocalError: err.Error(), LocalFatal: true})
				if _, werr := fmt.Fprintf(w, "data: %s\n\n", frame); werr != nil {
					return false
				}
				lastLocal = "error"
				flush()
			}
			return true
		}
		data, err := json.Marshal(ports)
		if err != nil {
			return true
		}
		if !force && string(data) == lastLocal {
			return true
		}
		lastLocal = string(data)
		raw := json.RawMessage(data)
		frame, err := json.Marshal(portsSnapshot{Local: &raw})
		if err != nil {
			return true
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", frame); err != nil {
			return false
		}
		flush()
		return true
	}

	// Bootstrap both sections immediately: the page renders from this frame.
	if !sendForwards(true) || !sendLocal(true) {
		return
	}

	subID, changes := defaultManager.Subscribe()
	defer defaultManager.Unsubscribe(subID)

	// Forwards are push-driven with a slow safety poll (bootstrap recovery runs
	// outside the manager); local ports come from an lsof scan, so they are
	// polled, matching the previous 3s cadence of the dedicated stream.
	forwardTick := time.NewTicker(2 * time.Second)
	defer forwardTick.Stop()
	localTick := time.NewTicker(3 * time.Second)
	defer localTick.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case _, ok := <-changes:
			if !ok {
				return
			}
			if !sendForwards(false) {
				return
			}
		case <-forwardTick.C:
			if !sendForwards(false) {
				return
			}
		case <-localTick.C:
			if !sendLocal(false) {
				return
			}
		}
	}
}
