package runner

import "errors"

// Sentinel errors let the CLI map a failure onto a distinct exit code without
// inspecting message text.
var (
	// ErrConfig marks a bundle, inventory, or command-line configuration problem.
	ErrConfig = errors.New("configuration error")
	// ErrUserCanceled marks a deliberate abort in an interactive prompt.
	ErrUserCanceled = errors.New("canceled by user")
	// ErrInterrupted marks a run stopped by SIGINT/SIGTERM after orderly cleanup.
	ErrInterrupted = errors.New("interrupted")
	// ErrManualIntervention marks a state that cannot be resolved automatically
	// and needs a human decision before the next run.
	ErrManualIntervention = errors.New("manual intervention required")
)
