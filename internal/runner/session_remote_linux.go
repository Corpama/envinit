//go:build linux

package runner

import (
	"os"
	"strconv"
	"strings"
)

// remoteSession reports whether this process was started from a remote login
// session, and why. The parent process chain is authoritative because sudo, a
// wrapper script or a service manager may strip SSH_* environment variables;
// the environment is only a fallback when /proc cannot be read.
func remoteSession() (bool, string) {
	pid := os.Getppid()
	for depth := 0; depth < 32 && pid > 1; depth++ {
		comm, ppid, ok := readProcStat(pid)
		if !ok {
			break
		}
		if strings.Contains(comm, "sshd") {
			return true, "parent process " + comm
		}
		pid = ppid
	}
	for _, key := range []string{"SSH_CONNECTION", "SSH_TTY", "SSH_CLIENT"} {
		if os.Getenv(key) != "" {
			return true, "environment " + key
		}
	}
	return false, ""
}

// readProcStat returns the command name and parent pid from /proc/<pid>/stat.
func readProcStat(pid int) (comm string, ppid int, ok bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", 0, false
	}
	text := string(data)
	open := strings.IndexByte(text, '(')
	closing := strings.LastIndexByte(text, ')')
	if open < 0 || closing < open {
		return "", 0, false
	}
	comm = text[open+1 : closing]
	fields := strings.Fields(text[closing+1:])
	if len(fields) < 2 {
		return "", 0, false
	}
	ppid, err = strconv.Atoi(fields[1])
	if err != nil {
		return "", 0, false
	}
	return comm, ppid, true
}
