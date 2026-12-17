package install

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/xhd2015/ai-critic/server/streaming/progress"
	shelllocalbin "github.com/xhd2015/dot-pkgs/go-pkgs/shell/localbin"
)

// cmdPattern is the only shape a binary name may have: it becomes a file name.
var cmdPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// userPattern bounds the account name; the server resolves the rest.
var userPattern = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// Meta is the structured half of an install request: what to install, for whom,
// and whether to do it. No command text — the server decides everything else.
type Meta struct {
	Cmd     string `json:"cmd"`
	User    string `json:"user,omitempty"`
	GOOS    string `json:"goos,omitempty"`
	GOARCH  string `json:"goarch,omitempty"`
	DryRun  bool   `json:"dry_run"`
	NoPath  bool   `json:"no_path,omitempty"` // skip the PATH checker
	Verbose bool   `json:"verbose,omitempty"`
}

// Result is what one install did.
type Result struct {
	Cmd         string   `json:"cmd"`
	User        string   `json:"user,omitempty"`
	Home        string   `json:"home"`
	Primary     string   `json:"primary"`
	Extras      []string `json:"extras,omitempty"`
	PathUpdated []string `json:"path_updated,omitempty"`
	Warning     string   `json:"warning,omitempty"`
	DryRun      bool     `json:"dry_run"`
}

// RegisterAPI registers the install endpoint: one entry for the whole remote
// half of `remote-agent install`, streamed so the client shows progress.
func RegisterAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/remote-agent/install/stream", handleInstall)
}

func handleInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	reader, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "expected multipart/form-data with a meta part: "+err.Error(), http.StatusBadRequest)
		return
	}
	var meta Meta
	var staged string
	for {
		part, nextErr := reader.NextPart()
		if nextErr == io.EOF {
			break
		}
		if nextErr != nil {
			http.Error(w, "read multipart body: "+nextErr.Error(), http.StatusBadRequest)
			return
		}
		switch part.FormName() {
		case "meta":
			if err := json.NewDecoder(io.LimitReader(part, 1<<20)).Decode(&meta); err != nil {
				http.Error(w, "invalid meta: "+err.Error(), http.StatusBadRequest)
				return
			}
		case "binary":
			tmp, err := os.CreateTemp("", "install-upload-*")
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			staged = tmp.Name()
			if _, err := io.Copy(tmp, part); err != nil {
				tmp.Close()
				os.Remove(staged)
				http.Error(w, "receive binary: "+err.Error(), http.StatusBadRequest)
				return
			}
			if err := tmp.Close(); err != nil {
				os.Remove(staged)
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		default:
			// Unknown parts are ignored on purpose: the request shape is fixed.
		}
	}
	if staged != "" {
		defer os.Remove(staged)
	}
	if err := Validate(meta, staged); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	pw := progress.NewWriter(w)
	if pw == nil {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	emit := func(message string) { _ = pw.EmitLog(message, true) }

	res, err := Run(meta, staged, emit)
	if err != nil {
		_ = pw.EmitError(err.Error())
		return
	}
	_ = pw.EmitDone(map[string]any{"document": res})
}

// Validate checks the request shape before anything runs.
func Validate(meta Meta, staged string) error {
	if !cmdPattern.MatchString(meta.Cmd) {
		return fmt.Errorf("invalid command name %q", meta.Cmd)
	}
	if meta.User != "" && !userPattern.MatchString(meta.User) {
		return fmt.Errorf("invalid user name %q", meta.User)
	}
	if !meta.DryRun && staged == "" {
		return fmt.Errorf("the binary part is required unless dry_run is set")
	}
	return nil
}

// Run plans the destination, writes the binary as the target user, and keeps
// ~/.local/bin on that user's PATH.
func Run(meta Meta, staged string, emit func(string)) (Result, error) {
	account, err := resolveAccount(meta.User)
	if err != nil {
		return Result{}, err
	}
	res := Result{Cmd: meta.Cmd, User: meta.User, Home: account.Home, DryRun: meta.DryRun}

	who := meta.User
	if who == "" {
		who = "server user"
	}
	emit(fmt.Sprintf("target    %s  (~ = %s)", who, account.Home))

	lookPath, _ := lookOnPath(account, meta.Cmd)
	gobin, gopath := goEnv(account)
	dest := PlanDest(meta.Cmd, account.Home, lookPath, gobin, gopath)
	res.Primary, res.Extras, res.Warning = dest.Primary, dest.Extras, dest.SystemWarning
	if dest.SystemWarning != "" {
		emit("warning: " + dest.SystemWarning)
	}
	if len(dest.Extras) > 0 {
		emit(fmt.Sprintf("also      %s", strings.Join(dest.Extras, ", ")))
	}

	if meta.DryRun {
		emit(fmt.Sprintf("upload    would write %s", dest.Primary))
		if WritesLocalBin(dest, account.Home) && !meta.NoPath {
			emit("path      would ensure ~/.local/bin on PATH")
		}
		return res, nil
	}

	if err := writeBinaryAs(account, staged, dest.Primary); err != nil {
		return res, err
	}
	emit(fmt.Sprintf("upload    %s", dest.Primary))
	for _, extra := range dest.Extras {
		if err := writeBinaryAs(account, staged, extra); err != nil {
			return res, fmt.Errorf("write %s: %w", extra, err)
		}
		emit(fmt.Sprintf("upload    %s", extra))
	}

	if WritesLocalBin(dest, account.Home) && !meta.NoPath {
		updated, err := ensureLocalBinPATH(account, emit)
		if err != nil {
			return res, err
		}
		res.PathUpdated = updated
	}
	return res, nil
}

// account is the pod user an install targets.
type account struct {
	Name  string
	UID   int
	GID   int
	Home  string
	Shell string
}

// resolveAccount answers the target account: the named one, or the server's own.
func resolveAccount(name string) (account, error) {
	if name == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return account{}, fmt.Errorf("resolve HOME: %w", err)
		}
		current, _ := user.Current()
		acc := account{Home: home, UID: os.Getuid(), GID: os.Getgid()}
		if current != nil {
			acc.Name, acc.Shell = current.Username, current.HomeDir
		}
		return acc, nil
	}
	u, err := user.Lookup(name)
	if err != nil {
		return account{}, fmt.Errorf("no user %q on this machine", name)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	return account{Name: name, UID: uid, GID: gid, Home: u.HomeDir}, nil
}

// writeBinaryAs writes src to dest as the account, through a temporary file in
// the same directory so a half-written binary never appears.
func writeBinaryAs(acc account, src, dest string) error {
	dir := filepath.Dir(dest)
	if err := mkdirAs(acc, dir); err != nil {
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".%s.incoming-%d", filepath.Base(dest), os.Getpid()))
	if err := os.WriteFile(tmp, data, 0o755); err != nil {
		return err
	}
	if os.Getuid() == 0 && (acc.UID != 0 || acc.GID != 0) {
		if err := os.Chown(tmp, acc.UID, acc.GID); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// mkdirAs creates dir and the levels it is missing, owned by the account: a
// root-owned directory in the user's home would lock them out of their own bin.
func mkdirAs(acc account, dir string) error {
	var missing []string
	for p := filepath.Clean(dir); ; p = filepath.Dir(p) {
		if _, err := os.Stat(p); err == nil {
			break
		}
		missing = append(missing, p)
		if next := filepath.Dir(p); next == p {
			break
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if os.Getuid() == 0 {
		for _, p := range missing {
			_ = os.Chown(p, acc.UID, acc.GID)
		}
	}
	return nil
}

// ensureLocalBinPATH keeps ~/.local/bin on the account's PATH with the shared
// checker block, written as that account.
func ensureLocalBinPATH(acc account, emit func(string)) ([]string, error) {
	canonical := shelllocalbin.CheckerBlock()
	var updated []string
	for _, rel := range []string{".bash_profile", ".bashrc", ".zshrc"} {
		target := path.Join(acc.Home, rel)
		action, err := patchRC(acc, target, canonical, true)
		if err != nil {
			return updated, err
		}
		if action == "created" || action == "appended" || action == "replaced" {
			updated = append(updated, target)
			emit(fmt.Sprintf("path      %s %s", action, "~"+"/"+rel))
		}
	}
	for _, rel := range []string{".zprofile", ".profile"} {
		target := path.Join(acc.Home, rel)
		if _, err := os.Stat(target); err != nil {
			continue
		}
		action, err := patchRC(acc, target, canonical, false)
		if err != nil {
			return updated, err
		}
		if action == "created" || action == "appended" || action == "replaced" {
			updated = append(updated, target)
			emit(fmt.Sprintf("path      %s %s", action, "~"+"/"+rel))
		}
	}
	return updated, nil
}

// patchRC applies the checker block to one rc file, as the account.
func patchRC(acc account, target, canonical string, create bool) (string, error) {
	data, err := os.ReadFile(target)
	if err != nil {
		if !os.IsNotExist(err) {
			return "", err
		}
		if !create {
			return "skipped", nil
		}
		if err := writeAs(acc, target, []byte(canonical)); err != nil {
			return "", err
		}
		return "created", nil
	}
	updated, action, _ := shelllocalbin.ApplyChecker(string(data), canonical)
	if action == "unchanged" {
		return action, nil
	}
	if err := writeAs(acc, target, []byte(updated)); err != nil {
		return "", err
	}
	return action, nil
}

func writeAs(acc account, target string, data []byte) error {
	tmp := target + ".install.tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if os.Getuid() == 0 {
		if err := os.Chown(tmp, acc.UID, acc.GID); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// lookOnPath answers the first copy of cmd the account's PATH resolves, using
// their login shell so their rc files count.
func lookOnPath(acc account, cmd string) (string, error) {
	for _, shell := range []string{"bash", "zsh"} {
		out, err := runAs(acc, shell, "-lc", "command -v "+shellQuote(cmd))
		if err != nil {
			continue
		}
		if p := strings.TrimSpace(out); p != "" {
			return p, nil
		}
	}
	return "", nil
}

// goEnv reads one value of the account's go environment.
func goEnv(acc account) (gobin, gopath string) {
	for _, key := range []string{"GOBIN", "GOPATH"} {
		out, err := runAs(acc, "bash", "-lc", "go env "+key)
		if err != nil {
			continue
		}
		if key == "GOBIN" {
			gobin = strings.TrimSpace(out)
		} else {
			gopath = strings.TrimSpace(out)
		}
	}
	return gobin, gopath
}
