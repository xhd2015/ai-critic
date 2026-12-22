## Expected

1. Exit 0.
2. The xdev server was hit once (its `/ping`); the default server not at all.
3. No exec request reached the xdev server, tunneled or direct.

## Exit Code

0.

```go
import (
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
	if resp.AliasHits != 1 || resp.DefaultHits != 0 {
		t.Fatalf("hits: xdev=%d default=%d, want 1/0", resp.AliasHits, resp.DefaultHits)
	}
	if len(resp.ExecTunnels) != 0 {
		t.Fatalf("a ping must not be tunneled: exec tunnels = %v", resp.ExecTunnels)
	}
}
```
