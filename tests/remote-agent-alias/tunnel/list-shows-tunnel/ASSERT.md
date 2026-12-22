## Expected

1. Exit 0.
2. Stdout has the `TUNNEL` header next to `SERVER` and `TOKEN`.
3. The `xdev` row names the wrapper, the xdev server, tunnel `work.dev`, and
   reports the token as set.
4. No server was contacted.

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
	for _, want := range []string{"TUNNEL", "SERVER", "TOKEN"} {
		if !strings.Contains(resp.Stdout, want) {
			t.Fatalf("list header missing %q:\n%s", want, resp.Stdout)
		}
	}
	var row string
	for _, line := range strings.Split(resp.Stdout, "\n") {
		if strings.Contains(line, aliasLeafName) && !strings.Contains(line, "aliases") {
			row = line
			break
		}
	}
	if row == "" {
		t.Fatalf("no row for %s:\n%s", aliasLeafName, resp.Stdout)
	}
	for _, want := range []string{aliasLeafBinary, resp.AliasURL, "work.dev", "set"} {
		if !strings.Contains(row, want) {
			t.Fatalf("row %q missing %q", row, want)
		}
	}
	if resp.DefaultHits != 0 || resp.AliasHits != 0 {
		t.Fatalf("alias list must not contact a server (default=%d alias=%d)", resp.DefaultHits, resp.AliasHits)
	}
}
```
