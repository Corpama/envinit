//go:build !linux

package runner

import "os"

// remoteSession falls back to the environment where the parent process chain
// cannot be inspected.
func remoteSession() (bool, string) {
	for _, key := range []string{"SSH_CONNECTION", "SSH_TTY", "SSH_CLIENT"} {
		if os.Getenv(key) != "" {
			return true, "environment " + key
		}
	}
	return false, ""
}
