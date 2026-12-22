## Expected

1. Exit 0.
2. Stdout: `installed ~/.local/bin/xdev-agent (alias xdev → http://localhost:23712, tunnel work.dev)`.
3. Stderr: the missing-token warning for `http://localhost:23712` plus the
   wrapper-form hint `xdev-agent config set --token-stdin`.
4. Store: `xdev` has server `http://localhost:23712` and tunnel `work.dev`.
5. Wrapper: the plain forwarder, byte for byte, with no tunnel and no server in it.
6. Neither fake server was contacted (add stays local-only).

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
	const localServer = "http://localhost:23712"
	wantInstalled := "installed ~/.local/bin/" + aliasLeafBinary + " (alias " + aliasLeafName + " → " + localServer + ", tunnel work.dev)"
	if !strings.Contains(resp.Stdout, wantInstalled) {
		t.Fatalf("stdout missing %q:\n%s", wantInstalled, resp.Stdout)
	}
	if !strings.Contains(resp.Stderr, "warning: no token saved for "+localServer) {
		t.Fatalf("stderr missing the missing-token warning:\n%s", resp.Stderr)
	}
	if !strings.Contains(resp.Stderr, aliasLeafBinary+" config set --token-stdin") {
		t.Fatalf("stderr missing the config set hint:\n%s", resp.Stderr)
	}
	if got := aliasStoreServers(t, resp.StoreJSON)[aliasLeafName]; got != localServer {
		t.Fatalf("store server = %q, want %q\n%s", got, localServer, resp.StoreJSON)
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
