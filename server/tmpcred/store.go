// Package tmpcred wires the shared credential-lifecycle store to this server's
// data directory. The implementation lives in dot-pkgs (file/tmpcred) so other
// services can reuse it; this package only binds it to the server data dir and
// re-exports the types so server code keeps a single import.
package tmpcred

import (
	dtmpcred "github.com/xhd2015/dot-pkgs/go-pkgs/file/tmpcred"

	"github.com/xhd2015/ai-critic/server/config"
)

// Types re-exported from the shared implementation.
type (
	File          = dtmpcred.File
	Entry         = dtmpcred.Entry
	FileEntry     = dtmpcred.FileEntry
	Journal       = dtmpcred.Journal
	ConflictError = dtmpcred.ConflictError
)

// Constants re-exported from the shared implementation.
const (
	Prefix       = dtmpcred.Prefix
	DigestScheme = dtmpcred.DigestScheme
	OnlyMode     = dtmpcred.OnlyMode
	MaxFileSize  = dtmpcred.DefaultMaxFileSize
	JournalName  = dtmpcred.JournalName
)

// Obfuscate encodes credential bytes for transport.
func Obfuscate(plain []byte) string { return dtmpcred.Obfuscate(plain) }

// Decode reverses Obfuscate.
func Decode(data string) ([]byte, error) { return dtmpcred.Decode(data) }

// Store is the process-wide store bound to this server's data directory. The
// startup recovery and every request must use this one instance.
var Store = dtmpcred.New(dtmpcred.Options{Dir: config.TmpCredDir})
