package runner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// defaultBackupRetention is how many timestamped backup sets an apply keeps.
const defaultBackupRetention = 5

var backupSetPattern = regexp.MustCompile(`^\d{8}_\d{6}(?:\.\d+)?$`)

// PruneBackups removes the oldest timestamped backup sets under the backup root
// and keeps the newest keep entries. It returns the removed directories.
func (a *App) PruneBackups(keep int) ([]string, error) {
	if keep < 1 {
		return nil, fmt.Errorf("keep must be at least 1")
	}
	root := strings.TrimSpace(a.Bundle.Defaults.BackupRoot)
	if root == "" {
		root = defaultBackupRoot
	}
	dir := a.targetPath(root)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read backup root %s: %w", dir, err)
	}
	sets := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || !backupSetPattern.MatchString(entry.Name()) {
			continue
		}
		sets = append(sets, entry.Name())
	}
	// Timestamped names sort chronologically, so the oldest come first.
	sort.Strings(sets)
	if len(sets) <= keep {
		return nil, nil
	}
	removed := make([]string, 0, len(sets)-keep)
	for _, name := range sets[:len(sets)-keep] {
		path := filepath.Join(dir, name)
		if a.DryRun {
			a.logf("dry-run: would remove old backup set %s", path)
			removed = append(removed, path)
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			return removed, fmt.Errorf("remove old backup set %s: %w", path, err)
		}
		a.logf("removed old backup set %s", path)
		removed = append(removed, path)
	}
	return removed, nil
}
