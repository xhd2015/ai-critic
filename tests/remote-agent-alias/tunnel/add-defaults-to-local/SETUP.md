# Scenario

**Feature**: `alias add --tunnel` without `--server` records this machine's server

```
alias add xdev --tunnel work.dev -> server http://localhost:23712 + tunnel work.dev
                                 -> wrapper: the plain `--alias` forwarder
```

## Preconditions

Fresh HOME: no alias store, no config, no wrapper.

## Steps

1. Fresh HOME; `Setup` runs `alias add xdev --tunnel work.dev` with no `--server`.
2. `Assert` reads the store, the wrapper, and the outputs.

## Context

A Tunnel Service peer is registered on a server; leaving `--server` out is the
shorthand for "this machine's own server" (`http://localhost:23712`). The
wrapper still carries only `--alias`: the tunnel lives in the store.

```go
import (
	"testing"

	"github.com/xhd2015/doctest/session"
)

func Setup(t *testing.T, d *session.Doctest, req *Request) error {
	setCLI(req, "alias", "add", aliasLeafName, "--tunnel", "work.dev")
	return nil
}
```
