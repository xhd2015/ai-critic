package agentcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// scratchKeyOf is the directory name for one local/remote pair.
func scratchKeyOf(t *testing.T, local, remote string) string {
	t.Helper()
	full := scratchCacheDir(local, remote)
	if full == "" {
		t.Fatal("scratchCacheDir returned no directory")
	}
	return full
}

// TestScratchDirDefaultsUnderTheCLIStore: the cache moved out of devnet's home
// into the CLI's own store, beside the config file that names it.
func TestScratchDirDefaultsUnderTheCLIStore(t *testing.T) {
	home := isolateGitP2PHome(t)
	local, remote := "/Users/x/Projects/demo", "~/Projects/demo"

	got := scratchKeyOf(t, local, remote)
	wantBase := filepath.Join(home, ".ai-critic", "gitp2p-scratch")
	if !strings.HasPrefix(got, wantBase+string(filepath.Separator)) {
		t.Fatalf("scratch dir = %q, want one under %q", got, wantBase)
	}
	if again := scratchKeyOf(t, "/Users/x/Projects/demo", "~/Projects/demo"); again != got {
		t.Fatalf("the same pair mapped to two directories: %q then %q", got, again)
	}
	if other := scratchKeyOf(t, local, "~/Projects/other"); other == got {
		t.Fatalf("two pairs share one scratch dir: %q", got)
	}
	if _, err := os.Stat(filepath.Join(home, ".devnet")); !os.IsNotExist(err) {
		t.Fatalf("the default path touched ~/.devnet (err %v)", err)
	}
}

// TestScratchDirFromOptions: an embedder names its own cache root, and the
// config file's scratch_dir is the next source — both win over the default.
func TestScratchDirFromOptions(t *testing.T) {
	home := isolateGitP2PHome(t)
	local, remote := "/a/b", "~/b"

	t.Run("embedder option", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "cache")
		if got := gitp2pScratchBase(GitP2POptions{ScratchDir: dir}); got != dir {
			t.Fatalf("base = %q, want %q", got, dir)
		}
	})

	t.Run("tilde in the option is expanded", func(t *testing.T) {
		if got, want := gitp2pScratchBase(GitP2POptions{ScratchDir: "~/cache"}), filepath.Join(home, "cache"); got != want {
			t.Fatalf("base = %q, want %q", got, want)
		}
	})

	t.Run("config file scratch_dir", func(t *testing.T) {
		dir := filepath.Join(home, "custom-scratch")
		path := filepath.Join(home, ".ai-critic", "remote-agent-gitp2p.json")
		writeFileAt(t, path, `{"version":1,"owner_id":"mac-agent","scratch_dir":"`+dir+`"}`)
		if got := gitp2pScratchBase(GitP2POptions{}); got != dir {
			t.Fatalf("base = %q, want %q from the config", got, dir)
		}
		// A custom config file moves the default cache root with it.
		other := filepath.Join(t.TempDir(), "elsewhere", "gitp2p.json")
		writeFileAt(t, other, `{"version":1,"owner_id":"x"}`)
		if got, want := gitp2pScratchBase(GitP2POptions{ConfigFile: other}), filepath.Join(filepath.Dir(other), "gitp2p-scratch"); got != want {
			t.Fatalf("base = %q, want %q beside the config", got, want)
		}
		_ = local
		_ = remote
	})
}

// TestScratchMigratesTheDevnetCache: a machine that synced before the move
// keeps its cached repository instead of downloading the history again, and the
// old directory is left empty rather than deleted.
func TestScratchMigratesTheDevnetCache(t *testing.T) {
	home := isolateGitP2PHome(t)
	local, remote := "/Users/x/Projects/demo", "~/Projects/demo"

	// What the old layout looks like: ~/.devnet/gitp2p-scratch/<key>.
	sum := scratchKeyOf(t, local, remote)
	key := filepath.Base(sum)
	legacy := filepath.Join(home, ".devnet", "gitp2p-scratch", key)
	writeFileAt(t, filepath.Join(legacy, "HEAD"), "ref: refs/heads/main\n")

	got := scratchCacheDir(local, remote)
	if got != sum {
		t.Fatalf("scratch dir = %q, want %q", got, sum)
	}
	if _, err := os.Stat(filepath.Join(got, "HEAD")); err != nil {
		t.Fatalf("the cached repository did not move to %s: %v", got, err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("the old cache is still at %s (err %v)", legacy, err)
	}
	// The old home itself is not removed: devnet may keep other things there.
	if _, err := os.Stat(filepath.Join(home, ".devnet")); err != nil {
		t.Fatalf("the migration removed ~/.devnet: %v", err)
	}
}

// TestScratchMigrationYieldsToTheCurrentCache: an existing cache is never
// overwritten by an old one.
func TestScratchMigrationYieldsToTheCurrentCache(t *testing.T) {
	home := isolateGitP2PHome(t)
	local, remote := "/Users/x/Projects/demo", "~/Projects/demo"
	full := scratchKeyOf(t, local, remote)
	key := filepath.Base(full)
	writeFileAt(t, filepath.Join(home, ".devnet", "gitp2p-scratch", key, "OLD"), "old")
	writeFileAt(t, filepath.Join(full, "CURRENT"), "current")

	scratchCacheDir(local, remote)
	if _, err := os.Stat(filepath.Join(full, "CURRENT")); err != nil {
		t.Fatalf("the current cache was replaced: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".devnet", "gitp2p-scratch", key, "OLD")); err != nil {
		t.Fatalf("the old cache was dropped although the new one existed: %v", err)
	}
}

// TestScratchMigrationHonoursIgnoreLegacy: an embedder that owns its state
// directory does not want the CLI reading ~/.devnet at all.
func TestScratchMigrationHonoursIgnoreLegacy(t *testing.T) {
	home := isolateGitP2PHome(t)
	local, remote := "/Users/x/Projects/demo", "~/Projects/demo"
	key := filepath.Base(scratchKeyOf(t, local, remote))
	writeFileAt(t, filepath.Join(home, ".devnet", "gitp2p-scratch", key, "OLD"), "old")

	opts := GitP2POptions{IgnoreLegacy: true}
	base := gitp2pScratchBase(opts)
	migrateScratchEntry(opts, base, key)
	if _, err := os.Stat(filepath.Join(home, ".devnet", "gitp2p-scratch", key, "OLD")); err != nil {
		t.Fatalf("IgnoreLegacy still moved the old cache: %v", err)
	}
}
