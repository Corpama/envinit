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
	"sort"
	"strings"
	"sync"
	"time"
)

// checkReport collects the same result updates sent to the TUI, while keeping
// raw output on disk so a long check does not retain its logs in memory.
type checkReport struct {
	mu       sync.Mutex
	dir      string
	started  time.Time
	ended    time.Time
	hosts    []string
	stages   []string
	tables   map[string]checkTUITable
	retests  []checkTUIItem
	counters []string
	logs     map[string]*os.File
	logErr   error
	status   string
	finalErr string
	warnings []string
}

type checkReportDocument struct {
	SchemaVersion int                `json:"schema_version"`
	StartedAt     string             `json:"started_at"`
	EndedAt       string             `json:"ended_at"`
	Hosts         []string           `json:"hosts"`
	Status        string             `json:"status"`
	Error         string             `json:"error,omitempty"`
	Stages        []checkReportStage `json:"stages"`
	Counters      []string           `json:"counter_summaries,omitempty"`
	Warnings      []string           `json:"warnings,omitempty"`
	Retests       []checkReportItem  `json:"retests,omitempty"`
}

type checkReportStage struct {
	Name    string            `json:"name"`
	Headers []string          `json:"headers"`
	Items   []checkReportItem `json:"items"`
}

type checkReportItem struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	// State is the three-state verdict (pass/warn/fail) so consumers do not have
	// to interpret the status text.
	State   string                `json:"state"`
	Cells   []string              `json:"cells"`
	Detail  string                `json:"detail,omitempty"`
	Plot    *checkTUIPlotPoint    `json:"plot,omitempty"`
	Heatmap *checkTUIHeatmapPoint `json:"heatmap,omitempty"`
}

func newCheckReport(stages, hosts []string) (*checkReport, error) {
	return newCheckReportIn(checkReportStagingDir(), stages, hosts)
}

// newCheckReportIn stages the raw logs in a dedicated directory instead of the
// shared system temp directory, so an interrupted run leaves a predictable
// location that the next start sweeps.
func newCheckReportIn(base string, stages, hosts []string) (*checkReport, error) {
	if strings.TrimSpace(base) == "" {
		base = os.TempDir()
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, err
	}
	// The owning pid is part of the name so a concurrent run's staging directory
	// survives the startup sweep of another process.
	dir, err := os.MkdirTemp(base, fmt.Sprintf("check-report-%d-", os.Getpid()))
	if err != nil {
		return nil, err
	}
	// The report is an internal acceptance artifact: it keeps the raw values so
	// results can be matched against the machines and commands that produced
	// them. Nothing is redacted.
	return &checkReport{dir: dir, started: time.Now(), hosts: append([]string(nil), hosts...), stages: append([]string(nil), stages...), tables: map[string]checkTUITable{}, logs: map[string]*os.File{}, status: "incomplete"}, nil
}

// checkReportStagingDir keeps raw check logs next to the persisted reports
// instead of in the shared system temp directory, and falls back the same way
// the persisted report does when the system location is not writable.
func checkReportStagingDir() string {
	base := filepath.Join(checkReportBaseDir(), ".staging")
	if checkReportDirWritable(base) {
		return base
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		fallback := filepath.Join(home, ".envinit", "check-reports", ".staging")
		if checkReportDirWritable(fallback) {
			return fallback
		}
	}
	return os.TempDir()
}

// sweepCheckReportStaging removes staging directories left behind by a killed
// run. Directories owned by a live process are kept, so a concurrent check is
// never disturbed.
func sweepCheckReportStaging(base string) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "check-report-") {
			continue
		}
		if stagingOwnerAlive(entry.Name(), "check-report-") {
			continue
		}
		_ = os.RemoveAll(filepath.Join(base, entry.Name()))
	}
}

// checkReportDir is the fixed location for persisted check reports. A relative
// path made the report land wherever the operator happened to start the command,
// which is why reports were so often "lost".
const checkReportDir = "/var/lib/envinit/check-reports"

// checkReportBaseDir allows an operator (and the tests) to redirect reports
// without changing the default location.
func checkReportBaseDir() string {
	if override := strings.TrimSpace(os.Getenv("ENVINIT_CHECK_REPORT_DIR")); override != "" {
		return override
	}
	return checkReportDir
}

func defaultCheckReportPath(started time.Time) string {
	return filepath.Join(checkReportBaseDir(), "check-"+started.Format("20060102-150405")+".zip")
}

// resolveCheckReportPath returns the fixed report path, falling back to the
// operator's home directory when the system location is not writable (running
// the check without root).
func resolveCheckReportPath(started time.Time) string {
	name := "check-" + started.Format("20060102-150405") + ".zip"
	base := checkReportBaseDir()
	if checkReportDirWritable(base) {
		return filepath.Join(base, name)
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		fallback := filepath.Join(home, ".envinit", "check-reports")
		if checkReportDirWritable(fallback) {
			return filepath.Join(fallback, name)
		}
	}
	return defaultCheckReportPath(started)
}

func checkReportDirWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false
	}
	probe, err := os.CreateTemp(dir, ".probe-")
	if err != nil {
		return false
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return true
}

// reportLogWriter tees everything written to the console into the report, so a
// run without the TUI still produces a report with its raw output.
type reportLogWriter struct {
	mu      sync.Mutex
	inner   io.Writer
	report  *checkReport
	pending string
}

func newReportLogWriter(inner io.Writer, report *checkReport) *reportLogWriter {
	return &reportLogWriter{inner: inner, report: report}
}

func (w *reportLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	written, err := w.inner.Write(p)
	w.pending += string(p)
	for {
		idx := strings.IndexByte(w.pending, '\n')
		if idx < 0 {
			break
		}
		line := w.pending[:idx]
		w.pending = w.pending[idx+1:]
		// A log write problem must never break the run itself; it is recorded
		// on the report and surfaced as a warning.
		_ = w.report.appendLog("run", line)
	}
	return written, err
}

func (w *reportLogWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if strings.TrimSpace(w.pending) == "" {
		w.pending = ""
		return
	}
	_ = w.report.appendLog("run", w.pending)
	w.pending = ""
}

// artifactDir returns a directory inside the report staging area for raw
// artifacts that must be archived with the report, such as per-case XCCL logs.
func (r *checkReport) artifactDir(name string) (string, error) {
	dir := filepath.Join(r.dir, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func (r *checkReport) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, file := range r.logs {
		_ = file.Close()
	}
	_ = os.RemoveAll(r.dir)
}

func (r *checkReport) setWarnings(warnings []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.warnings = append([]string(nil), warnings...)
}

func (r *checkReport) setHosts(hosts []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hosts = append([]string(nil), hosts...)
}

func (r *checkReport) setResults(stage string, headers []string, items []checkTUIItem) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !containsString(r.stages, stage) {
		r.stages = append(r.stages, stage)
	}
	r.tables[stage] = checkTUITable{Headers: append([]string(nil), headers...), Items: cloneReportItems(items)}
}

func (r *checkReport) update(item checkTUIItem) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if item.Retest {
		if item.Status != "RUNNING" && item.Status != "WAIT" {
			r.retests = append(r.retests, cloneReportItems([]checkTUIItem{item})[0])
		}
		return
	}
	table := r.tables[item.Section]
	for idx := range table.Items {
		if table.Items[idx].ID == item.ID {
			table.Items[idx] = cloneReportItems([]checkTUIItem{item})[0]
			r.tables[item.Section] = table
			return
		}
	}
	table.Items = append(table.Items, cloneReportItems([]checkTUIItem{item})[0])
	r.tables[item.Section] = table
}

func cloneReportItems(items []checkTUIItem) []checkTUIItem {
	out := make([]checkTUIItem, len(items))
	for i, item := range items {
		item.Cells = append([]string(nil), item.Cells...)
		out[i] = item
	}
	return out
}

func (r *checkReport) appendCounter(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counters = append(r.counters, strings.TrimSpace(text))
	if err := r.appendLogLocked("counters", text); err != nil && r.logErr == nil {
		r.logErr = err
	}
}

func (r *checkReport) appendLog(stage, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.appendLogLocked(stage, value)
	if err != nil && r.logErr == nil {
		r.logErr = err
	}
	return err
}

func (r *checkReport) appendLogLocked(stage, value string) error {
	if stage == "" {
		stage = "preflight"
	}
	file := r.logs[stage]
	if file == nil {
		var err error
		file, err = os.OpenFile(filepath.Join(r.dir, reportLogName(stage)), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		r.logs[stage] = file
	}
	if !strings.HasSuffix(value, "\n") {
		value += "\n"
	}
	_, err := io.WriteString(file, value)
	return err
}

func reportLogName(stage string) string {
	var b strings.Builder
	for _, ch := range strings.ToLower(stage) {
		if ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' {
			b.WriteRune(ch)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-") + ".log"
}

func (r *checkReport) finish(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ended = time.Now()
	r.status = "passed"
	if err != nil {
		r.status = "failed"
		r.finalErr = err.Error()
		// A user abort is not a check failure: the two must stay distinguishable
		// in the report, matching the "user canceled" exit code.
		if errors.Is(err, errCheckCanceled) || errors.Is(err, errCheckItemAborted) || errors.Is(err, errCheckStageAborted) {
			r.status = "cancelled"
		}
		if logErr := r.appendLogLocked("final", "FINAL ERROR: "+err.Error()); logErr != nil && r.logErr == nil {
			r.logErr = logErr
		}
	}
}

func (r *checkReport) document() checkReportDocument {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Every collection is emitted as an array, never as null: a stage without a
	// table is a normal outcome, and consumers should not have to special-case
	// it.
	doc := checkReportDocument{
		SchemaVersion: 1,
		StartedAt:     r.started.Format(time.RFC3339),
		Hosts:         []string{},
		Status:        r.status,
		Error:         r.finalErr,
		Stages:        []checkReportStage{},
		Counters:      []string{},
		Warnings:      []string{},
		Retests:       []checkReportItem{},
	}
	doc.Hosts = append(doc.Hosts, r.hosts...)
	doc.Counters = append(doc.Counters, r.counters...)
	doc.Warnings = append(doc.Warnings, r.warnings...)
	if !r.ended.IsZero() {
		doc.EndedAt = r.ended.Format(time.RFC3339)
	}
	for _, stage := range r.stages {
		table := r.tables[stage]
		entry := checkReportStage{Name: stage, Headers: append([]string{}, table.Headers...), Items: []checkReportItem{}}
		for _, item := range table.Items {
			entry.Items = append(entry.Items, reportItem(item))
		}
		doc.Stages = append(doc.Stages, entry)
	}
	for _, item := range r.retests {
		doc.Retests = append(doc.Retests, reportItem(item))
	}
	return doc
}

func reportItem(item checkTUIItem) checkReportItem {
	result := checkReportItem{ID: item.ID, Status: item.Status, State: stateForStatus(item.Status), Cells: append([]string{}, item.Cells...), Detail: reportDetail(item.Detail)}
	if item.Plot != nil {
		point := *item.Plot
		point.AlgBW = finiteReportValue(point.AlgBW)
		point.BusBW = finiteReportValue(point.BusBW)
		result.Plot = &point
	}
	if item.Heatmap != nil {
		point := *item.Heatmap
		point.MeasuredGBits = finiteReportValue(point.MeasuredGBits)
		point.BaselineGBits = finiteReportValue(point.BaselineGBits)
		point.ThresholdGBits = finiteReportValue(point.ThresholdGBits)
		result.Heatmap = &point
	}
	return result
}

func finiteReportValue(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return value
}

func reportDetail(detail string) string {
	var lines []string
	skipOutput := false
	for _, line := range strings.Split(detail, "\n") {
		switch strings.TrimSpace(line) {
		case "CLIENT OUTPUT:", "SERVER OUTPUT:":
			skipOutput = true
			lines = append(lines, line+" see logs/")
			continue
		case "SERVER ERROR:":
			skipOutput = false
		}
		if !skipOutput {
			lines = append(lines, line)
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func (r *checkReport) export(path string) error {
	r.mu.Lock()
	logErr := r.logErr
	r.mu.Unlock()
	path = strings.TrimSpace(path)
	if path == "" || filepath.Ext(path) != ".zip" {
		return fmt.Errorf("export path must end in .zip")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(absolute), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(absolute, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	remove := true
	defer func() {
		_ = file.Close()
		if remove {
			_ = os.Remove(absolute)
		}
	}()
	archive := zip.NewWriter(file)
	doc := r.document()
	if logErr != nil {
		// Incomplete raw logs downgrade to a warning inside the report instead of
		// throwing the whole archive away.
		doc.Warnings = append(doc.Warnings, fmt.Sprintf("raw log collection was incomplete: %v", logErr))
	}
	jsonData, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := zipReportBytes(archive, "report.json", append(jsonData, '\n')); err != nil {
		return err
	}
	if err := zipReportBytes(archive, "report.txt", []byte(formatCheckReport(doc))); err != nil {
		return err
	}
	r.mu.Lock()
	stages := make([]string, 0, len(r.logs))
	for stage := range r.logs {
		stages = append(stages, stage)
	}
	sort.Strings(stages)
	for _, stage := range stages {
		if err := r.logs[stage].Sync(); err != nil {
			r.mu.Unlock()
			return err
		}
	}
	r.mu.Unlock()
	for _, stage := range stages {
		input, err := os.Open(filepath.Join(r.dir, reportLogName(stage)))
		if err != nil {
			return err
		}
		raw, readErr := io.ReadAll(input)
		_ = input.Close()
		if readErr != nil {
			return readErr
		}
		// Raw logs are archived unchanged: the report is an internal artifact
		// and the original command output is what makes it useful.
		if err := zipReportBytes(archive, "logs/"+reportLogName(stage), raw); err != nil {
			return err
		}
	}
	if err := r.zipArtifacts(archive); err != nil {
		return err
	}
	if err := archive.Close(); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	remove = false
	return nil
}

func zipReportBytes(archive *zip.Writer, name string, data []byte) error {
	entry, err := archive.Create(name)
	if err != nil {
		return err
	}
	_, err = entry.Write(data)
	return err
}

// zipArtifacts archives raw artifacts staged by sub-checks, for example the
// per-case XCCL logs. They are kept unchanged, like the stage logs.
func (r *checkReport) zipArtifacts(archive *zip.Writer) error {
	base := filepath.Join(r.dir, "xccl-cases")
	entries, err := os.ReadDir(base)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(base, name))
		if err != nil {
			return err
		}
		if err := zipReportBytes(archive, "logs/xccl-cases/"+name, raw); err != nil {
			return err
		}
	}
	return nil
}

func formatCheckReport(doc checkReportDocument) string {
	var b strings.Builder
	fmt.Fprintln(&b, "env_init Check 测试报告")
	fmt.Fprintln(&b, strings.Repeat("=", 60))
	fmt.Fprintf(&b, "开始：%s\n结束：%s\n主机：%s\n结论：%s\n", doc.StartedAt, doc.EndedAt, strings.Join(doc.Hosts, ", "), strings.ToUpper(doc.Status))
	if doc.Error != "" {
		fmt.Fprintf(&b, "错误：%s\n", doc.Error)
	}
	for _, stage := range doc.Stages {
		fmt.Fprintf(&b, "\n[%s]  原始日志：logs/%s\n", stage.Name, reportLogName(stage.Name))
		if len(stage.Headers) > 0 {
			fmt.Fprintln(&b, strings.Join(stage.Headers, " | "))
		}
		for _, item := range stage.Items {
			fmt.Fprintln(&b, strings.Join(item.Cells, " | "))
			if item.Detail != "" {
				fmt.Fprintf(&b, "  %s\n", strings.ReplaceAll(item.Detail, "\n", "\n  "))
			}
		}
	}
	if len(doc.Warnings) > 0 {
		fmt.Fprintln(&b, "\n[Warnings]  需要注意但不阻塞验收")
		for _, warning := range doc.Warnings {
			fmt.Fprintf(&b, "WARN %s\n", warning)
		}
	}
	if len(doc.Counters) > 0 {
		fmt.Fprintln(&b, "\n[Counter Delta]  原始日志：logs/counters.log")
		for _, summary := range doc.Counters {
			fmt.Fprintln(&b, summary)
		}
	}
	if len(doc.Retests) > 0 {
		fmt.Fprintln(&b, "\n[单项重测]  不改变原始整轮结论；原始日志：logs/retests.log")
		for _, item := range doc.Retests {
			fmt.Fprintf(&b, "%s | %s\n", item.Status, strings.Join(item.Cells, " | "))
		}
	}
	return b.String()
}
