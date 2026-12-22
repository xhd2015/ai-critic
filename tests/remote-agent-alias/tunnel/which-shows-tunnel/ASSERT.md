## Expected

1. Exit 0.
2. Stdout: the `server` line names the xdev server, a `tunnel` line names
   `work.dev`, the wrapper state is `installed`, and `exec` stays
   `remote-agent --alias xdev` (no `--tunnel` in the wrapper's exec line).
3. No server was contacted.

## Exit Code

0.

```go
import (
	"strings"
	"testing"

	"github.com/xhd2015/doctest/session"
)

func Assert(t *testing.T, _ *session.Doctest, req *Request, resp *Response, err error) {
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if resp.ExitCode != 0 {
		t.Fatalf("exit %d; combined:\n%s", resp.ExitCode, resp.Combined)
	}
	var tunnelLine, execLine string
	for _, line := range strings.Split(resp.Stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "tunnel":
			tunnelLine = line
		case "exec":
			execLine = line
		case "server":
			if !strings.Contains(line, resp.AliasURL) {
				t.Fatalf("server line %q does not name %s", line, resp.AliasURL)
			}
		}
	}
	if tunnelLine == "" || !strings.Contains(tunnelLine, "work.dev") {
		t.Fatalf("no tunnel line naming work.dev:\n%s", resp.Stdout)
	}
	wantExec := "--alias " + aliasLeafName
	if !strings.Contains(execLine, wantExec) || strings.Contains(execLine, "--tunnel") {
		t.Fatalf("exec line = %q, want %q without --tunnel", execLine, wantExec)
	}
	if !strings.Contains(resp.Stdout, "installed") {
		t.Fatalf("which does not report the wrapper as installed:\n%s", resp.Stdout)
	}
	if resp.DefaultHits != 0 || resp.AliasHits != 0 {
		t.Fatalf("alias which must not contact a server (default=%d alias=%d)", resp.DefaultHits, resp.AliasHits)
	}
}
```
