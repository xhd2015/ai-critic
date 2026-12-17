package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPlanDestAlwaysLocalBin: the destination is the user's own ~/.local/bin,
// whatever is already on their PATH; that copy becomes an extra.
func TestPlanDestAlwaysLocalBin(t *testing.T) {
	dest := PlanDest("wrk", "/home/u", "/home/u/go/bin/wrk", "/home/u/go/bin", "/home/u/go")
	if dest.Primary != "/home/u/.local/bin/wrk" {
		t.Fatalf("primary = %q", dest.Primary)
	}
	if dest.SystemWarning != "" {
		t.Fatalf("a copy under home is not a system path: %q", dest.SystemWarning)
	}
	if len(dest.Extras) != 1 || dest.Extras[0] != "/home/u/go/bin/wrk" {
		t.Fatalf("extras = %v", dest.Extras)
	}
	same := PlanDest("wrk", "/home/u", "/home/u/.local/bin/wrk", "", "")
	if len(same.Extras) != 0 {
		t.Fatalf("a copy in ~/.local/bin is not its own extra: %v", same.Extras)
	}
	system := PlanDest("jq", "/home/u", "/usr/bin/jq", "", "")
	if system.Primary != "/home/u/.local/bin/jq" || system.SystemWarning == "" {
		t.Fatalf("system path: %+v", system)
	}
	if !WritesLocalBin(system, "/home/u") {
		t.Fatal("the plan writes ~/.local/bin")
	}
}

// TestValidateRefusesCommandShapes: the binary and user names are the only free
// text in a request, and both are bounded.
func TestValidate(t *testing.T) {
	if err := Validate(Meta{Cmd: "marcus", User: "codelens-dev", DryRun: true}, ""); err != nil {
		t.Fatal(err)
	}
	if err := Validate(Meta{Cmd: "marcus"}, ""); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Fatalf("a real install needs the binary: %v", err)
	}
	for _, bad := range []Meta{
		{Cmd: "bad name", DryRun: true},
		{Cmd: "x; rm -rf /", DryRun: true},
		{Cmd: "../evil", DryRun: true},
		{Cmd: "ok", User: "bad user", DryRun: true},
	} {
		if err := Validate(bad, ""); err == nil {
			t.Fatalf("%+v must be refused", bad)
		}
	}
}

// TestWriteBinaryAs: the file lands in the user's home with the executable bit,
// and the directory it was missing is created for that user.
func TestWriteBinaryAs(t *testing.T) {
	home := t.TempDir()
	src := filepath.Join(home, "built")
	if err := os.WriteFile(src, []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	acc := account{Name: "probe", UID: os.Getuid(), GID: os.Getgid(), Home: home}
	dest := filepath.Join(home, ".local", "bin", "demo")
	if err := writeBinaryAs(acc, src, dest); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("the binary is not executable: %v", fi.Mode())
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin") + "/.demo.incoming-" + itoa(os.Getpid())); err == nil {
		t.Fatal("the staged copy was left behind")
	}
	body, err := os.ReadFile(dest)
	if err != nil || string(body) != "#!/bin/sh\necho hi\n" {
		t.Fatalf("content = %q err=%v", body, err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
