# Scenario

**Feature**: a command that takes no tunnel ignores the alias's recorded tunnel

```
Prelude (xdev alias, tunnel work.dev) -> --alias xdev ping
        -> xdev server's /ping, no /api/tunnel/exec
```

## Preconditions

`Prelude` seeds the default domain, the `xdev` alias with `--tunnel work.dev`,
and its token.

## Steps

1. `Setup` requests the prelude with `Tunnel: "work.dev"` and runs
   `--alias xdev ping`.
2. `Assert` checks the ping landed on the xdev server and no exec was tunneled.

## Context

Only `exec` and `gitp2p` route through a tunnel; `ping` still asks the server
itself. The recorded tunnel is not an error for other commands.

```go
import (
	"testing"

	"github.com/xhd2015/doctest/session"
)

func Setup(t *testing.T, d *session.Doctest, req *Request) error {
	req.Prelude = true
	req.Tunnel = "work.dev"
	setCLI(req, "--alias", aliasLeafName, "ping")
	return nil
}
```
