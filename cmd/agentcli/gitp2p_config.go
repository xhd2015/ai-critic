package agentcli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xhd2015/ai-critic/cmd/agentcli/testhooks"
)

// gitp2p keeps two things per machine that are nobody else's business: the
// owner id it records on a remote worktree, and the scratch repository that
// receives objects only the other side has. Both used to live in devnet's home
// directory because devnet was the only host; the CLI now keeps them in its own
// store and an embedder (devnet) names its own paths through
// Remote.GitP2P, so each host owns its state and neither writes into the
// other's home.
//
// The file is separate from <profile>-config.json on purpose: the macOS app and
// the config web UI rewrite that file and would drop unknown fields (the alias
// store is separate for the same reason).

const (
	gitp2pConfigVersion = 1
	ownerIDEnv          = "GITP2P_OWNER_ID"
	// legacyOwnerIDEnv and legacyDevnetHomeEnv are devnet's names from before
	// the store moved. They stay readable so an existing machine keeps the id
	// its remote worktrees were claimed with; writing them is not supported.
	legacyOwnerIDEnv    = "DEVNET_OWNER_ID"
	legacyDevnetHomeEnv = "DEVNET_HOME"
)

// gitp2pConfig is the persisted per-machine gitp2p record.
type gitp2pConfig struct {
	Version int `json:"version"`
	// OwnerID is the identity recorded as the owner of a remote worktree. It is
	// the value that decides whether a worktree belongs to this checkout.
	OwnerID string `json:"owner_id,omitempty"`
	// ScratchDir is the cache root; empty means <config dir>/gitp2p-scratch.
	ScratchDir string `json:"scratch_dir,omitempty"`
}

// gitp2pOptionsOf is the gitp2p configuration of the current invocation: what
// the embedder passed on Remote, or the zero value (the CLI's own defaults).
func gitp2pOptionsOf() GitP2POptions {
	if seededRemote == nil {
		return GitP2POptions{}
	}
	return seededRemote.GitP2P
}

// gitp2pConfigPath is where the record lives: the embedder's file when it named
// one, else ~/.ai-critic/<profile>-gitp2p.json.
func gitp2pConfigPath(opts GitP2POptions) (string, error) {
	if path := strings.TrimSpace(opts.ConfigFile); path != "" {
		return expandHome(path), nil
	}
	home, err := testhooks.UserHomeDir()
	if err != nil {
		return "", err
	}
	base := strings.TrimSuffix(active.ConfigFile, "-config.json")
	if base == "" || base == active.ConfigFile {
		base = strings.TrimSpace(active.Name)
	}
	if base == "" {
		base = "remote-agent"
	}
	return filepath.Join(home, ".ai-critic", base+"-gitp2p.json"), nil
}

// loadGitP2PConfig reads the record. A missing file is an empty record; a
// corrupt one is reported and treated as empty, because losing the owner id is
// not a reason to refuse a status.
func loadGitP2PConfig(opts GitP2POptions) (gitp2pConfig, string) {
	var cfg gitp2pConfig
	path, err := gitp2pConfigPath(opts)
	if err != nil || path == "" {
		return cfg, ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "warning: %v\n", err)
		}
		return cfg, path
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		fmt.Fprintf(os.Stderr, "warning: ignoring %s: %v\n", path, err)
		return gitp2pConfig{}, path
	}
	cfg.OwnerID = strings.TrimSpace(cfg.OwnerID)
	cfg.ScratchDir = strings.TrimSpace(cfg.ScratchDir)
	return cfg, path
}

func saveGitP2PConfig(opts GitP2POptions, cfg gitp2pConfig) error {
	path, err := gitp2pConfigPath(opts)
	if err != nil || path == "" {
		return err
	}
	cfg.Version = gitp2pConfigVersion
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(path, append(data, '\n')); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// legacyGitP2PHomes are the old per-machine directories whose owner id and
// cache entries a machine may still need, in order. The default is devnet's
// home (the CLI's home for years); an embedder names its own, and IgnoreLegacy
// turns the compatibility read off altogether.
func legacyGitP2PHomes(opts GitP2POptions) []string {
	if opts.IgnoreLegacy {
		return nil
	}
	if len(opts.LegacyHomes) > 0 {
		return opts.LegacyHomes
	}
	if home := devnetHomeDir(); home != "" {
		return []string{home}
	}
	return nil
}

// gitp2pOwnerID is the identity recorded as the owner of a remote worktree.
// Precedence: what the embedder passed, then the environment, then the recorded
// id, then an old devnet record (which is migrated into the config once), then
// this machine's hostname. Keeping the same value across the move matters: the
// remote record compares it, and a changed id reads as someone else's checkout.
func gitp2pOwnerID(opts GitP2POptions) string {
	if id := strings.TrimSpace(opts.OwnerID); id != "" {
		return id
	}
	if id := strings.TrimSpace(os.Getenv(ownerIDEnv)); id != "" {
		return id
	}
	cfg, path := loadGitP2PConfig(opts)
	if id := strings.TrimSpace(os.Getenv(legacyOwnerIDEnv)); id != "" {
		fmt.Fprintf(os.Stderr, "warning: %s is deprecated; use %s%s\n", legacyOwnerIDEnv, ownerIDEnv, configHint(path))
		return id
	}
	if cfg.OwnerID != "" {
		return cfg.OwnerID
	}
	for _, home := range legacyGitP2PHomes(opts) {
		id, err := readOwnerIDConfig(home)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", err)
			continue
		}
		if id == "" {
			continue
		}
		if !opts.DisableOwnerIDSeed {
			cfg.OwnerID = id
			if err := saveGitP2PConfig(opts, cfg); err != nil {
				fmt.Fprintf(os.Stderr, "warning: record owner_id in %s: %v\n", path, err)
			} else {
				fmt.Fprintf(os.Stderr, "note: recorded owner_id %q in %s (migrated from %s); %s is no longer read for gitp2p\n",
					id, path, filepath.Join(home, "config.json"), home)
			}
		}
		return id
	}
	return hostname()
}

func configHint(path string) string {
	if path == "" {
		return ""
	}
	return " (or record it in " + path + ")"
}

// gitp2pScratchBase is the directory that holds one scratch repository per
// local/remote pair: the embedder's directory, else the config's scratch_dir,
// else gitp2p-scratch beside the config file.
func gitp2pScratchBase(opts GitP2POptions) string {
	if dir := strings.TrimSpace(opts.ScratchDir); dir != "" {
		return expandHome(dir)
	}
	cfg, path := loadGitP2PConfig(opts)
	if cfg.ScratchDir != "" {
		return expandHome(cfg.ScratchDir)
	}
	if path == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(path), "gitp2p-scratch")
}

// migrateScratchEntry moves one cached repository from an old devnet directory
// to the current base, so a machine that was syncing before the move does not
// have to download its history again. A failure is a warning, not an error:
// the scratch repository is a cache, and an empty one is merely slower.
func migrateScratchEntry(opts GitP2POptions, base, key string) {
	target := filepath.Join(base, key)
	if _, err := os.Stat(target); err == nil {
		return
	}
	for _, home := range legacyGitP2PHomes(opts) {
		legacy := filepath.Join(home, "gitp2p-scratch", key)
		if _, err := os.Stat(legacy); err != nil {
			continue
		}
		if err := os.MkdirAll(base, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "warning: create %s: %v\n", base, err)
			return
		}
		if err := os.Rename(legacy, target); err != nil {
			fmt.Fprintf(os.Stderr, "warning: move %s to %s: %v (a fresh cache will be built)\n", legacy, target, err)
		}
		return
	}
}
