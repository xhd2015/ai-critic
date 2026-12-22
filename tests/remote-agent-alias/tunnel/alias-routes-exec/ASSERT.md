## Expected

1. Exit 0.
2. Stdout: the remote's output `ran: hostname` (from the fake exec stream).
3. The xdev server saw exactly one exec request, on `/api/tunnel/exec`, with
   tunnel name `work.dev` and argv `["hostname"]` — and no `/api/exec` at all.
4. The default server was not contacted.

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
	if !strings.Contains(resp.Stdout, "ran: hostname") {
		t.Fatalf("stdout missing the peer's output:\n%s", resp.Stdout)
	}
	if len(resp.ExecTunnels) != 1 || resp.ExecTunnels[0] != "work.dev" {
		t.Fatalf("exec tunnels = %v, want one request with tunnel work.dev", resp.ExecTunnels)
	}
	if len(resp.ExecArgvs) != 1 || strings.Join(resp.ExecArgvs[0], " ") != "hostname" {
		t.Fatalf("exec argvs = %v, want [[hostname]]", resp.ExecArgvs)
	}
	if resp.AliasHits != 1 {
		t.Fatalf("xdev server hits = %d, want 1", resp.AliasHits)
	}
	if resp.DefaultHits != 0 {
		t.Fatalf("default server hits = %d, want 0", resp.DefaultHits)
	}
}
```
