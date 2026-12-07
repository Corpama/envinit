package checker

import (
	"fmt"
	"io"
	"sync"
)

// Three-state check results. Every item is exactly one of these.
const (
	resultStatePass = "pass"
	resultStateWarn = "warn"
	resultStateFail = "fail"
)

// stateForStatus maps the historical status strings onto the three states.
func stateForStatus(status string) string {
	switch status {
	case "FAIL", "ERROR":
		return resultStateFail
	case "WARN":
		return resultStateWarn
	default:
		return resultStatePass
	}
}

func greenText(value string) string { return "\033[32m" + value + "\033[0m" }

func yellowText(value string) string { return "\033[33m" + value + "\033[0m" }

func colorizeState(state, value string) string {
	switch state {
	case resultStateFail:
		return redText(value)
	case resultStateWarn:
		return yellowText(value)
	case resultStatePass:
		return greenText(value)
	default:
		return value
	}
}

// checkWarnings collects everything that needs attention but does not fail the
// check, so it can be summarized once at the end of the run.
type checkWarnings struct {
	mu    sync.Mutex
	items []string
	seen  map[string]bool
}

func newCheckWarnings() *checkWarnings {
	return &checkWarnings{seen: map[string]bool{}}
}

func (w *checkWarnings) add(format string, args ...any) {
	if w == nil {
		return
	}
	message := fmt.Sprintf(format, args...)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.seen[message] {
		return
	}
	w.seen[message] = true
	w.items = append(w.items, message)
}

func (w *checkWarnings) list() []string {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.items...)
}

func (o Options) warnf(format string, args ...any) {
	o.warnings.add(format, args...)
}

func printWarningsSummary(output io.Writer, warnings []string) {
	if len(warnings) == 0 {
		return
	}
	fmt.Fprintf(output, "%s\n", yellowText(fmt.Sprintf("Warnings summary (%d item(s) need attention; they do not fail the check):", len(warnings))))
	for _, item := range warnings {
		fmt.Fprintf(output, "  %s %s\n", yellowText("WARN"), item)
	}
}
