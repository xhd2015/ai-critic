# Scenario

**Feature**: an alias's recorded tunnel routes `exec` to the peer

```
Prelude (xdev alias, tunnel work.dev) -> --alias xdev exec hostname
        -> xdev server's /api/tunnel/exec, tunnel=work.dev
```

## Preconditions

`Prelude` seeds the default domain, the `xdev` alias on the xdev server, its
token, and `--tunnel work.dev` on that alias.

## Steps

1. `Setup` requests the prelude with `Tunnel: "work.dev"` and runs
   `--alias xdev exec hostname`.
2. `Assert` checks which endpoint the xdev server saw and with which tunnel.

## Context

`exec` honours the tunnel recorded on the alias; the wrapper carries only
`--alias`, so a wrapper invocation inherits the same routing.

```go
import (
	"testing"

	"github.com/xhd2015/doctest/session"
)

func Setup(t *testing.T, d *session.Doctest, req *Request) error {
	req.Prelude = true
	req.Tunnel = "work.dev"
	setCLI(req, "--alias", aliasLeafName, "exec", "hostname")
	return nil
}
```
