# Scenario

**Feature**: `alias add --server URL --tunnel NAME` records that address's tunnel

```
alias add xdev --server <xdev> --tunnel work.dev -> server <xdev> + tunnel work.dev
```

## Preconditions

Fresh HOME: no alias store, no config, no wrapper.

## Steps

1. `Setup` runs `alias add xdev --server <xdev URL> --tunnel work.dev`.
2. `Assert` reads the store, the wrapper, and the outputs.

## Context

`--server` given next to `--tunnel` names the address whose Tunnel Service hosts
the peer — for example another machine's server or this one's public URL.

```go
import (
	"testing"

	"github.com/xhd2015/doctest/session"
)

func Setup(t *testing.T, d *session.Doctest, req *Request) error {
	setCLI(req, "alias", "add", aliasLeafName, "--server", aliasURLPlaceholder, "--tunnel", "work.dev")
	return nil
}
```
