# Scenario

**Feature**: `alias list` shows the recorded tunnel

```
Prelude (xdev alias, tunnel work.dev) -> alias list
        -> a TUNNEL column naming work.dev
```

## Preconditions

`Prelude` seeds the `xdev` alias with `--tunnel work.dev` and its token.

## Steps

1. `Setup` requests the prelude with `Tunnel: "work.dev"` and runs `alias list`.
2. `Assert` checks the header and the xdev row.

## Context

The list is how an agent discovers that an alias routes through a peer, next to
the wrapper, server and token columns.

```go
import (
	"testing"

	"github.com/xhd2015/doctest/session"
)

func Setup(t *testing.T, d *session.Doctest, req *Request) error {
	req.Prelude = true
	req.Tunnel = "work.dev"
	setCLI(req, "alias", "list")
	return nil
}
```
