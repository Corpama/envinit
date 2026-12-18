// Package status implements the read-only `env_init status` diagnostic.
//
// Everything in this package observes state and never changes it: no file is
// created, written, renamed or removed, no flock is taken, no unit is started
// or stopped, no NIC is probed and no TTY is opened. The only external commands
// it may run are read-only queries (`systemctl is-active`, `systemctl
// list-timers`, `ip -j -4 address show`, `sysctl -n`) and only when a gate
// cannot be evaluated from sysfs or /proc alone.
//
// See docs/envinit-status-design.md for the specification this implements.
package status

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

// SchemaVersion is the version of the --json document produced by this package.
const SchemaVersion = 1

// Blocking verdicts. "unknown" is never downgraded to "no".
const (
	BlockingYes     = "yes"
	BlockingNo      = "no"
	BlockingUnknown = "unknown"
)

// Fingerprint comparison verdicts.
const (
	MatchMatch    = "match"
	MatchMismatch = "mismatch"
	MatchUnknown  = "unknown"
	MatchNA       = "n/a"
)

// Remedy kinds. "none" from the design draft is intentionally not emitted:
// every gate without a CLI exit reports kind "manual" plus HasCLI=false, so
// the gap stays countable (see Summary.Gaps) without a second vocabulary.

// ManualSiteNote is the exact text every gate without a reset-state exit must
// carry, so an operator never reads "reset-state can fix this".
const ManualSiteNote = "无 reset-state target；需人工处理现场"

// Options carries the parsed command line. Flag parsing itself lives in
// cmd/envinit/main.go.
type Options struct {
	InventoryPath string
	BundlePath    string
	Host          string
	Sheet         string
	Root          string
	Strict        bool
	Version       string
	// Now is injectable for deterministic tests.
	Now func() time.Time
}

// Target describes which machine the report is about.
type Target struct {
	HostID       string `json:"host_id"`
	Hostname     string `json:"hostname"`
	Inventory    string `json:"inventory"`
	Bundle       string `json:"bundle"`
	Sheet        string `json:"sheet"`
	HostSource   string `json:"host_source"`
	Resolved     bool   `json:"resolved"`
	ResolveError string `json:"resolve_error"`
}

// Fingerprint is one recomputed configuration fingerprint variant.
type Fingerprint struct {
	Value     string   `json:"value"`
	Available bool     `json:"available"`
	Reason    string   `json:"reason"`
	UsedBy    []string `json:"used_by"`
}

// Fingerprints holds the two variants apply actually uses.
type Fingerprints struct {
	Apply              Fingerprint `json:"apply"`
	NetworkTransaction Fingerprint `json:"network_transaction"`
}

// ItemFingerprint compares a recorded digest with the current one.
type ItemFingerprint struct {
	Field     string `json:"field"`
	Algorithm string `json:"algorithm"`
	Recorded  string `json:"recorded"`
	Current   string `json:"current"`
	Match     string `json:"match"`
	Note      string `json:"note"`
}

// Blocker is one gate that apply would trip, with apply's own message.
type Blocker struct {
	Gate    string `json:"gate"`
	Source  string `json:"source"`
	Message string `json:"message"`
}

// Remedy states the fact of how the item can be cleared. It is never advice and
// never an offer to clear anything.
type Remedy struct {
	Kind             string  `json:"kind"`
	Command          string  `json:"command"`
	ResetStateTarget *string `json:"reset_state_target"`
	HasCLI           bool    `json:"has_cli"`
	DryRun           string  `json:"dry_run"`
	Note             string  `json:"note"`
}

// Item is one state item from design §4.2.
type Item struct {
	Name        string          `json:"name"`
	Path        string          `json:"path"`
	Kind        string          `json:"kind"`
	Exists      bool            `json:"exists"`
	Readable    bool            `json:"readable"`
	ReadError   string          `json:"read_error"`
	Summary     map[string]any  `json:"summary"`
	Fingerprint ItemFingerprint `json:"fingerprint"`
	Blocking    string          `json:"blocking"`
	Blockers    []Blocker       `json:"blockers"`
	Remedy      Remedy          `json:"remedy"`
	Notes       []string        `json:"notes,omitempty"`
}

// Gate is one of the twelve out-of-list gates from design §4.3. These are not
// state items: reset-state cannot clear them, so every one of them reports a
// null reset_state_target and a manual remedy.
type Gate struct {
	ID                string `json:"id"`
	Source            string `json:"source"`
	Message           string `json:"message"`
	Blocking          string `json:"blocking"`
	Approximation     bool   `json:"approximation"`
	ApproximationNote string `json:"approximation_note"`
	RelatedItem       string `json:"related_item"`
	Remedy            Remedy `json:"remedy"`
}

// Summary aggregates the report.
type Summary struct {
	Total         int `json:"total"`
	Present       int `json:"present"`
	Blocking      int `json:"blocking"`
	Unknown       int `json:"unknown"`
	Gates         int `json:"gates"`
	GatesBlocking int `json:"gates_blocking"`
	GatesUnknown  int `json:"gates_unknown"`
	Gaps          int `json:"gaps"`
}

// Report is the whole observation.
type Report struct {
	SchemaVersion int          `json:"schema_version"`
	GeneratedAt   string       `json:"generated_at"`
	ToolVersion   string       `json:"tool_version"`
	Root          string       `json:"root"`
	Target        Target       `json:"target"`
	Fingerprints  Fingerprints `json:"fingerprints"`
	Items         []Item       `json:"items"`
	Gates         []Gate       `json:"gates"`
	Summary       Summary      `json:"summary"`
	ExitCode      int          `json:"exit_code"`
	Warnings      []string     `json:"warnings,omitempty"`
}

// ConfigError marks a problem with the command line or the planning inputs, so
// the CLI can map it to exit code 2.
type ConfigError struct{ Err error }

func (e *ConfigError) Error() string { return e.Err.Error() }
func (e *ConfigError) Unwrap() error { return e.Err }

func configErrorf(format string, args ...any) error {
	return &ConfigError{Err: fmt.Errorf(format, args...)}
}

// ExitCode returns the process exit status for a finished report.
//
//	0  no blocking item
//	1  at least one blocking == "yes" (or, with strict, at least one "unknown")
//	2  configuration error; never produced here, see Collect
func (r *Report) exitCodeFor(strict bool) int {
	if r.Summary.Blocking > 0 || r.Summary.GatesBlocking > 0 {
		return 1
	}
	if strict && (r.Summary.Unknown > 0 || r.Summary.GatesUnknown > 0) {
		return 1
	}
	return 0
}

// finalize fills the summary and exit code.
func (r *Report) finalize(strict bool) {
	present, blocking, unknown := 0, 0, 0
	for _, item := range r.Items {
		if item.Exists {
			present++
		}
		switch item.Blocking {
		case BlockingYes:
			blocking++
		case BlockingUnknown:
			unknown++
		}
	}
	gatesBlocking, gatesUnknown, gaps := 0, 0, 0
	for _, gate := range r.Gates {
		switch gate.Blocking {
		case BlockingYes:
			gatesBlocking++
		case BlockingUnknown:
			gatesUnknown++
		}
		if !gate.Remedy.HasCLI {
			gaps++
		}
	}
	for _, item := range r.Items {
		if !item.Remedy.HasCLI {
			gaps++
		}
	}
	r.Summary = Summary{
		Total:         len(r.Items),
		Present:       present,
		Blocking:      blocking,
		Unknown:       unknown,
		Gates:         len(r.Gates),
		GatesBlocking: gatesBlocking,
		GatesUnknown:  gatesUnknown,
		Gaps:          gaps,
	}
	r.ExitCode = r.exitCodeFor(strict)
}

// Collect observes the machine and returns a report. It never mutates anything.
func Collect(opts Options, stderr io.Writer) (*Report, error) {
	if stderr == nil {
		stderr = io.Discard
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	root := opts.Root
	if strings.TrimSpace(root) == "" {
		root = "/"
	}

	report := &Report{
		SchemaVersion: SchemaVersion,
		GeneratedAt:   now().UTC().Format(time.RFC3339),
		ToolVersion:   opts.Version,
		Root:          root,
		Target: Target{
			Inventory:  opts.InventoryPath,
			Bundle:     opts.BundlePath,
			Sheet:      opts.Sheet,
			HostSource: "none",
		},
	}

	e, err := newEnv(opts, root, stderr)
	if err != nil {
		return nil, err
	}
	report.Target = e.target(opts)
	report.Fingerprints = e.fingerprints()
	report.Warnings = append(report.Warnings, e.warnings...)

	report.Items = e.collectItems()
	report.Gates = e.collectGates()
	report.finalize(opts.Strict)
	return report, nil
}

// WriteText renders the human-readable report.
func (r *Report) WriteText(w io.Writer) error {
	_, err := io.WriteString(w, r.renderText())
	return err
}

// WriteJSON renders the machine-readable report.
func (r *Report) WriteJSON(w io.Writer) error {
	data, err := marshalReport(r)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}
