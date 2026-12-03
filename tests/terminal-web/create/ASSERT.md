## Expected

POST creates the session and the web socket attaches to that id. Two creations get
distinct names, so a restored tab strip cannot repeat a label.

```go
import (
    "testing"
    "github.com/xhd2015/doctest/session"
)
func Assert(t *testing.T, _ *session.Doctest, req *Request, resp *Response, err error) {
    if err != nil { t.Fatal(err) }
    if !resp.AttachedByID { t.Fatalf("create must attach by the POSTed session id: %+v", resp) }
    if resp.SessionCount != 2 { t.Fatalf("two POSTs must yield exactly two sessions: %+v", resp) }
    if resp.CreatedName != "Terminal 1" || resp.SecondName != "Terminal 2" {
        t.Fatalf("names must be Terminal 1 then Terminal 2, got %q then %q", resp.CreatedName, resp.SecondName)
    }
}
```
