package agentcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
)

func writeDevnetConfig(t *testing.T, home, content string) {
	t.Helper()
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerIDResolution(t *testing.T) {
	t.Run("env wins", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("DEVNET_HOME", home)
		t.Setenv("DEVNET_OWNER_ID", "  env-agent  ")
		writeDevnetConfig(t, home, `{"owner_id":"config-agent"}`)
		if got := ownerID(); got != "env-agent" {
			t.Fatalf("ownerID() = %q, want env-agent", got)
		}
	})
	t.Run("config file", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("DEVNET_HOME", home)
		t.Setenv("DEVNET_OWNER_ID", "")
		writeDevnetConfig(t, home, `{"owner_id":" mac-agent "}`)
		if got := ownerID(); got != "mac-agent" {
			t.Fatalf("ownerID() = %q, want mac-agent", got)
		}
	})
	t.Run("default home", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("DEVNET_HOME", "")
		t.Setenv("DEVNET_OWNER_ID", "")
		writeDevnetConfig(t, filepath.Join(home, ".devnet"), `{"owner_id":"default-agent"}`)
		if got := ownerID(); got != "default-agent" {
			t.Fatalf("ownerID() = %q, want default-agent", got)
		}
	})
	t.Run("missing config falls back to hostname", func(t *testing.T) {
		t.Setenv("DEVNET_HOME", t.TempDir())
		t.Setenv("DEVNET_OWNER_ID", "")
		if got, want := ownerID(), hostname(); got != want {
			t.Fatalf("ownerID() = %q, want hostname %q", got, want)
		}
	})
	t.Run("malformed config warns and falls back", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("DEVNET_HOME", home)
		t.Setenv("DEVNET_OWNER_ID", "")
		writeDevnetConfig(t, home, `{"owner_id":`)

		orig := os.Stderr
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stderr = w
		got := ownerID()
		_ = w.Close()
		os.Stderr = orig
		raw := make([]byte, 4096)
		n, _ := r.Read(raw)
		_ = r.Close()
		if got != hostname() {
			t.Fatalf("ownerID() = %q, want hostname %q", got, hostname())
		}
		if !strings.Contains(string(raw[:n]), "warning:") {
			t.Fatalf("stderr = %q, want warning", string(raw[:n]))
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
