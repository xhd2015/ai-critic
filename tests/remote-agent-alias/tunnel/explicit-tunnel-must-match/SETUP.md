# Scenario

**Feature**: an explicit `--tunnel` that differs from the alias's is refused

```
Prelude (xdev alias, tunnel work.dev) -> --alias xdev --tunnel prod exec hostname
        -> Error: --tunnel "prod" does not match tunnel "work.dev" recorded on alias "xdev"
```

## Preconditions

`Prelude` seeds the `xdev` alias with `--tunnel work.dev` and its token.

## Steps

1. `Setup` requests the prelude with `Tunnel: "work.dev"` and runs
   `--alias xdev --tunnel prod exec hostname`.
2. `Assert` checks the refusal and that nothing was sent.

## Context

`--alias` and `--tunnel` may be combined (the alias names the server whose
Tunnel Service holds the peer), but the two tunnel names must agree.

```go
import (
	"testing"

	"github.com/xhd2015/doctest/session"
)

func Setup(t *testing.T, d *session.Doctest, req *Request) error {
	req.Prelude = true
	req.Tunnel = "work.dev"
	setCLI(req, "--alias", aliasLeafName, "--tunnel", "prod", "exec", "hostname")
	return nil
}
```
