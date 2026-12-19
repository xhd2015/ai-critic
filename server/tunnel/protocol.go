// Package tunnel implements the Tunnel Service: a server-owned listener that
// accepts outbound WebSocket peers from other hosts through a signed URL, then
// lets this host run commands on those peers (`--tunnel <name> exec ...`).
//
// Register gate (see server/tunnelauth):
//
//  1. X-Ai-Critic-Client-Fingerprint header, obfuscated UTC date + random
//     sha256; shape or date mismatch -> 403 Forbidden.
//  2. token query parameter minted by `service --sys tunnel sign`; unknown,
//     expired or name-bound mismatch -> 401 Unauthorized.
//  3. legal peer name -> 400.
package tunnel

// Frame is one JSON message on the peer WebSocket.
//
// Types:
//
//	hello  (client -> server)       Name, Host, Version
//	exec   (server -> client)       ID, Argv, Stdin
//	stdout (client -> server)       ID, Data
//	stderr (client -> server)       ID, Data
//	exit   (client -> server)       ID, Code
//	error  (client -> server)       ID, Message
type Frame struct {
	Type    string   `json:"type"`
	ID      string   `json:"id,omitempty"`
	Data    string   `json:"data,omitempty"`
	Code    int      `json:"code,omitempty"`
	Message string   `json:"message,omitempty"`
	Argv    []string `json:"argv,omitempty"`
	Stdin   []byte   `json:"stdin,omitempty"`
	Name    string   `json:"name,omitempty"`
	Host    string   `json:"host,omitempty"`
	Version string   `json:"version,omitempty"`
}

// Frame type constants.
const (
	FrameHello  = "hello"
	FrameExec   = "exec"
	FrameStdout = "stdout"
	FrameStderr = "stderr"
	FrameExit   = "exit"
	FrameError  = "error"
)

// ExecRequest is the body of POST /api/tunnel/exec.
type ExecRequest struct {
	Tunnel string   `json:"tunnel"`
	Argv   []string `json:"argv"`
	Stdin  []byte   `json:"stdin,omitempty"`
}

// Event is one NDJSON record streamed by POST /api/tunnel/exec. It mirrors
// client.ExecEvent so the CLI can print tunnel exec output exactly like a
// direct `exec`.
type Event struct {
	Type    string `json:"type"`
	Data    string `json:"data,omitempty"`
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// PeerStatus is the UI/CLI-visible state of one registered peer.
type PeerStatus struct {
	Name        string `json:"name"`
	State       string `json:"state"`
	ConnectedAt string `json:"connectedAt"`
	Connected   bool   `json:"connected"`
	Host        string `json:"host,omitempty"`
	Version     string `json:"version,omitempty"`
	RemoteAddr  string `json:"remoteAddr,omitempty"`
}
