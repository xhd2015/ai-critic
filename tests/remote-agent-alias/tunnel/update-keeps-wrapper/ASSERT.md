## Expected

1. Exit 0.
2. Stdout: `updated alias xdev (tunnel work.dev)`.
3. Stderr: nothing (the alias's server already has its token).
4. The wrapper file is byte-identical before and after and never names the tunnel.
5. The store now records tunnel `work.dev` for `xdev`.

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
	want := "updated alias " + aliasLeafName + " (tunnel work.dev)"
	if !strings.Contains(resp.Stdout, want) {
		t.Fatalf("stdout missing %q:\n%s", want, resp.Stdout)
	}
	if resp.WrapperBefore == "" {
		t.Fatalf("prelude did not install a wrapper")
	}
	if resp.WrapperBefore != resp.WrapperAfter {
		t.Fatalf("recording a tunnel rewrote the wrapper:\nbefore:\n%s\nafter:\n%s", resp.WrapperBefore, resp.WrapperAfter)
	}
	if strings.Contains(resp.WrapperAfter, "work.dev") {
		t.Fatalf("wrapper names the tunnel:\n%s", resp.WrapperAfter)
	}
	if got := aliasStoreTunnels(t, resp.StoreJSON)[aliasLeafName]; got != "work.dev" {
		t.Fatalf("store tunnel = %q, want work.dev\n%s", got, resp.StoreJSON)
	}
	if resp.DefaultHits != 0 || resp.AliasHits != 0 {
		t.Fatalf("alias update must not contact a server (default=%d alias=%d)", resp.DefaultHits, resp.AliasHits)
	}
}
```
