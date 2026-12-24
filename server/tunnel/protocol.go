// Package tunnel implements the Tunnel Service: a server-owned listener that
// accepts outbound WebSocket peers from other hosts through a signed URL, then
// lets this host run commands on those peers (`--tunnel <name> exec ...`) and,
// through the opaque transport layer, reach the server those peers host
// (docs/arch/opaque-transport-layer.md).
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
//	hello  (client -> server)       Name, Host, Version, Caps
//	exec   (server -> client)       ID, Argv, Stdin
//	stdout (client -> server)       ID, Data
//	stderr (client -> server)       ID, Data
//	exit   (client -> server)       ID, Code
//	error  (client -> server)       ID, Message
//
// And the opaque byte streams of the transport layer (see
// docs/arch/opaque-transport-layer.md):
//
//	dial     (server -> client)     ID
//	dial-ok  (client -> server)     ID
//	dial-err (client -> server)     ID, Message
//	data     (both)                 ID, Payload
//	eof      (both)                 ID
//	reset    (both)                 ID
type Frame struct {
	Type    string   `json:"type"`
	ID      string   `json:"id,omitempty"`
	Data    string   `json:"data,omitempty"`
	Code    int      `json:"code,omitempty"`
	Message string   `json:"message,omitempty"`
	Argv    []string `json:"argv,omitempty"`
	Stdin   []byte   `json:"stdin,omitempty"`
	// Payload carries the raw bytes of a byte-channel frame. It is separate
	// from Data, which is text: a byte channel must not be reinterpreted as
	// UTF-8 on the way through.
	Payload []byte `json:"payload,omitempty"`
	Name    string `json:"name,omitempty"`
	Host    string `json:"host,omitempty"`
	Version string `json:"version,omitempty"`
	// Caps are what the peer can do. A peer that does not list CapDial
	// predates the transport layer and cannot be dialled.
	Caps []string `json:"caps,omitempty"`
}

// Frame type constants.
const (
	FrameHello  = "hello"
	FrameExec   = "exec"
	FrameStdout = "stdout"
	FrameStderr = "stderr"
	FrameExit   = "exit"
	FrameError  = "error"

	FrameDial    = "dial"
	FrameDialOK  = "dial-ok"
	FrameDialErr = "dial-err"
	FrameData    = "data"
	FrameEOF     = "eof"
	FrameReset   = "reset"
)

// CapDial is the capability a peer advertises when it can open a byte stream
// to its forward target. Peers registered by an older remote-agent do not
// list it and are not dialled.
const CapDial = "dial"

// MaxStreamChunk is the largest payload one data frame carries. It is a
// variable so tests can lower it and exercise chunking without large buffers.
var MaxStreamChunk = 64 << 10

// HasCap reports whether f advertises cap.
func (f Frame) HasCap(cap string) bool {
	for _, c := range f.Caps {
		if c == cap {
			return true
		}
	}
	return false
}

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
	Name        string   `json:"name"`
	State       string   `json:"state"`
	ConnectedAt string   `json:"connectedAt"`
	Connected   bool     `json:"connected"`
	Host        string   `json:"host,omitempty"`
	Version     string   `json:"version,omitempty"`
	Caps        []string `json:"caps,omitempty"`
	RemoteAddr  string   `json:"remoteAddr,omitempty"`
}
