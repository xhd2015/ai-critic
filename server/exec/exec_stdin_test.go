package exec

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/xhd2015/ai-critic/client"
)

// runExecRequest posts one /api/exec request and returns the response and the
// decoded stdout the handler streamed back.
func runExecRequest(t *testing.T, req ExecRequest) (*http.Response, string) {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	handleExec(rec, httptest.NewRequest(http.MethodPost, "/api/exec", bytes.NewReader(body)))
	resp := rec.Result()
	t.Cleanup(func() { _ = resp.Body.Close() })

	var stdout strings.Builder
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var ev client.ExecEvent
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			continue
		}
		if ev.Type == "stdout" {
			stdout.WriteString(ev.Data)
		}
	}
	return resp, stdout.String()
}

// TestExecAttachesStdin: the child really receives the bytes, and the response
// says so — a client that sent stdin and sees no header knows the server is old.
func TestExecAttachesStdin(t *testing.T) {
	resp, stdout := runExecRequest(t, ExecRequest{
		Argv:  []string{"cat"},
		Stdin: []byte("line one\nline 'two'\nline $(three)\n"),
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	script := "line one\nline 'two'\nline $(three)\n"
	if got := resp.Header.Get("X-Exec-Stdin"); got != strconv.Itoa(len(script)) {
		t.Fatalf("X-Exec-Stdin = %q, want %d", got, len(script))
	}
	if want := script; stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
}

// TestExecWithoutStdinSendsNoHeader: nothing is claimed when nothing was sent.
func TestExecWithoutStdinSendsNoHeader(t *testing.T) {
	resp, _ := runExecRequest(t, ExecRequest{Argv: []string{"true"}})
	if got := resp.Header.Get("X-Exec-Stdin"); got != "" {
		t.Fatalf("X-Exec-Stdin = %q, want empty", got)
	}
}

// TestExecRejectsOversizeStdin keeps a single request small.
func TestExecRejectsOversizeStdin(t *testing.T) {
	resp, _ := runExecRequest(t, ExecRequest{
		Argv:  []string{"cat"},
		Stdin: bytes.Repeat([]byte("x"), maxExecStdinBytes+1),
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

// TestExecStdinScriptRunsInBash mirrors the heredoc mode end to end: a script on
// stdin becomes the command that bash runs.
func TestExecStdinScriptRunsInBash(t *testing.T) {
	_, stdout := runExecRequest(t, ExecRequest{
		Argv:  []string{"bash", "-l"},
		Stdin: []byte("echo \"it's $(echo fine)\"\n"),
	})
	if got := strings.TrimSpace(stdout); got != "it's fine" {
		t.Fatalf("stdout = %q", got)
	}
}
