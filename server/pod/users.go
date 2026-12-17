package pod

import (
	"fmt"
	"os/exec"
	"os/user"
	"regexp"
	"strconv"
	"strings"
)

// userNamePattern and userShellPattern are the only shapes a request may name:
// the account name is handed to useradd, so it cannot be free text.
var (
	userNamePattern = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	userShells      = map[string]bool{"/bin/bash": true, "/bin/sh": true, "/bin/zsh": true}
	groupPattern    = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
)

// UserRequest is one account a caller wants to exist. No command text: the
// server decides how a user is created.
type UserRequest struct {
	Name   string   `json:"name"`
	Groups []string `json:"groups,omitempty"`
	Shell  string   `json:"shell,omitempty"`
}

// UserResult is what happened to one account.
type UserResult struct {
	Name        string   `json:"name"`
	UserID      int      `json:"uid,omitempty"`
	Home        string   `json:"home,omitempty"`
	Existed     bool     `json:"existed"`
	Created     bool     `json:"created"`
	GroupsAdded []string `json:"groups_added,omitempty"`
	OK          bool     `json:"ok"`
	Error       string   `json:"error,omitempty"`
}

// ValidateUserRequest checks a request before anything runs.
func ValidateUserRequest(req UserRequest) error {
	if !userNamePattern.MatchString(req.Name) {
		return fmt.Errorf("invalid user name %q", req.Name)
	}
	if req.Shell != "" && !userShells[req.Shell] {
		return fmt.Errorf("shell %q is not allowed (want /bin/bash, /bin/sh or /bin/zsh)", req.Shell)
	}
	for _, g := range req.Groups {
		if !groupPattern.MatchString(g) {
			return fmt.Errorf("invalid group name %q", g)
		}
	}
	return nil
}

// EnsureUser creates the account when it is missing and adds the groups asked
// for. Every step is an argv (never a shell), so nothing is re-parsed.
func EnsureUser(req UserRequest, dryRun bool, emit func(string)) (UserResult, error) {
	res := UserResult{Name: req.Name}
	if err := ValidateUserRequest(req); err != nil {
		res.Error = err.Error()
		return res, err
	}

	if existing, err := user.Lookup(req.Name); err == nil {
		res.Existed, res.OK = true, true
		res.Home = existing.HomeDir
		res.UserID, _ = strconv.Atoi(existing.Uid)
		emit(fmt.Sprintf("user      %s already exists (%s)", req.Name, existing.HomeDir))
	} else {
		if dryRun {
			emit(fmt.Sprintf("user      would create %s", req.Name))
			res.OK = true
			return res, nil
		}
		shell := req.Shell
		if shell == "" {
			shell = "/bin/bash"
		}
		if out, err := runCommand("useradd", "-m", "-s", shell, req.Name); err != nil {
			res.Error = strings.TrimSpace(out + " " + err.Error())
			return res, fmt.Errorf("useradd %s: %s", req.Name, res.Error)
		}
		res.Created, res.OK = true, true
		if created, err := user.Lookup(req.Name); err == nil {
			res.Home = created.HomeDir
			res.UserID, _ = strconv.Atoi(created.Uid)
		}
		emit(fmt.Sprintf("user      created %s (%s)", req.Name, res.Home))
	}

	if len(req.Groups) == 0 {
		return res, nil
	}
	// Groups are only added when the account is not in them already.
	missing := missingGroups(req.Name, req.Groups)
	if len(missing) == 0 {
		emit(fmt.Sprintf("user      %s is already in %s", req.Name, strings.Join(req.Groups, ",")))
		return res, nil
	}
	if dryRun {
		emit(fmt.Sprintf("user      would add %s to %s", req.Name, strings.Join(missing, ",")))
		return res, nil
	}
	args := []string{"-aG", strings.Join(missing, ","), req.Name}
	if out, err := runCommand("usermod", args...); err != nil {
		res.OK = false
		res.Error = strings.TrimSpace(out + " " + err.Error())
		return res, fmt.Errorf("usermod %s: %s", req.Name, res.Error)
	}
	res.GroupsAdded = append([]string(nil), req.Groups...)
	emit(fmt.Sprintf("user      %s added to %s", req.Name, strings.Join(req.Groups, ",")))
	return res, nil
}

// missingGroups answers which of the groups the account is not in yet.
func missingGroups(name string, groups []string) []string {
	out, err := runCommand("id", "-nG", name)
	if err != nil {
		return append([]string(nil), groups...)
	}
	have := map[string]bool{}
	for _, g := range strings.Fields(out) {
		have[g] = true
	}
	var missing []string
	for _, g := range groups {
		if !have[g] {
			missing = append(missing, g)
		}
	}
	return missing
}

// runCommand runs one argv and answers its combined output.
func runCommand(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return string(out), err
}
