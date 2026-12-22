## Expected

1. Exit 0.
2. Stdout: `installed ~/.local/bin/xdev-agent (alias xdev → <xdev URL>, tunnel work.dev)`.
3. Stderr: the missing-token warning for `<xdev URL>` with the wrapper-form hint.
4. Store: `xdev` has the given server and tunnel `work.dev`.
5. Wrapper: the plain forwarder, no tunnel and no server in it.
6. Neither fake server was contacted.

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
	wantInstalled := "installed ~/.local/bin/" + aliasLeafBinary + " (alias " + aliasLeafName + " → " + resp.AliasURL + ", tunnel work.dev)"
	if !strings.Contains(resp.Stdout, wantInstalled) {
		t.Fatalf("stdout missing %q:\n%s", wantInstalled, resp.Stdout)
	}
	if !strings.Contains(resp.Stderr, "warning: no token saved for "+resp.AliasURL) {
		t.Fatalf("stderr missing the missing-token warning:\n%s", resp.Stderr)
	}
	if got := aliasStoreServers(t, resp.StoreJSON)[aliasLeafName]; got != resp.AliasURL {
		t.Fatalf("store server = %q, want %q\n%s", got, resp.AliasURL, resp.StoreJSON)
	}
	if got := aliasStoreTunnels(t, resp.StoreJSON)[aliasLeafName]; got != "work.dev" {
		t.Fatalf("store tunnel = %q, want work.dev\n%s", got, resp.StoreJSON)
	}
	wantBody := "#!/bin/sh\n" +
		aliasMarkerPrefix + aliasLeafName + "); do not edit\n" +
		"exec remote-agent --alias " + aliasLeafName + " \"$@\"\n"
	if resp.WrapperAfter != wantBody {
		t.Fatalf("wrapper body = %q, want the plain forwarder %q", resp.WrapperAfter, wantBody)
	}
	if resp.DefaultHits != 0 || resp.AliasHits != 0 {
		t.Fatalf("alias add must not contact a server (default=%d alias=%d)", resp.DefaultHits, resp.AliasHits)
	}
}
```
