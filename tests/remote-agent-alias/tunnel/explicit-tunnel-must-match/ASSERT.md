## Expected

1. Exit 1.
2. Stderr carries the conflict and how to fix it:

   ```
   Error: --tunnel "prod" does not match tunnel "work.dev" recorded on alias "xdev" (omit --tunnel, or run 'remote-agent alias update xdev --tunnel prod')
   ```

3. Neither fake server was contacted: the refusal happens before any request.

## Exit Code

1.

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
	if resp.ExitCode != 1 {
		t.Fatalf("exit %d, want 1; stdout:\n%s", resp.ExitCode, resp.Stdout)
	}
	want := `Error: --tunnel "prod" does not match tunnel "work.dev" recorded on alias "` + aliasLeafName + `" (omit --tunnel, or run 'remote-agent alias update ` + aliasLeafName + ` --tunnel prod')`
	if !strings.Contains(resp.Stderr, want) {
		t.Fatalf("stderr missing %q:\n%s", want, resp.Stderr)
	}
	if resp.DefaultHits != 0 || resp.AliasHits != 0 {
		t.Fatalf("refused tunnel still contacted a server (default=%d alias=%d)", resp.DefaultHits, resp.AliasHits)
	}
}
```
