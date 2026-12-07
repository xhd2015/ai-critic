## Expected

An unnamed POST lets the server assign the next free name, and the web socket attaches
to that id. Parallel creations must all come back distinct — the server resolves the
name inside the lock that inserts the session, so no two creates can share a label.

```go
import (
    "testing"
    "github.com/xhd2015/doctest/session"
)
func Assert(t *testing.T, _ *session.Doctest, req *Request, resp *Response, err error) {
    if err != nil { t.Fatal(err) }
    if !resp.AttachedByID { t.Fatalf("create must attach by the POSTed session id: %+v", resp) }
    if resp.SessionCount != 6 { t.Fatalf("two sequential plus four parallel POSTs must yield six sessions: %+v", resp) }
    if resp.CreatedName != "Terminal 1" || resp.SecondName != "Terminal 2" {
        t.Fatalf("server must name them Terminal 1 then Terminal 2, got %q then %q", resp.CreatedName, resp.SecondName)
    }
}
```
