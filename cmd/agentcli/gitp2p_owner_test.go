package agentcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/ai-critic/cmd/agentcli/testhooks"
	"github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
)

// writeFileAt writes a file, creating its parent directories.
func writeFileAt(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeDevnetConfig(t *testing.T, home, content string) {
	t.Helper()
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// isolateGitP2PHome gives a test its own HOME and clears every environment
// knob that could steer the owner id, so nothing reads this machine's real
// ~/.ai-critic or ~/.devnet.
func isolateGitP2PHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	testhooks.SetHomeOverride(home)
	t.Cleanup(testhooks.ResetInProcessOverrides)
	t.Setenv(ownerIDEnv, "")
	t.Setenv(legacyOwnerIDEnv, "")
	t.Setenv(legacyDevnetHomeEnv, "")
	return home
}

// gitp2pConfigFileOf is the record this run reads and writes.
func gitp2pConfigFileOf(t *testing.T, opts GitP2POptions) string {
	t.Helper()
	path, err := gitp2pConfigPath(opts)
	if err != nil || path == "" {
		t.Fatalf("gitp2pConfigPath(%+v) = %q, %v", opts, path, err)
	}
	return path
}

// TestOwnerIDResolution pins where the identity of a remote worktree comes
// from: what the embedder passed, the environment, the recorded id, an old
// devnet record (migrated once), then the hostname.
func TestOwnerIDResolution(t *testing.T) {
	const (
		recorded  = "recorded-agent"
		fromEnv   = "env-agent"
		fromEmbed = "embed-agent"
		fromOld   = "old-agent"
	)

	t.Run("what the embedder passes wins", func(t *testing.T) {
		home := isolateGitP2PHome(t)
		t.Setenv(ownerIDEnv, fromEnv)
		writeFileAt(t, filepath.Join(home, ".devnet", "config.json"), `{"owner_id":"`+fromOld+`"}`)
		if got := gitp2pOwnerID(GitP2POptions{OwnerID: "  " + fromEmbed + "  "}); got != fromEmbed {
			t.Fatalf("owner id = %q, want %q", got, fromEmbed)
		}
	})

	t.Run("env wins over the recorded id", func(t *testing.T) {
		home := isolateGitP2PHome(t)
		writeFileAt(t, filepath.Join(home, ".ai-critic", "remote-agent-gitp2p.json"), `{"version":1,"owner_id":"`+recorded+`"}`)
		t.Setenv(ownerIDEnv, "  "+fromEnv+"  ")
		if got := gitp2pOwnerID(GitP2POptions{}); got != fromEnv {
			t.Fatalf("owner id = %q, want %q", got, fromEnv)
		}
	})

	t.Run("the recorded id is used as written", func(t *testing.T) {
		home := isolateGitP2PHome(t)
		writeFileAt(t, filepath.Join(home, ".ai-critic", "remote-agent-gitp2p.json"), `{"version":1,"owner_id":" `+recorded+` "}`)
		if got := gitp2pOwnerID(GitP2POptions{}); got != recorded {
			t.Fatalf("owner id = %q, want %q", got, recorded)
		}
	})

	t.Run("a custom config file is read instead", func(t *testing.T) {
		isolateGitP2PHome(t)
		path := filepath.Join(t.TempDir(), "gitp2p.json")
		writeFileAt(t, path, `{"version":1,"owner_id":"`+recorded+`"}`)
		if got := gitp2pOwnerID(GitP2POptions{ConfigFile: path}); got != recorded {
			t.Fatalf("owner id = %q, want %q from %s", got, recorded, path)
		}
	})

	t.Run("an old devnet record is migrated once", func(t *testing.T) {
		home := isolateGitP2PHome(t)
		writeFileAt(t, filepath.Join(home, ".devnet", "config.json"), `{"owner_id":" `+fromOld+` "}`)

		var out string
		out = captureStderr(t, func() {
			if got := gitp2pOwnerID(GitP2POptions{}); got != fromOld {
				t.Fatalf("owner id = %q, want %q", got, fromOld)
			}
		})
		if !strings.Contains(out, "recorded owner_id") || !strings.Contains(out, fromOld) {
			t.Fatalf("stderr = %q, want the migration note", out)
		}
		path := filepath.Join(home, ".ai-critic", "remote-agent-gitp2p.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("the migration wrote no record: %v", err)
		}
		if !strings.Contains(string(raw), `"owner_id": "`+fromOld+`"`) {
			t.Fatalf("%s = %s, want owner_id %q", path, raw, fromOld)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v, want 0600 (err %v)", info.Mode().Perm(), err)
		}

		// The old home may now disappear: the recorded value carries the id.
		if err := os.RemoveAll(filepath.Join(home, ".devnet")); err != nil {
			t.Fatal(err)
		}
		if got := gitp2pOwnerID(GitP2POptions{}); got != fromOld {
			t.Fatalf("owner id after removing ~/.devnet = %q, want %q", got, fromOld)
		}
	})

	t.Run("an old record beside a recorded id is ignored", func(t *testing.T) {
		home := isolateGitP2PHome(t)
		writeFileAt(t, filepath.Join(home, ".ai-critic", "remote-agent-gitp2p.json"), `{"version":1,"owner_id":"`+recorded+`"}`)
		writeFileAt(t, filepath.Join(home, ".devnet", "config.json"), `{"owner_id":"`+fromOld+`"}`)
		if got := gitp2pOwnerID(GitP2POptions{}); got != recorded {
			t.Fatalf("owner id = %q, want the recorded %q", got, recorded)
		}
	})

	t.Run("IgnoreLegacy skips the old record", func(t *testing.T) {
		home := isolateGitP2PHome(t)
		writeFileAt(t, filepath.Join(home, ".devnet", "config.json"), `{"owner_id":"`+fromOld+`"}`)
		if got, want := gitp2pOwnerID(GitP2POptions{IgnoreLegacy: true}), hostname(); got != want {
			t.Fatalf("owner id = %q, want hostname %q", got, want)
		}
	})

	t.Run("DisableOwnerIDSeed reads without recording", func(t *testing.T) {
		home := isolateGitP2PHome(t)
		writeFileAt(t, filepath.Join(home, ".devnet", "config.json"), `{"owner_id":"`+fromOld+`"}`)
		if got := gitp2pOwnerID(GitP2POptions{DisableOwnerIDSeed: true}); got != fromOld {
			t.Fatalf("owner id = %q, want %q", got, fromOld)
		}
		if _, err := os.Stat(filepath.Join(home, ".ai-critic", "remote-agent-gitp2p.json")); !os.IsNotExist(err) {
			t.Fatalf("the record was written although seeding is disabled (err %v)", err)
		}
	})

	t.Run("LegacyHomes names the old directory", func(t *testing.T) {
		isolateGitP2PHome(t)
		legacy := t.TempDir()
		writeFileAt(t, filepath.Join(legacy, "config.json"), `{"owner_id":"`+fromOld+`"}`)
		if got := gitp2pOwnerID(GitP2POptions{LegacyHomes: []string{legacy}, DisableOwnerIDSeed: true}); got != fromOld {
			t.Fatalf("owner id = %q, want %q", got, fromOld)
		}
	})

	t.Run("DEVNET_OWNER_ID still works and says it is deprecated", func(t *testing.T) {
		isolateGitP2PHome(t)
		t.Setenv(legacyOwnerIDEnv, "  "+fromEnv+"  ")
		var got string
		out := captureStderr(t, func() { got = gitp2pOwnerID(GitP2POptions{}) })
		if got != fromEnv {
			t.Fatalf("owner id = %q, want %q", got, fromEnv)
		}
		if !strings.Contains(out, legacyOwnerIDEnv+" is deprecated") {
			t.Fatalf("stderr = %q, want the deprecation warning", out)
		}
	})

	t.Run("nothing recorded falls back to hostname", func(t *testing.T) {
		home := isolateGitP2PHome(t)
		if got, want := gitp2pOwnerID(GitP2POptions{}), hostname(); got != want {
			t.Fatalf("owner id = %q, want hostname %q", got, want)
		}
		if _, err := os.Stat(filepath.Join(home, ".ai-critic", "remote-agent-gitp2p.json")); !os.IsNotExist(err) {
			t.Fatalf("a hostname fallback wrote a record (err %v)", err)
		}
	})

	t.Run("a malformed record warns and falls through", func(t *testing.T) {
		home := isolateGitP2PHome(t)
		writeFileAt(t, filepath.Join(home, ".ai-critic", "remote-agent-gitp2p.json"), `{"owner_id":`)
		var got string
		out := captureStderr(t, func() { got = gitp2pOwnerID(GitP2POptions{}) })
		if got != hostname() {
			t.Fatalf("owner id = %q, want hostname %q", got, hostname())
		}
		if !strings.Contains(out, "warning:") {
			t.Fatalf("stderr = %q, want a warning", out)
		}
	})

	t.Run("a malformed old record warns and falls through", func(t *testing.T) {
		home := isolateGitP2PHome(t)
		writeFileAt(t, filepath.Join(home, ".devnet", "config.json"), `{"owner_id":`)
		var got string
		out := captureStderr(t, func() { got = gitp2pOwnerID(GitP2POptions{}) })
		if got != hostname() {
			t.Fatalf("owner id = %q, want hostname %q", got, hostname())
		}
		if !strings.Contains(out, "warning:") {
			t.Fatalf("stderr = %q, want a warning", out)
		}
	})
}

func TestMappedLineUsesOwnerID(t *testing.T) {
	mine := gitp2p.SyncResult{
		Remote: gitp2p.Facts{Mapping: &gitp2p.Owner{Source: "/repo", OwnerID: "mac-agent", Host: "host-b"}},
		Owner:  gitp2p.Owner{Source: "/repo", OwnerID: "mac-agent", Host: "host-a"},
	}
	if got := mappedLine(mine); got != "this checkout" {
		t.Fatalf("mappedLine = %q, want this checkout when owner_id matches", got)
	}
	theirs := gitp2p.SyncResult{
		Remote: gitp2p.Facts{Mapping: &gitp2p.Owner{Source: "/repo", OwnerID: "other-agent", Host: "host-a"}},
		Owner:  gitp2p.Owner{Source: "/repo", OwnerID: "mac-agent", Host: "host-a"},
	}
	if got := mappedLine(theirs); !strings.Contains(got, "other-agent") {
		t.Fatalf("mappedLine = %q, want other checkout naming owner_id", got)
	}
}

func TestPortableSourceFoldsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := filepath.Join(home, "Projects", "xhd2015", "eluc")
	if got, want := portableSource(project), "~/Projects/xhd2015/eluc"; got != want {
		t.Fatalf("portableSource(%q) = %q, want %q", project, got, want)
	}
	if got := portableSource("/opt/eluc-container"); got != "/opt/eluc-container" {
		t.Fatalf("portableSource(outside) = %q", got)
	}
}
