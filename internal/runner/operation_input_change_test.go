package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

// opInputPayload is deliberately composite: an operation input that survives a
// round trip through saveOperationState must still compare equal, and only a
// composite value exercises the indentation that json.MarshalIndent adds.
type opInputPayload struct {
	Material string   `json:"material"`
	Kernel   string   `json:"kernel"`
	Devices  []string `json:"devices"`
}

func opInputNewApp(t *testing.T) (*App, *bytes.Buffer) {
	t.Helper()
	log := &bytes.Buffer{}
	return &App{Root: t.TempDir(), Output: log}, log
}

func opInputSeedState(t *testing.T, a *App, id, status string, input json.RawMessage, lastErr string) {
	t.Helper()
	state := operationState{
		Version:  1,
		ID:       id,
		Input:    input,
		Status:   status,
		Error:    lastErr,
		Attempts: 1,
	}
	if err := saveOperationState(a.operationStatePath(id), state); err != nil {
		t.Fatalf("seed operation state: %v", err)
	}
}

func opInputMustContain(t *testing.T, log *bytes.Buffer, want string) {
	t.Helper()
	if !strings.Contains(log.String(), want) {
		t.Fatalf("log does not contain %q:\n%s", want, log.String())
	}
}

func opInputMustNotContain(t *testing.T, log *bytes.Buffer, unwanted string) {
	t.Helper()
	if strings.Contains(log.String(), unwanted) {
		t.Fatalf("log unexpectedly contains %q:\n%s", unwanted, log.String())
	}
}

// Case 1: same ID + byte-identical input + previous success keeps skipping.
func TestOpInputUnchangedInputKeepsSkipping(t *testing.T) {
	a, log := opInputNewApp(t)
	calls := 0
	run := func() error { calls++; return nil }
	op := recordedOperation{
		ID:        "vendor/ofed",
		Input:     opInputPayload{Material: "ofed.iso", Kernel: "5.10.0", Devices: []string{"aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:02"}},
		SkipHints: []string{"hint: reinstall manually if the driver is broken"},
	}
	if err := a.executeRecordedOp(op, run); err != nil {
		t.Fatalf("first run: %v", err)
	}
	log.Reset()
	if err := a.executeRecordedOp(op, run); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if calls != 1 {
		t.Fatalf("unchanged input was replayed: %d calls", calls)
	}
	opInputMustContain(t, log, "already succeeded in an earlier run; skipping")
	opInputMustContain(t, log, "hint: reinstall manually if the driver is broken")
	opInputMustContain(t, log, "to run it again: add --rerun-recorded")
	opInputMustNotContain(t, log, "input changed")
	opInputMustNotContain(t, log, "no stored input")
}

// Case 2: same ID + different input + previous success must rerun.
func TestOpInputChangedInputReruns(t *testing.T) {
	a, log := opInputNewApp(t)
	calls := 0
	run := func() error { calls++; return nil }
	before := recordedOperation{
		ID:        "vendor/ofed",
		Input:     opInputPayload{Material: "ofed.iso", Kernel: "5.10.0", Devices: []string{"aa:bb:cc:dd:ee:01"}},
		SkipHints: []string{"hint: reinstall manually if the driver is broken"},
	}
	if err := a.executeRecordedOp(before, run); err != nil {
		t.Fatalf("first run: %v", err)
	}
	log.Reset()
	after := before
	after.Input = opInputPayload{Material: "ofed.iso", Kernel: "5.10.0", Devices: []string{"aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:02"}}
	if err := a.executeRecordedOp(after, run); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if calls != 2 {
		t.Fatalf("changed input was not rerun: %d calls", calls)
	}
	opInputMustContain(t, log, "input changed")
	opInputMustContain(t, log, "input changed since the recorded success; rerunning")
	opInputMustContain(t, log, "  recorded: ")
	opInputMustContain(t, log, "  current:  ")
	opInputMustNotContain(t, log, "already succeeded in an earlier run; skipping")
	opInputMustNotContain(t, log, "hint: reinstall manually if the driver is broken")
	opInputMustNotContain(t, log, "to run it again: add --rerun-recorded")
}

// Case 3: a record with no stored input cannot prove a match, so it reruns.
func TestOpInputMissingRecordedInputReruns(t *testing.T) {
	a, log := opInputNewApp(t)
	opInputSeedState(t, a, "vendor/xre", operationStatusSuccess, nil, "")
	calls := 0
	run := func() error { calls++; return nil }
	op := recordedOperation{
		ID:        "vendor/xre",
		Input:     opInputPayload{Material: "xre.tar", Kernel: "5.10.0"},
		SkipHints: []string{"hint: reinstall manually if the driver is broken"},
	}
	if err := a.executeRecordedOp(op, run); err != nil {
		t.Fatalf("run: %v", err)
	}
	if calls != 1 {
		t.Fatalf("record without stored input did not rerun: %d calls", calls)
	}
	opInputMustContain(t, log, "no stored input")
	opInputMustNotContain(t, log, "already succeeded in an earlier run; skipping")
	opInputMustNotContain(t, log, "hint: reinstall manually if the driver is broken")
	opInputMustNotContain(t, log, "to run it again: add --rerun-recorded")
}

// Case 4: AlwaysRun never consults the record.
func TestOpInputAlwaysRunBypassesRecord(t *testing.T) {
	a, log := opInputNewApp(t)
	calls := 0
	run := func() error { calls++; return nil }
	op := recordedOperation{ID: "post/cmd/reload", Input: "systemctl daemon-reload", AlwaysRun: true}
	for i := 0; i < 2; i++ {
		if err := a.executeRecordedOp(op, run); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	if calls != 2 {
		t.Fatalf("AlwaysRun operation did not run every time: %d calls", calls)
	}
	opInputMustContain(t, log, "is configured to run on every apply")
	opInputMustNotContain(t, log, "input changed")
	opInputMustNotContain(t, log, "already succeeded in an earlier run; skipping")
	if _, err := os.Stat(a.operationStatePath(op.ID)); !os.IsNotExist(err) {
		t.Fatalf("AlwaysRun consulted or wrote a record: %v", err)
	}
}

// Case 5: AuditOnly never skips and is not gated by the input comparison.
func TestOpInputAuditOnlyNeverSkips(t *testing.T) {
	a, log := opInputNewApp(t)
	opInputSeedState(t, a, "post/power", operationStatusSuccess, json.RawMessage(`"on"`), "")
	calls := 0
	run := func() error { calls++; return nil }
	op := recordedOperation{ID: "post/power", Input: "off", AuditOnly: true}
	if err := a.executeRecordedOp(op, run); err != nil {
		t.Fatalf("run: %v", err)
	}
	if calls != 1 {
		t.Fatalf("AuditOnly operation was skipped: %d calls", calls)
	}
	opInputMustNotContain(t, log, "already succeeded in an earlier run; skipping")
	opInputMustNotContain(t, log, "input changed")
}

// Case 6: a failed record reruns with the existing log lines.
func TestOpInputFailedRecordReruns(t *testing.T) {
	a, log := opInputNewApp(t)
	opInputSeedState(t, a, "vendor/ofed", operationStatusFailed, json.RawMessage(`"ofed.iso"`), "installer exited 3")
	calls := 0
	run := func() error { calls++; return nil }
	op := recordedOperation{ID: "vendor/ofed", Input: "ofed.iso"}
	if err := a.executeRecordedOp(op, run); err != nil {
		t.Fatalf("run: %v", err)
	}
	if calls != 1 {
		t.Fatalf("failed operation was not rerun: %d calls", calls)
	}
	opInputMustContain(t, log, "operation vendor/ofed failed in the last run; rerunning (attempt 2)")
	opInputMustContain(t, log, "last failure: installer exited 3")
	opInputMustNotContain(t, log, "input changed")
}

// Case 7: equal input plus --rerun-recorded still forces a rerun.
func TestOpInputRerunRecordedForcesRerun(t *testing.T) {
	a, log := opInputNewApp(t)
	calls := 0
	run := func() error { calls++; return nil }
	op := recordedOperation{ID: "vendor/firmware", Input: opInputPayload{Material: "fw.bin", Kernel: "5.10.0"}}
	if err := a.executeRecordedOp(op, run); err != nil {
		t.Fatalf("first run: %v", err)
	}
	log.Reset()
	a.RerunRecorded = true
	if err := a.executeRecordedOp(op, run); err != nil {
		t.Fatalf("forced rerun: %v", err)
	}
	if calls != 2 {
		t.Fatalf("--rerun-recorded did not force a rerun: %d calls", calls)
	}
	opInputMustContain(t, log, "--rerun-recorded forces a rerun")
	opInputMustNotContain(t, log, "input changed")
	opInputMustNotContain(t, log, "already succeeded in an earlier run; skipping")
}

// Case 8: an interrupted record reruns with the existing log lines.
func TestOpInputInterruptedRecordReruns(t *testing.T) {
	a, log := opInputNewApp(t)
	opInputSeedState(t, a, "vendor/xdr", operationStatusRunning, json.RawMessage(`"xdr.iso"`), "interrupted: signal: terminated")
	calls := 0
	run := func() error { calls++; return nil }
	op := recordedOperation{ID: "vendor/xdr", Input: "xdr.iso"}
	if err := a.executeRecordedOp(op, run); err != nil {
		t.Fatalf("run: %v", err)
	}
	if calls != 1 {
		t.Fatalf("interrupted operation was not rerun: %d calls", calls)
	}
	opInputMustContain(t, log, "operation vendor/xdr was interrupted in the last run; rerunning (attempt 2)")
	opInputMustNotContain(t, log, "input changed")
}

// A rerun after a failed attempt must not be reported as an input change.
func TestOpInputFailedRunThenRetryIsNotAnInputChange(t *testing.T) {
	a, log := opInputNewApp(t)
	calls := 0
	run := func() error {
		calls++
		if calls == 1 {
			return errors.New("installer exited 3")
		}
		return nil
	}
	op := recordedOperation{ID: "vendor/ofed", Input: opInputPayload{Material: "ofed.iso", Kernel: "5.10.0"}}
	if err := a.executeRecordedOp(op, run); err == nil {
		t.Fatal("expected the first attempt to fail")
	}
	log.Reset()
	if err := a.executeRecordedOp(op, run); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if calls != 2 {
		t.Fatalf("retry did not rerun: %d calls", calls)
	}
	opInputMustContain(t, log, "failed in the last run; rerunning (attempt 2)")
	opInputMustNotContain(t, log, "input changed")
}

// The audit log truncation must never split a multi-byte rune.
func TestOpInputTruncateKeepsRuneBoundary(t *testing.T) {
	if got := truncateOperationInputForLog([]byte(`{"a":1}`)); got != `{"a":1}` {
		t.Fatalf("short input was rewritten: %q", got)
	}
	raw := append(bytes.Repeat([]byte("a"), 199), []byte("日本語")...)
	got := truncateOperationInputForLog(raw)
	if !utf8.ValidString(got) {
		t.Fatalf("truncated log broke a rune: %q", got)
	}
	if !strings.HasSuffix(got, "... (208 bytes total)") {
		t.Fatalf("missing size suffix: %q", got)
	}
	if !strings.HasPrefix(got, strings.Repeat("a", 199)) {
		t.Fatalf("unexpected prefix: %q", got)
	}
}

// The stored input round-trips through the indented record without looking changed.
func TestOpInputRecordedMatchesSurvivesIndentedRecord(t *testing.T) {
	a, _ := opInputNewApp(t)
	input := opInputPayload{Material: "ofed.iso", Kernel: "5.10.0", Devices: []string{"aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:02"}}
	if err := a.executeRecordedOp(recordedOperation{ID: "vendor/ofed", Input: input}, func() error { return nil }); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	current, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	previous, err := a.loadOperationState(a.operationStatePath("vendor/ofed"), "vendor/ofed")
	if err != nil {
		t.Fatal(err)
	}
	if !recordedInputMatches(previous.Input, current) {
		t.Fatalf("indented record did not match the current input:\nrecorded: %s\ncurrent:  %s", previous.Input, current)
	}
	changed, err := json.Marshal(opInputPayload{Material: "ofed.iso", Kernel: "5.10.1", Devices: input.Devices})
	if err != nil {
		t.Fatal(err)
	}
	if recordedInputMatches(previous.Input, changed) {
		t.Fatal("a changed input was reported as matching")
	}
	if recordedInputMatches(nil, current) {
		t.Fatal("an empty recorded input was reported as matching")
	}
}
