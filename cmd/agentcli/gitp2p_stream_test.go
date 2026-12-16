package agentcli

import (
	"bytes"
	"testing"
)

// TestPrintSyncStepRendersTheApplyLines: the steps a streaming apply sends are
// printed in exactly the lines the buffered command used to print.
func TestPrintSyncStepRendersTheApplyLines(t *testing.T) {
	cases := []struct {
		name  string
		frame map[string]any
		want  []string
	}{
		{
			name: "discard",
			frame: map[string]any{
				"type": "step", "step": "discard",
				"commits": float64(1),
				"paths":   []any{"a.txt", "b.txt"},
				"files":   []any{"gone.txt"},
			},
			want: []string{
				"discard  1 server commit(s)",
				"discard  2 server-modified path(s): a.txt, b.txt",
				"discard  1 server-only file(s): gone.txt",
			},
		},
		{
			name: "backup",
			frame: map[string]any{
				"type": "step", "step": "backup",
				"path": "/tmp/gitp2p-backup-1", "paths": float64(0), "branch": "gitp2p-backup-1",
				"recovery": []any{"inspect : git -C /tmp/gitp2p-backup-1 status"},
			},
			want: []string{
				"backup   /tmp/gitp2p-backup-1  (0 path(s), branch gitp2p-backup-1)",
				"         inspect : git -C /tmp/gitp2p-backup-1 status",
			},
		},
		{
			name: "applied",
			frame: map[string]any{
				"type": "step", "step": "applied",
				"head": "7c00507e667b5e7d70c673c83463c6f4d4f65d2c", "paths": float64(1), "ms": float64(13556),
			},
			want: []string{"remote   7c00507e6  dirty 1  (applied in 13556 ms)"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := captureStdout(t, func() { printSyncStep(c.frame) })
			for _, want := range c.want {
				if !bytes.Contains([]byte(out), []byte(want)) {
					t.Fatalf("output does not contain %q:\n%s", want, out)
				}
			}
		})
	}
}
