// Package projectinfo answers the few facts about a checkout on the server that
// the client's project commands need: its origin url, and whether a ref exists.
// The client asks for facts, not for a git command.
package projectinfo

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// refPattern bounds a ref argument: a full ref, a short branch name, or a commit
// id. Nothing that could be read as a git option is accepted.
var refPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/+-]{0,200}$`)

// Request asks about one directory on the server.
type Request struct {
	Dir string `json:"dir"`
	Ref string `json:"ref,omitempty"`
}

// Response is what the client gets.
type Response struct {
	Dir       string `json:"dir"`
	Origin    string `json:"origin,omitempty"`
	OriginErr string `json:"origin_error,omitempty"`
	Head      string `json:"head,omitempty"`
	Ref       string `json:"ref,omitempty"`
	RefExists bool   `json:"ref_exists,omitempty"`
	RefErr    string `json:"ref_error,omitempty"`
}

// RegisterAPI registers the project info endpoint (JSON: one small lookup).
func RegisterAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/remote-agent/project/git/info", handleInfo)
}

func handleInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req Request
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid request: "+err.Error(), http.StatusBadRequest)
		return
	}
	res, err := Info(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

// Info reads the facts for one directory.
func Info(req Request) (Response, error) {
	dir := strings.TrimSpace(req.Dir)
	if dir == "" || !filepath.IsAbs(dir) {
		return Response{}, fmt.Errorf("dir must be an absolute path")
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return Response{}, fmt.Errorf("%s is not a directory on this server", dir)
	}
	if ref := strings.TrimSpace(req.Ref); ref != "" && !refPattern.MatchString(ref) {
		return Response{}, fmt.Errorf("invalid ref %q", ref)
	}
	res := Response{Dir: dir, Ref: strings.TrimSpace(req.Ref)}

	if out, err := git(dir, "remote", "get-url", "origin"); err == nil {
		res.Origin = strings.TrimSpace(out)
	} else {
		res.OriginErr = "no origin remote"
	}
	if out, err := git(dir, "rev-parse", "--short", "HEAD"); err == nil {
		res.Head = strings.TrimSpace(out)
	}
	if res.Ref != "" {
		if _, err := git(dir, "show-ref", "--verify", res.Ref); err == nil {
			res.RefExists = true
		} else if _, err := git(dir, "rev-parse", "--verify", "--quiet", res.Ref+"^{commit}"); err == nil {
			res.RefExists = true
		} else {
			res.RefErr = "not found"
		}
	}
	return res, nil
}

// git runs one argv in dir; the ref is passed after "--" style arguments only,
// and never as an option.
func git(dir string, args ...string) (string, error) {
	full := append([]string{"-C", dir}, args...)
	out, err := exec.Command("git", full...).Output()
	return string(out), err
}
