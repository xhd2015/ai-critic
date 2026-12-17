// Package install places one already-built binary on the server as a pod user:
// it plans the destination inside that user's home, writes the file as that user,
// and keeps ~/.local/bin on their PATH. The client builds; this side installs.
package install

import (
	"fmt"
	"path"
	"strings"
)

// Dest is where a binary goes and which existing copies of it are kept in step.
type Dest struct {
	// Primary is always <home>/.local/bin/<bin>: one predictable place, and the
	// PATH checker below puts it in front of anything else.
	Primary string `json:"primary"`
	// Extras are copies already on the user's PATH (a ~/go/bin binary, GOBIN,
	// GOPATH/bin): the same build is written to them so nothing stale shadows it.
	Extras []string `json:"extras,omitempty"`
	// SystemWarning is set when a copy outside the home shadows the primary: that
	// copy is never overwritten.
	SystemWarning string `json:"system_warning,omitempty"`
}

// PlanDest answers where bin goes for a user whose home is home, given what the
// server saw on that user's PATH and in their go environment.
func PlanDest(bin, home, lookPath, gobin, gopath string) Dest {
	localBin := path.Join(home, ".local", "bin", bin)
	dest := Dest{Primary: localBin}
	if home == "" {
		return dest
	}
	if strings.TrimSpace(lookPath) != "" {
		if underHome(lookPath, home) {
			dest.Extras = appendUnique(dest.Extras, lookPath, home, localBin)
		} else {
			dest.SystemWarning = fmt.Sprintf("remote LookPath is %s; not overwriting a system path", lookPath)
		}
	}
	if gobin = strings.TrimSpace(gobin); gobin != "" {
		dest.Extras = appendUnique(dest.Extras, path.Join(gobin, bin), home, localBin)
	}
	if gopath = strings.TrimSpace(gopath); gopath != "" {
		if i := strings.IndexByte(gopath, ':'); i >= 0 {
			gopath = gopath[:i]
		}
		dest.Extras = appendUnique(dest.Extras, path.Join(gopath, "bin", bin), home, localBin)
	}
	return dest
}

func appendUnique(list []string, candidate, home, localBin string) []string {
	if candidate == "" || candidate == localBin || !underHome(candidate, home) {
		return list
	}
	for _, existing := range list {
		if existing == candidate {
			return list
		}
	}
	return append(list, candidate)
}

// underHome reports whether p is home or inside it.
func underHome(p, home string) bool {
	p, home = path.Clean(p), path.Clean(home)
	if home == "" {
		return false
	}
	if p == home || strings.HasPrefix(p, home+"/") {
		return true
	}
	return false
}

// WritesLocalBin reports whether the plan writes into <home>/.local/bin (and so
// whether the PATH checker is needed).
func WritesLocalBin(dest Dest, home string) bool {
	localDir := path.Join(home, ".local", "bin")
	if path.Dir(dest.Primary) == localDir {
		return true
	}
	for _, extra := range dest.Extras {
		if path.Dir(extra) == localDir {
			return true
		}
	}
	return false
}
