# Scenario

**Feature**: `alias update --tunnel` records the peer without rewriting the wrapper

```
Prelude (xdev alias, no tunnel) -> alias update xdev --tunnel work.dev
                                -> store tunnel set; wrapper bytes identical
```

## Preconditions

`Prelude` installs the `xdev` alias and its wrapper with no tunnel.

## Steps

1. `Setup` requests the prelude and runs `alias update xdev --tunnel work.dev`.
2. `Assert` compares the wrapper before/after and reads the store.

## Context

The tunnel is store state, not wrapper state: the same `exec remote-agent
--alias xdev "$@"` serves both tunneled and untunneled aliases.

```go
import (
	"testing"

	"github.com/xhd2015/doctest/session"
)

func Setup(t *testing.T, d *session.Doctest, req *Request) error {
	req.Prelude = true
	setCLI(req, "alias", "update", aliasLeafName, "--tunnel", "work.dev")
	return nil
}
```
