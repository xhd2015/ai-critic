package toolinfo

import (
	"fmt"
	"strings"

	"github.com/xhd2015/ai-critic/server/streaming/progress"
)

// labelWidth keeps every section line aligned with the CLI's other reports.
const labelWidth = 9

// emit prints one finished line as it happens: collecting is incremental, so the
// stream is the progress indicator.
func emit(pw *progress.Writer, label, format string, args ...any) error {
	text := fmt.Sprintf(format, args...)
	if label == "" {
		return pw.EmitLog(text, true)
	}
	return pw.EmitLog(fmt.Sprintf("%-*s %s", labelWidth, label, text), true)
}

// emitWarn reports a degraded result that still counts as success.
func emitWarn(pw *progress.Writer, format string, args ...any) error {
	return pw.EmitLog("warning: "+fmt.Sprintf(format, args...), true)
}

// emitIndent prints a continuation line under the previous section line.
func emitIndent(pw *progress.Writer, format string, args ...any) error {
	return pw.EmitLog(strings.Repeat(" ", labelWidth+1)+fmt.Sprintf(format, args...), true)
}

// humanBytes prints a byte count the way the CLI's other reports do.
func humanBytes(n int64) string {
	const (
		ki = 1024
		mi = ki * 1024
		gi = mi * 1024
		ti = gi * 1024
	)
	switch {
	case n >= ti:
		return fmt.Sprintf("%.1f TiB", float64(n)/float64(ti))
	case n >= gi:
		return fmt.Sprintf("%.1f GiB", float64(n)/float64(gi))
	case n >= mi:
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(mi))
	case n >= ki:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(ki))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// humanBytesPlain drops the "i" for byte counts that are not powers of two.
func humanBytesPlain(n int64) string {
	return strings.ReplaceAll(humanBytes(n), "iB", "B")
}
