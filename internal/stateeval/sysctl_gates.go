package stateeval

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Sysctl ownership judgements that have to observe the machine.
//
// Nothing in this file touches the filesystem or runs a command: every
// observation goes through one of the capability interfaces below, which
// internal/runner implements against the real system and tests implement with
// a fake. The decisions themselves — which key is retired, which key it is
// renamed to, whether a live value is an external change — live here, so apply
// and status cannot drift apart.

// SysctlConfSource observes the persisted sysctl configuration file.
type SysctlConfSource interface {
	// SysctlConfContent returns the content of SysctlConfFile below the
	// alternate root.
	//
	// A file that does not exist is OutcomeAbsent and never OutcomeUnreadable:
	// apply treats a missing configuration as empty content and keeps going,
	// while a file that exists but cannot be read aborts the stage.
	SysctlConfContent() Result
}

// SysctlOwnershipSource observes the persisted sysctl ownership record.
type SysctlOwnershipSource interface {
	// SysctlOwnershipContent returns the content of SysctlOwnershipFile below
	// the alternate root.
	//
	// A record that does not exist is OutcomeAbsent: apply then keeps its
	// defaults, which is not the same as a record that exists and cannot be
	// read or parsed.
	SysctlOwnershipContent() Result
}

// SysctlRuntimeSource observes one live sysctl value.
type SysctlRuntimeSource interface {
	// SysctlRuntimeValue returns the unnormalised output of `sysctl -n <key>`
	// in Data.
	//
	// A key that cannot be read is OutcomeUnreadable with Err carrying the
	// command failure: apply aborts on it, so an unreadable key must never be
	// reported as an empty value. There is no absent case — a key the kernel
	// does not have is a command failure.
	SysctlRuntimeValue(key string) Result
}

// unreadable returns the error a read that produced OutcomeUnreadable must
// abort with. A conforming capability always sets Err; the fallback keeps a
// capability that reports unreadable without a reason from being mistaken for a
// successful read.
func unreadable(path string, r Result) error {
	if r.Err != nil {
		return r.Err
	}
	return fmt.Errorf("read %s: unreadable", path)
}

// SysctlConfLines splits persisted sysctl configuration content into the lines
// the ownership judgements compare against: CRLF is normalised to LF first, and
// the trailing newline yields a final empty line. Empty content is one empty
// line, which is what a missing file looks like to apply.
func SysctlConfLines(content []byte) []string {
	return strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")
}

// SysctlExternalEditError reports an owned sysctl key whose persisted value no
// longer matches the value ownership recorded. Its text is apply's.
type SysctlExternalEditError struct {
	Key string
}

func (e *SysctlExternalEditError) Error() string {
	return fmt.Sprintf("owned sysctl %s has external edits", e.Key)
}

// SysctlRuntimeChangedError reports a retired sysctl key whose live value was
// changed by something other than envinit. Its text is apply's.
type SysctlRuntimeChangedError struct {
	Key string
}

func (e *SysctlRuntimeChangedError) Error() string {
	return fmt.Sprintf("retired sysctl %s runtime changed externally", e.Key)
}

// OwnedSysctlExternalEdit reports the first owned key whose value in the
// persisted sysctl configuration differs from the value ownership recorded.
//
// It returns nil when no owned key was edited, the read error when the
// configuration cannot be read, and a *SysctlExternalEditError naming the key
// when one was. entries is walked in map order, exactly like apply does, so
// with several edited keys the key named is the one apply's error names.
func OwnedSysctlExternalEdit(source SysctlConfSource, entries map[string]OwnedSysctl) error {
	conf := source.SysctlConfContent()
	if conf.Unreadable() {
		return unreadable(SysctlConfFile, conf)
	}
	lines := SysctlConfLines(conf.Data)
	for key, entry := range entries {
		for _, line := range lines {
			k, v, ok := ParseSysctlLine(line)
			if ok && k == key && NormalizedSysctlValue(v) != entry.Value {
				return &SysctlExternalEditError{Key: key}
			}
		}
	}
	return nil
}

// ReadSysctlOwnership decodes one observation of the ownership record into
// into, the way apply reads it:
//
//   - a record that does not exist leaves into untouched, because apply starts
//     from version 1 and an empty entry map and treats an absent record as "no
//     ownership history yet", not as an error;
//   - a record that exists but cannot be read returns the read error verbatim;
//   - a record that exists but cannot be parsed returns "read <path>: <err>".
//
// Decoding into an existing value is deliberate: JSON fields the record does
// not carry keep the defaults the caller started from.
func ReadSysctlOwnership(source SysctlOwnershipSource, into *SysctlOwnership) error {
	raw := source.SysctlOwnershipContent()
	switch {
	case raw.Absent():
		return nil
	case raw.Unreadable():
		return unreadable(SysctlOwnershipFile, raw)
	}
	if err := json.Unmarshal(raw.Data, into); err != nil {
		return fmt.Errorf("read %s: %w", SysctlOwnershipFile, err)
	}
	return nil
}

// CheckSysctlOwnershipVersion reports apply's verdict on a decoded ownership
// record: only version 1 is understood, and anything else blocks the run.
func CheckSysctlOwnershipVersion(ownership SysctlOwnership) error {
	if ownership.Version != 1 {
		return fmt.Errorf("unsupported sysctl ownership version %d", ownership.Version)
	}
	return nil
}

// RetiredSysctlAction is what apply does with one retired key of a prepared
// sysctl transaction.
type RetiredSysctlAction int

const (
	// RetiredSysctlNothing means the key is not retired at all, or is retired
	// without anything to observe or repair.
	RetiredSysctlNothing RetiredSysctlAction = iota
	// RetiredSysctlRetainUnknownOriginal means the key names an interface and
	// the record carries no physical identity for it, so the original runtime
	// value can never be restored.
	RetiredSysctlRetainUnknownOriginal
	// RetiredSysctlOriginalRuntimeUnknown means the record never captured the
	// original runtime value, so only the persisted entry is retired.
	RetiredSysctlOriginalRuntimeUnknown
	// RetiredSysctlRuntimeUnchanged means the live value is still the original
	// runtime value and needs no repair.
	RetiredSysctlRuntimeUnchanged
	// RetiredSysctlRestoreOriginal means the live value is the value envinit
	// wrote, so the original runtime value has to be written back.
	RetiredSysctlRestoreOriginal
	// RetiredSysctlAbort means apply stops; Err carries the error it returns.
	RetiredSysctlAbort
)

// RetiredSysctlDecision is the outcome for one retired key.
type RetiredSysctlDecision struct {
	// Action is what apply does with the key.
	Action RetiredSysctlAction
	// Key is the retired key as the transaction records it.
	Key string
	// ActualKey is the key that exists now: for a per-interface key whose
	// physical port was renamed, the same parameter on the current interface
	// name. It equals Key when no rename applies.
	ActualKey string
	// OriginalRuntime is the runtime value recorded before envinit took the key
	// over; it is what RetiredSysctlRestoreOriginal has to write back.
	OriginalRuntime string
	// Err is set only for RetiredSysctlAbort.
	Err error
}

// RetiredSysctlKey classifies one retired key of a prepared sysctl transaction.
//
// It reproduces apply's walk over the transaction's old entries:
//
//   - a key the next ownership still holds under the same physical identity is
//     not retired;
//   - a per-interface key is resolved by the physical identity recorded for it,
//     even after a rename reused the logical interface name;
//   - a key the next ownership wants under its current name is left alone;
//   - a key whose original runtime value was never captured is retired in the
//     persisted file only;
//   - otherwise the live value decides: unchanged means nothing to do, the
//     value envinit wrote means it has to be restored, and anything else is an
//     external change that aborts the run.
//
// byMAC is the MAC → interface name index of the running system. It is passed
// in rather than observed here because apply builds it once, before the walk,
// and every key has to be judged against that same snapshot.
func RetiredSysctlKey(tx SysctlTransaction, key string, byMAC map[string]string, runtime SysctlRuntimeSource) RetiredSysctlDecision {
	old := tx.Old.Entries[key]
	decision := RetiredSysctlDecision{
		Action:          RetiredSysctlNothing,
		Key:             key,
		ActualKey:       key,
		OriginalRuntime: old.OriginalRuntime,
	}
	if next, exists := tx.Next.Entries[key]; exists && next.MAC == old.MAC {
		return decision
	}
	if iface := SysctlInterface(key); iface != "" {
		if old.MAC == "" {
			decision.Action = RetiredSysctlRetainUnknownOriginal
			return decision
		}
		name := byMAC[old.MAC]
		if name == "" {
			return decision
		}
		decision.ActualKey = strings.Replace(key, ".conf."+iface+".", ".conf."+name+".", 1)
	}
	if _, wanted := tx.Next.Entries[decision.ActualKey]; wanted {
		return decision
	}
	if old.OriginalRuntime == "" {
		decision.Action = RetiredSysctlOriginalRuntimeUnknown
		return decision
	}
	observed := runtime.SysctlRuntimeValue(decision.ActualKey)
	if !observed.OK() {
		decision.Action = RetiredSysctlAbort
		decision.Err = unreadable("sysctl -n "+decision.ActualKey, observed)
		return decision
	}
	current := NormalizedSysctlValue(string(observed.Data))
	if current == old.OriginalRuntime {
		decision.Action = RetiredSysctlRuntimeUnchanged
		return decision
	}
	if current != old.Value {
		decision.Action = RetiredSysctlAbort
		decision.Err = &SysctlRuntimeChangedError{Key: decision.ActualKey}
		return decision
	}
	decision.Action = RetiredSysctlRestoreOriginal
	return decision
}
