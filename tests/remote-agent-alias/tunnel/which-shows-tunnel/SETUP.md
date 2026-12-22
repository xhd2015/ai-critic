# Scenario

**Feature**: `alias which` resolves the recorded tunnel

```
Prelude (xdev alias, tunnel work.dev) -> alias which xdev
        -> server, tunnel work.dev, exec remote-agent --alias xdev
```

## Preconditions

`Prelude` seeds the `xdev` alias with `--tunnel work.dev`, its token, and its
generated wrapper.

## Steps

1. `Setup` requests the prelude with `Tunnel: "work.dev"` and runs
   `alias which xdev`.
2. `Assert` checks the resolved server, tunnel, wrapper state, and exec line.

## Context

`which` answers "where does this alias go, and how": the server hosts the peer
the tunnel names, and the exec line stays the plain `--alias` forwarder.

```go
import (
	"testing"

	"github.com/xhd2015/doctest/session"
)

func Setup(t *testing.T, d *session.Doctest, req *Request) error {
	req.Prelude = true
	req.Tunnel = "work.dev"
	setCLI(req, "alias", "which", aliasLeafName)
	return nil
}
```
