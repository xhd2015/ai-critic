// Package downloads serves files a machine puts under <DataDir>/downloads to
// whoever may have them: GET /download/<name>, with an access list per file in
// <DataDir>/downloads/config.json.
//
// There is no directory listing. A name the file does not allow, a name nobody
// asked for, a dotfile and config.json itself all answer 404, so the only thing
// a request learns is whether it got the bytes.
package downloads

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// File is one entry of the access list.
type File struct {
	// Name is the file name under the downloads directory. It is a single
	// path segment: no separator, no "..", and never a dotfile or config.json.
	Name string `json:"name"`
	// Description is for a human reading the config; it grants nothing.
	Description string `json:"description,omitempty"`
	// Auth says whether the server's own authentication is required (cookie or
	// Bearer against the credentials file). Absent means yes: a file is never
	// public by accident, only by an explicit false.
	Auth *bool `json:"auth,omitempty"`
	// Token, when set, is one more way in: a request carrying it (Bearer or
	// ?token=) may download this file. The server's own authentication still
	// works as well.
	Token string `json:"token,omitempty"`
}

// Config is the whole config.json document.
type Config struct {
	Files []File `json:"files"`
}

const configFileName = "config.json"

// LoadConfig reads and decodes <dir>/config.json. Unknown fields are an error
// (a misspelt "auth" must not quietly mean "public"), and so is trailing
// content; the caller then serves nothing, which is the safe reading of a
// config nobody can parse.
func LoadConfig(dir string) (*Config, error) {
	path := filepath.Join(dir, configFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("%s: trailing content after the JSON document", path)
	}
	return &cfg, nil
}

// index maps an allowed file name to its entry: the first entry for a name
// wins, an entry whose name cannot be a file under the directory is dropped,
// and each of those is reported to warn.
func (c *Config) index(warn func(format string, args ...any)) map[string]File {
	allowed := make(map[string]File, len(c.Files))
	for _, f := range c.Files {
		if !ValidName(f.Name) {
			warn("downloads: ignoring entry %q: not a downloadable file name", f.Name)
			continue
		}
		if _, seen := allowed[f.Name]; seen {
			warn("downloads: ignoring duplicate entry %q: the first one wins", f.Name)
			continue
		}
		allowed[f.Name] = f
	}
	return allowed
}

// ValidName reports whether name can be a downloadable file: one path segment,
// not a dotfile, not config.json.
func ValidName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.HasPrefix(name, ".") || name == configFileName {
		return false
	}
	if strings.ContainsAny(name, "/\\\x00\r\n") {
		return false
	}
	return true
}
