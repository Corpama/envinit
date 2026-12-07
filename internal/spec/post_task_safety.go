package spec

import (
	"fmt"
	"path"
	"strings"
)

// criticalPostTaskPaths are never acceptable targets for a delete or move task,
// and neither are their ancestors.
var criticalPostTaskPaths = []string{
	"/etc", "/usr", "/var", "/boot", "/lib", "/lib32", "/lib64",
	"/bin", "/sbin", "/dev", "/proc", "/sys", "/run", "/root",
}

const postTaskWildcardChars = "*?[]{}`$"

// IsDangerousPostTaskType reports whether a task deletes or moves existing data.
func IsDangerousPostTaskType(taskType string) bool {
	switch strings.TrimSpace(strings.ToLower(taskType)) {
	case "rm", "mv":
		return true
	default:
		return false
	}
}

// ValidatePostTaskSafety guards delete and move tasks. It is used both during
// bundle validation and again immediately before execution, so a configuration
// edited after validation cannot slip through.
func ValidatePostTaskSafety(idx int, task PostTask) error {
	if !IsDangerousPostTaskType(task.Type) {
		return nil
	}
	kind := strings.TrimSpace(strings.ToLower(task.Type))
	var paths []string
	switch kind {
	case "rm":
		paths = []string{strings.TrimSpace(task.Path)}
	case "mv":
		paths = []string{strings.TrimSpace(task.Source), strings.TrimSpace(task.Target)}
	}
	for _, raw := range paths {
		if raw == "" {
			continue
		}
		if err := validatePostTaskPath(kind, raw); err != nil {
			return fmt.Errorf("post_tasks[%d].%s: %w", idx, kind, err)
		}
	}
	if !task.AllowDangerous {
		return fmt.Errorf("post_tasks[%d] is a %s task and is refused by default; set \"allow_dangerous\": true on this task to permit it", idx, kind)
	}
	return nil
}

func validatePostTaskPath(kind, raw string) error {
	if !strings.HasPrefix(raw, "/") {
		return fmt.Errorf("path %q must be absolute", raw)
	}
	if strings.ContainsAny(raw, postTaskWildcardChars) {
		return fmt.Errorf("path %q must not contain wildcards or shell expansions", raw)
	}
	cleaned := path.Clean(raw)
	if cleaned == "/" {
		return fmt.Errorf("path %q refers to the root directory", raw)
	}
	for _, critical := range criticalPostTaskPaths {
		if cleaned == critical {
			return fmt.Errorf("path %q is a system directory", raw)
		}
		if strings.HasPrefix(critical, cleaned+"/") {
			return fmt.Errorf("path %q contains the system directory %s", raw, critical)
		}
	}
	return nil
}
