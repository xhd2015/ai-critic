# Scenario

```go
import (
    "testing"
    "github.com/xhd2015/doctest/session"
)
func Setup(t *testing.T, d *session.Doctest, req *Request) error {
    req.Scenario = "web-no-id"
    return nil
}
```
