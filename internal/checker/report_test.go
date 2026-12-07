package checker

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestCheckReportZIPKeepsOriginalVerdictAndSeparateLogs(t *testing.T) {
	report, err := newCheckReport([]string{"Preflight", checkTUIStagePing, "BW RDMA-CM"}, []string{"node-1", "node-2"})
	if err != nil {
		t.Fatal(err)
	}
	defer report.close()
	if err := report.appendLog("Preflight", "INFO ssh preflight: node-2 reachable"); err != nil {
		t.Fatal(err)
	}
	report.setResults("BW RDMA-CM", []string{"STATUS", "BANDWIDTH"}, []checkTUIItem{{ID: "bw-1", Section: "BW RDMA-CM", Status: "WAIT", Cells: []string{"WAIT", "-"}}})
	report.update(checkTUIItem{
		ID: "bw-1", Section: "BW RDMA-CM", Status: "FAIL", Cells: []string{"FAIL", "312.40 Gbps"},
		Detail:  "Threshold: 360 Gbps\n\nCLIENT OUTPUT:\nraw client output\n\nSERVER ERROR:\n-\n\nSERVER OUTPUT:\nraw server output",
		Heatmap: &checkTUIHeatmapPoint{MeasuredGBits: math.NaN()},
	})
	if err := report.appendLog("BW RDMA-CM", "raw client output\nraw server output"); err != nil {
		t.Fatal(err)
	}
	report.appendCounter("NIC counter delta summary:\nFAIL node-2 rx_crc_errors +3")
	report.finish(errCheckCanceled)
	report.update(checkTUIItem{ID: "bw-1", Section: "BW RDMA-CM", Status: "PASS", Cells: []string{"PASS", "381.70 Gbps"}, Retest: true})
	if err := report.appendLog("retests", "RETEST PASS bw-1 381.70 Gbps"); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "check.zip")
	if err := report.export(archivePath); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.OpenReader(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	entries := map[string]string{}
	for _, file := range archive.File {
		reader, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			t.Fatal(err)
		}
		entries[file.Name] = string(data)
	}
	for _, name := range []string{"report.json", "report.txt", "logs/preflight.log", "logs/bw-rdma-cm.log", "logs/counters.log", "logs/retests.log", "logs/final.log"} {
		if _, ok := entries[name]; !ok {
			t.Errorf("missing %s", name)
		}
	}
	var doc checkReportDocument
	if err := json.Unmarshal([]byte(entries["report.json"]), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Status != "cancelled" || len(doc.Stages) != 3 || len(doc.Stages[2].Items) != 1 || doc.Stages[2].Items[0].Status != "FAIL" {
		t.Fatalf("original verdict changed: %#v", doc)
	}
	if len(doc.Retests) != 1 || doc.Retests[0].Status != "PASS" {
		t.Fatalf("retest missing: %#v", doc.Retests)
	}
	if strings.Contains(entries["report.txt"], "raw client output") || !strings.Contains(entries["logs/bw-rdma-cm.log"], "raw client output") {
		t.Fatal("raw output was not separated from the report")
	}
	if err := report.export(archivePath); err == nil {
		t.Fatal("export unexpectedly overwrote an existing archive")
	}
}

func TestCheckTUIExportKeyAfterFinish(t *testing.T) {
	model := newCheckTUIModel()
	model.finished = true
	model.exportPath = filepath.Join(t.TempDir(), "结果.zip")
	called := false
	model.exportArchive = func(path string) error {
		called = true
		if path != model.exportPath {
			t.Fatalf("export path = %q", path)
		}
		return nil
	}
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	model = updated.(checkTUIModel)
	if !model.exportEditing {
		t.Fatal("e did not open export path prompt")
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(checkTUIModel)
	if !called || model.exportEditing || !strings.Contains(model.notice, "Exported") {
		t.Fatalf("export was not completed: %#v", model)
	}
}

// TestMain keeps persisted reports out of the real report directory.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "envinit-check-test-reports-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "prepare test report dir: %v\n", err)
		os.Exit(1)
	}
	_ = os.Setenv("ENVINIT_CHECK_REPORT_DIR", dir)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func newTestReport(t *testing.T, stages, hosts []string) *checkReport {
	t.Helper()
	report, err := newCheckReport(stages, hosts)
	if err != nil {
		t.Fatalf("create report: %v", err)
	}
	t.Cleanup(report.close)
	return report
}

func readReportDocument(t *testing.T, path string) checkReportDocument {
	t.Helper()
	reader, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open report archive: %v", err)
	}
	defer reader.Close()
	for _, entry := range reader.File {
		if entry.Name != "report.json" {
			continue
		}
		handle, err := entry.Open()
		if err != nil {
			t.Fatalf("open report.json: %v", err)
		}
		data, err := io.ReadAll(handle)
		_ = handle.Close()
		if err != nil {
			t.Fatalf("read report.json: %v", err)
		}
		var doc checkReportDocument
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatalf("decode report.json: %v", err)
		}
		return doc
	}
	t.Fatalf("report.json is missing from %s", path)
	return checkReportDocument{}
}

func TestCheckReportPathIsFixedAndAbsolute(t *testing.T) {
	t.Setenv("ENVINIT_CHECK_REPORT_DIR", "")
	path := defaultCheckReportPath(time.Now())
	if !filepath.IsAbs(path) {
		t.Fatalf("report path must be absolute, got %q", path)
	}
	if !strings.HasPrefix(path, "/var/lib/envinit/check-reports/") {
		t.Fatalf("report path must use the fixed directory, got %q", path)
	}
	if !strings.HasSuffix(path, ".zip") {
		t.Fatalf("report path must end in .zip, got %q", path)
	}
}

func TestPersistCheckReportWritesArchiveWithoutManualExport(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ENVINIT_CHECK_REPORT_DIR", dir)
	report := newTestReport(t, []string{"Preflight"}, []string{"node1"})
	if err := report.appendLog("Preflight", "INFO hello"); err != nil {
		t.Fatalf("append log: %v", err)
	}
	var output strings.Builder
	persistCheckReport(&output, report, nil)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read report dir: %v", err)
	}
	// The staging directory for raw logs lives next to the archives; only the
	// persisted reports are listed here.
	reports := make([]os.DirEntry, 0, len(entries))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		reports = append(reports, entry)
	}
	if len(reports) != 1 || !strings.HasSuffix(reports[0].Name(), ".zip") {
		t.Fatalf("expected exactly one persisted report, got %#v", reports)
	}
	entries = reports
	if !strings.Contains(output.String(), entries[0].Name()) {
		t.Fatalf("the persisted path was not reported:\n%s", output.String())
	}
	doc := readReportDocument(t, filepath.Join(dir, entries[0].Name()))
	if doc.Status != "passed" {
		t.Fatalf("status = %q, want passed", doc.Status)
	}
}

func TestCheckReportSeparatesUserAbortFromFailure(t *testing.T) {
	cases := map[string]struct {
		err  error
		want string
	}{
		"aborted item":  {err: fmt.Errorf("%w: %w", errCheckCanceled, errCheckItemAborted), want: "cancelled"},
		"aborted stage": {err: errCheckStageAborted, want: "cancelled"},
		"canceled":      {err: errCheckCanceled, want: "cancelled"},
		"failed":        {err: errors.New("check failed: bandwidth below threshold"), want: "failed"},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			report := newTestReport(t, nil, nil)
			report.finish(testCase.err)
			if report.status != testCase.want {
				t.Fatalf("status = %q, want %q", report.status, testCase.want)
			}
		})
	}
}

func TestCheckReportExportKeepsIncompleteLogsAsWarning(t *testing.T) {
	report := newTestReport(t, nil, nil)
	report.logErr = errors.New("disk full")
	path := filepath.Join(t.TempDir(), "report.zip")
	if err := report.export(path); err != nil {
		t.Fatalf("an incomplete raw log must not discard the report: %v", err)
	}
	doc := readReportDocument(t, path)
	found := false
	for _, warning := range doc.Warnings {
		if strings.Contains(warning, "raw log collection was incomplete") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a warning about incomplete logs, got %#v", doc.Warnings)
	}
}

func TestReportLogWriterCapturesConsoleOutput(t *testing.T) {
	report := newTestReport(t, nil, nil)
	var console strings.Builder
	tee := newReportLogWriter(&console, report)
	if _, err := io.WriteString(tee, "first line\nsecond"); err != nil {
		t.Fatalf("write: %v", err)
	}
	tee.flush()
	if console.String() != "first line\nsecond" {
		t.Fatalf("console output was altered: %q", console.String())
	}
	path := filepath.Join(t.TempDir(), "report.zip")
	if err := report.export(path); err != nil {
		t.Fatalf("export: %v", err)
	}
	reader, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	defer reader.Close()
	found := false
	for _, entry := range reader.File {
		if entry.Name != "logs/run.log" {
			continue
		}
		handle, err := entry.Open()
		if err != nil {
			t.Fatalf("open run.log: %v", err)
		}
		data, _ := io.ReadAll(handle)
		_ = handle.Close()
		if strings.Contains(string(data), "first line") && strings.Contains(string(data), "second") {
			found = true
		}
	}
	if !found {
		t.Fatalf("console output was not captured into the report log")
	}
}
