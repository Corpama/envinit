package stateeval

import (
	"errors"
	"strings"
	"testing"
)

// The sysctl ownership gates below decide whether apply may take a key over,
// may retire it, and whether a live runtime value is an external change. Every
// observation goes through a fake capability here, so no test touches the
// machine.

type fakeSysctlConf struct {
	result Result
	calls  int
}

func (f *fakeSysctlConf) SysctlConfContent() Result {
	f.calls++
	return f.result
}

type fakeSysctlOwnership struct {
	result Result
	calls  int
}

func (f *fakeSysctlOwnership) SysctlOwnershipContent() Result {
	f.calls++
	return f.result
}

type fakeSysctlRuntime struct {
	values map[string]Result
	calls  []string
}

func (f *fakeSysctlRuntime) SysctlRuntimeValue(key string) Result {
	f.calls = append(f.calls, key)
	if result, ok := f.values[key]; ok {
		return result
	}
	return Result{Outcome: OutcomeUnreadable, Err: errors.New("no fake value for " + key)}
}

func okResult(content string) Result {
	return Result{Outcome: OutcomeOK, Data: []byte(content)}
}

func TestOwnedSysctlExternalEdit(t *testing.T) {
	entries := map[string]OwnedSysctl{
		"net.ipv4.conf.rdma1.arp_ignore": {Value: "2"},
		"net.core.rmem_max":              {Value: "212992000"},
	}
	for _, tc := range []struct {
		name    string
		conf    Result
		wantKey string
		wantErr bool
	}{
		{
			name: "every owned key still carries its recorded value",
			conf: okResult("net.ipv4.conf.rdma1.arp_ignore = 2\nnet.core.rmem_max = 212992000\n"),
		},
		{
			name: "spacing differences are not an edit",
			conf: okResult("net.ipv4.conf.rdma1.arp_ignore=  2\nnet.core.rmem_max\t=\t212992000\n"),
		},
		{
			name:    "an owned key with another value is an external edit",
			conf:    okResult("net.ipv4.conf.rdma1.arp_ignore=7\n"),
			wantKey: "net.ipv4.conf.rdma1.arp_ignore",
			wantErr: true,
		},
		{
			name: "an owned key missing from the file is not an edit",
			conf: okResult("# nothing managed here\nnet.ipv4.ip_forward = 1\n"),
		},
		{
			name: "comments and blank lines are not settings",
			conf: okResult("# net.ipv4.conf.rdma1.arp_ignore = 7\n\nnet.core.rmem_max = 212992000\n"),
		},
		{
			name: "a second line for the same key is compared too",
			conf: okResult("net.core.rmem_max = 212992000\nnet.core.rmem_max = 1\n"),
			// both owned keys are checked; only rmem_max differs here
			wantKey: "net.core.rmem_max",
			wantErr: true,
		},
		{
			name: "CRLF line endings are normalised before comparing",
			conf: okResult("net.ipv4.conf.rdma1.arp_ignore = 2\r\nnet.core.rmem_max = 212992000\r\n"),
		},
		{
			name: "a missing configuration file is empty content, not an edit",
			conf: Result{Outcome: OutcomeAbsent},
		},
		{
			name:    "an unreadable configuration file aborts",
			conf:    Result{Outcome: OutcomeUnreadable, Err: errors.New("permission denied")},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &fakeSysctlConf{result: tc.conf}
			err := OwnedSysctlExternalEdit(source, entries)
			if source.calls != 1 {
				t.Fatalf("the configuration must be observed exactly once, got %d", source.calls)
			}
			switch {
			case !tc.wantErr && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr && err == nil:
				t.Fatal("expected an error")
			}
			if !tc.wantErr {
				return
			}
			var edit *SysctlExternalEditError
			if errors.As(err, &edit) {
				if tc.wantKey == "" {
					t.Fatalf("expected the read error, got an external edit report: %v", err)
				}
				if edit.Key != tc.wantKey {
					t.Fatalf("expected key %q, got %q", tc.wantKey, edit.Key)
				}
				if want := "owned sysctl " + tc.wantKey + " has external edits"; err.Error() != want {
					t.Fatalf("expected %q, got %q", want, err.Error())
				}
				return
			}
			if tc.wantKey != "" {
				t.Fatalf("expected a *SysctlExternalEditError, got %T: %v", err, err)
			}
			if err.Error() != "permission denied" {
				t.Fatalf("expected the read error verbatim, got %q", err.Error())
			}
		})
	}
}

func TestOwnedSysctlExternalEditWithoutEntries(t *testing.T) {
	source := &fakeSysctlConf{result: okResult("net.core.rmem_max = 1\n")}
	if err := OwnedSysctlExternalEdit(source, nil); err != nil {
		t.Fatalf("no owned key can be edited: %v", err)
	}
}

func TestReadSysctlOwnership(t *testing.T) {
	for _, tc := range []struct {
		name        string
		raw         Result
		wantVersion int
		wantEntries int
		wantErr     string
	}{
		{
			name:        "an absent record keeps the caller's defaults",
			raw:         Result{Outcome: OutcomeAbsent},
			wantVersion: 1,
		},
		{
			name:        "a record that parses is decoded",
			raw:         okResult(`{"version":1,"entries":{"net.core.rmem_max":{"value":"2"}}}`),
			wantVersion: 1,
			wantEntries: 1,
		},
		{
			name:        "a record without a version keeps the caller's default",
			raw:         okResult(`{"entries":{}}`),
			wantVersion: 1,
		},
		{
			name:        "a record with another version is decoded as written",
			raw:         okResult(`{"version":3,"entries":{}}`),
			wantVersion: 3,
		},
		{
			name:    "a record that cannot be parsed is not an absent record",
			raw:     okResult(`{"version":`),
			wantErr: "read " + SysctlOwnershipFile + ": ",
		},
		{
			name:    "an unreadable record returns the read error verbatim",
			raw:     Result{Outcome: OutcomeUnreadable, Err: errors.New("permission denied")},
			wantErr: "permission denied",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &fakeSysctlOwnership{result: tc.raw}
			record := SysctlOwnership{Version: 1, Entries: map[string]OwnedSysctl{}}
			err := ReadSysctlOwnership(source, &record)
			if source.calls != 1 {
				t.Fatalf("the record must be observed exactly once, got %d", source.calls)
			}
			if tc.wantErr != "" {
				if err == nil {
					t.Fatal("expected an error")
				}
				if tc.wantErr == "permission denied" {
					if err.Error() != tc.wantErr {
						t.Fatalf("expected %q, got %q", tc.wantErr, err.Error())
					}
					return
				}
				if !strings.HasPrefix(err.Error(), tc.wantErr) {
					t.Fatalf("expected a message starting with %q, got %q", tc.wantErr, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if record.Version != tc.wantVersion {
				t.Fatalf("expected version %d, got %d", tc.wantVersion, record.Version)
			}
			if len(record.Entries) != tc.wantEntries {
				t.Fatalf("expected %d entries, got %d", tc.wantEntries, len(record.Entries))
			}
			if record.Entries == nil {
				t.Fatal("the caller's entry map must survive an absent record")
			}
		})
	}
}

func TestCheckSysctlOwnershipVersion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version int
		wantErr string
	}{
		{name: "version 1 is understood", version: 1},
		{name: "version 0 is not", version: 0, wantErr: "unsupported sysctl ownership version 0"},
		{name: "version 2 is not", version: 2, wantErr: "unsupported sysctl ownership version 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckSysctlOwnershipVersion(SysctlOwnership{Version: tc.version})
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && err == nil:
				t.Fatal("expected an error")
			case tc.wantErr != "" && err.Error() != tc.wantErr:
				t.Fatalf("expected %q, got %q", tc.wantErr, err.Error())
			}
		})
	}
}

func TestRetiredSysctlKey(t *testing.T) {
	const (
		owned     = "net.ipv4.conf.rdma1.arp_ignore"
		renamed   = "net.ipv4.conf.rdma9.arp_ignore"
		globalKey = "net.core.rmem_max"
	)
	base := SysctlTransaction{
		Version: 1,
		Old:     SysctlOwnership{Version: 1, Entries: map[string]OwnedSysctl{}},
		Next:    SysctlOwnership{Version: 1, Entries: map[string]OwnedSysctl{}},
	}
	withOld := func(key string, entry OwnedSysctl) SysctlTransaction {
		tx := base
		tx.Old = SysctlOwnership{Version: 1, Entries: map[string]OwnedSysctl{key: entry}}
		tx.Next = SysctlOwnership{Version: 1, Entries: map[string]OwnedSysctl{}}
		return tx
	}

	for _, tc := range []struct {
		name          string
		tx            SysctlTransaction
		key           string
		byMAC         map[string]string
		runtime       map[string]Result
		wantAction    RetiredSysctlAction
		wantActualKey string
		wantErr       string
		wantCalls     []string
	}{
		{
			name: "a key the next ownership still holds under the same identity is not retired",
			tx: func() SysctlTransaction {
				tx := withOld(owned, OwnedSysctl{Value: "2", MAC: "aa:bb:cc:dd:ee:01", OriginalRuntime: "0"})
				tx.Next.Entries[owned] = OwnedSysctl{Value: "2", MAC: "aa:bb:cc:dd:ee:01"}
				return tx
			}(),
			key:           owned,
			wantAction:    RetiredSysctlNothing,
			wantActualKey: owned,
		},
		{
			// The next ownership still wants this exact key, so the walk stops
			// before it reads anything: only a key the next ownership does not
			// want at all is retired.
			name: "a key the next ownership still wants under another identity is left alone",
			tx: func() SysctlTransaction {
				tx := withOld(owned, OwnedSysctl{Value: "2", MAC: "aa:bb:cc:dd:ee:01", OriginalRuntime: "0"})
				tx.Next.Entries[owned] = OwnedSysctl{Value: "2", MAC: "aa:bb:cc:dd:ee:02"}
				return tx
			}(),
			key:           owned,
			byMAC:         map[string]string{"aa:bb:cc:dd:ee:01": "rdma1"},
			wantAction:    RetiredSysctlNothing,
			wantActualKey: owned,
		},
		{
			name:          "a per-interface key without a recorded identity keeps its runtime",
			tx:            withOld(owned, OwnedSysctl{Value: "2", OriginalRuntime: "0"}),
			key:           owned,
			wantAction:    RetiredSysctlRetainUnknownOriginal,
			wantActualKey: owned,
		},
		{
			name:          "a per-interface key whose port is gone is skipped",
			tx:            withOld(owned, OwnedSysctl{Value: "2", MAC: "aa:bb:cc:dd:ee:01", OriginalRuntime: "0"}),
			key:           owned,
			byMAC:         map[string]string{"aa:bb:cc:dd:ee:02": "rdma9"},
			wantAction:    RetiredSysctlNothing,
			wantActualKey: owned,
		},
		{
			name: "a renamed port is resolved by its physical identity",
			tx:   withOld(owned, OwnedSysctl{Value: "2", MAC: "aa:bb:cc:dd:ee:01", OriginalRuntime: "0"}),
			key:  owned,
			byMAC: map[string]string{
				"aa:bb:cc:dd:ee:01": "rdma9",
			},
			runtime:       map[string]Result{renamed: okResult("0")},
			wantAction:    RetiredSysctlRuntimeUnchanged,
			wantActualKey: renamed,
			wantCalls:     []string{renamed},
		},
		{
			name: "a renamed port that now carries another desired role is left alone",
			tx: func() SysctlTransaction {
				tx := withOld(owned, OwnedSysctl{Value: "2", MAC: "aa:bb:cc:dd:ee:01", OriginalRuntime: "0"})
				tx.Next.Entries[renamed] = OwnedSysctl{Value: "1", MAC: "aa:bb:cc:dd:ee:01"}
				return tx
			}(),
			key:           owned,
			byMAC:         map[string]string{"aa:bb:cc:dd:ee:01": "rdma9"},
			wantAction:    RetiredSysctlNothing,
			wantActualKey: renamed,
		},
		{
			name:          "a key whose original runtime was never captured is retired in the file only",
			tx:            withOld(globalKey, OwnedSysctl{Value: "2"}),
			key:           globalKey,
			wantAction:    RetiredSysctlOriginalRuntimeUnknown,
			wantActualKey: globalKey,
		},
		{
			name:          "a live value equal to the original runtime needs no repair",
			tx:            withOld(globalKey, OwnedSysctl{Value: "2", OriginalRuntime: "0"}),
			key:           globalKey,
			runtime:       map[string]Result{globalKey: okResult("  0 \n")},
			wantAction:    RetiredSysctlRuntimeUnchanged,
			wantActualKey: globalKey,
			wantCalls:     []string{globalKey},
		},
		{
			name:          "a live value envinit wrote is restored to the original runtime",
			tx:            withOld(globalKey, OwnedSysctl{Value: "2", OriginalRuntime: "0"}),
			key:           globalKey,
			runtime:       map[string]Result{globalKey: okResult("2")},
			wantAction:    RetiredSysctlRestoreOriginal,
			wantActualKey: globalKey,
			wantCalls:     []string{globalKey},
		},
		{
			name:          "any other live value is an external change",
			tx:            withOld(globalKey, OwnedSysctl{Value: "2", OriginalRuntime: "0"}),
			key:           globalKey,
			runtime:       map[string]Result{globalKey: okResult("7")},
			wantAction:    RetiredSysctlAbort,
			wantActualKey: globalKey,
			wantErr:       "retired sysctl " + globalKey + " runtime changed externally",
			wantCalls:     []string{globalKey},
		},
		{
			name:          "an unreadable live value aborts with the command error",
			tx:            withOld(globalKey, OwnedSysctl{Value: "2", OriginalRuntime: "0"}),
			key:           globalKey,
			runtime:       map[string]Result{globalKey: {Outcome: OutcomeUnreadable, Err: errors.New("run sysctl: exit status 1")}},
			wantAction:    RetiredSysctlAbort,
			wantActualKey: globalKey,
			wantErr:       "run sysctl: exit status 1",
			wantCalls:     []string{globalKey},
		},
		{
			name:          "an absent live value is not an empty value",
			tx:            withOld(globalKey, OwnedSysctl{Value: "2", OriginalRuntime: "0"}),
			key:           globalKey,
			runtime:       map[string]Result{globalKey: {Outcome: OutcomeAbsent}},
			wantAction:    RetiredSysctlAbort,
			wantActualKey: globalKey,
			wantErr:       "read sysctl -n " + globalKey + ": unreadable",
			wantCalls:     []string{globalKey},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &fakeSysctlRuntime{values: tc.runtime}
			decision := RetiredSysctlKey(tc.tx, tc.key, tc.byMAC, source)
			if decision.Action != tc.wantAction {
				t.Fatalf("expected action %d, got %d (%+v)", tc.wantAction, decision.Action, decision)
			}
			if decision.Key != tc.key {
				t.Fatalf("expected key %q, got %q", tc.key, decision.Key)
			}
			if decision.ActualKey != tc.wantActualKey {
				t.Fatalf("expected actual key %q, got %q", tc.wantActualKey, decision.ActualKey)
			}
			if tc.wantErr == "" {
				if decision.Err != nil {
					t.Fatalf("unexpected error: %v", decision.Err)
				}
			} else {
				if decision.Err == nil {
					t.Fatal("expected an error")
				}
				if decision.Err.Error() != tc.wantErr {
					t.Fatalf("expected %q, got %q", tc.wantErr, decision.Err.Error())
				}
			}
			if len(source.calls) != len(tc.wantCalls) {
				t.Fatalf("expected runtime reads %v, got %v", tc.wantCalls, source.calls)
			}
			for idx, key := range tc.wantCalls {
				if source.calls[idx] != key {
					t.Fatalf("expected runtime reads %v, got %v", tc.wantCalls, source.calls)
				}
			}
			if decision.OriginalRuntime != tc.tx.Old.Entries[tc.key].OriginalRuntime {
				t.Fatalf("expected the recorded original runtime to be reported, got %q", decision.OriginalRuntime)
			}
		})
	}
}

func TestRetiredSysctlKeyReportsRestoreValue(t *testing.T) {
	tx := SysctlTransaction{
		Version: 1,
		Old:     SysctlOwnership{Version: 1, Entries: map[string]OwnedSysctl{"net.core.rmem_max": {Value: "2", OriginalRuntime: "0"}}},
		Next:    SysctlOwnership{Version: 1, Entries: map[string]OwnedSysctl{}},
	}
	source := &fakeSysctlRuntime{values: map[string]Result{"net.core.rmem_max": okResult("2")}}
	decision := RetiredSysctlKey(tx, "net.core.rmem_max", nil, source)
	if decision.Action != RetiredSysctlRestoreOriginal {
		t.Fatalf("expected a restore, got %d", decision.Action)
	}
	if decision.OriginalRuntime != "0" {
		t.Fatalf("expected the original runtime value, got %q", decision.OriginalRuntime)
	}
}
