## Expected

A web attachment with no session id is reported missing, not turned into a new shell.

```go
import (
    "testing"
    "github.com/xhd2015/doctest/session"
)
func Assert(t *testing.T, _ *session.Doctest, req *Request, resp *Response, err error) {
    if err != nil { t.Fatal(err) }
    if resp.Status != "missing" { t.Fatalf("id-less web attach must be missing, got %+v", resp) }
    if resp.SessionCount != 0 { t.Fatalf("id-less web attach must not create a shell: %+v", resp) }
}
```
