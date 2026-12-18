package status

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

func marshalReport(r *Report) ([]byte, error) {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

func (r *Report) renderText() string {
	var b strings.Builder

	fmt.Fprintf(&b, "env_init status  (%s)\n", r.ToolVersion)
	if r.Target.Resolved {
		fmt.Fprintf(&b, "target: %s (hostname=%s)  root=%s\n", r.Target.HostID, r.Target.Hostname, r.Root)
	} else {
		fmt.Fprintf(&b, "target: <unresolved>  root=%s\n", r.Root)
		if r.Target.ResolveError != "" {
			fmt.Fprintf(&b, "target error: %s\n", r.Target.ResolveError)
		}
	}
	if r.Target.Inventory != "" {
		fmt.Fprintf(&b, "inventory: %s", r.Target.Inventory)
		if r.Target.Sheet != "" {
			fmt.Fprintf(&b, " (sheet=%q)", r.Target.Sheet)
		}
		b.WriteString("\n")
	} else {
		b.WriteString("inventory: (not given)\n")
	}
	if r.Target.Bundle != "" {
		fmt.Fprintf(&b, "bundle:    %s\n", r.Target.Bundle)
	} else {
		b.WriteString("bundle:    (not given)\n")
	}

	b.WriteString("\nfingerprints\n")
	r.writeFingerprint(&b, "apply", r.Fingerprints.Apply, "apply-progress.json / nic-bindings.json")
	r.writeFingerprint(&b, "network-transaction", r.Fingerprints.NetworkTransaction, "network-transaction.json / network-deferred.json")
	b.WriteString("  note: kernel-boot-config.json, post-boot-physical.sha256 and\n")
	b.WriteString("        sysctl-transaction.json use their own digests (see below)\n")
	if !r.Fingerprints.Apply.Available {
		fmt.Fprintf(&b, "  note: %s\n", r.Fingerprints.Apply.Reason)
	}

	var blocking, notBlocking, unknown []Item
	for _, item := range r.Items {
		switch item.Blocking {
		case BlockingYes:
			blocking = append(blocking, item)
		case BlockingUnknown:
			unknown = append(unknown, item)
		default:
			notBlocking = append(notBlocking, item)
		}
	}

	if len(blocking) > 0 {
		fmt.Fprintf(&b, "\nBLOCKING (%d)\n", len(blocking))
		b.WriteString(strings.Repeat("─", 12) + "\n")
		for idx, item := range blocking {
			fmt.Fprintf(&b, "[%d] %s  %s\n", idx+1, item.Name, item.Path)
			writeItemFacts(&b, item)
			for _, blocker := range item.Blockers {
				fmt.Fprintf(&b, "    BLOCKS  %s\n", blocker.Source)
				writeWrapped(&b, "            ", blocker.Message)
			}
			writeRemedy(&b, item.Remedy)
		}
	}

	if len(notBlocking) > 0 {
		fmt.Fprintf(&b, "\nNOT BLOCKING (%d)\n", len(notBlocking))
		b.WriteString(strings.Repeat("─", 16) + "\n")
		for _, item := range notBlocking {
			fmt.Fprintf(&b, "  %-20s %s\n", item.Name, item.Path)
			writeItemFacts(&b, item)
			writeRemedy(&b, item.Remedy)
		}
	}

	if len(unknown) > 0 {
		fmt.Fprintf(&b, "\nUNKNOWN (%d)\n", len(unknown))
		b.WriteString(strings.Repeat("─", 10) + "\n")
		for _, item := range unknown {
			fmt.Fprintf(&b, "  %-20s %s\n", item.Name, item.Path)
			writeItemFacts(&b, item)
			for _, blocker := range item.Blockers {
				fmt.Fprintf(&b, "    BLOCKS  %s\n", blocker.Source)
				writeWrapped(&b, "            ", blocker.Message)
			}
			for _, note := range item.Notes {
				writeWrapped(&b, "        ", note)
			}
			writeRemedy(&b, item.Remedy)
		}
	}

	if len(r.Gates) > 0 {
		fmt.Fprintf(&b, "\nOUT-OF-LIST GATES (%d) — no reset-state exit\n", len(r.Gates))
		b.WriteString(strings.Repeat("─", 24) + "\n")
		for _, gate := range r.Gates {
			fmt.Fprintf(&b, "  %-28s blocking: %s\n", gate.ID, gate.Blocking)
			fmt.Fprintf(&b, "      source: %s\n", gate.Source)
			writeWrapped(&b, "      ", gate.Message)
			if gate.Approximation {
				writeWrapped(&b, "      ", gate.ApproximationNote)
			}
			fmt.Fprintf(&b, "      CLEAR   %s\n", manualRemedyText(gate.Remedy))
			fmt.Fprintf(&b, "      target  (none)\n")
		}
	}

	if len(r.Warnings) > 0 {
		b.WriteString("\nWARNINGS\n")
		for _, warning := range r.Warnings {
			writeWrapped(&b, "  ", warning)
		}
	}

	fmt.Fprintf(&b, "\nsummary: %d items, %d present, %d blocking, %d unknown; %d out-of-list gates (%d blocking, %d unknown); entries with no CLI exit: %d\n",
		r.Summary.Total, r.Summary.Present, r.Summary.Blocking, r.Summary.Unknown,
		r.Summary.Gates, r.Summary.GatesBlocking, r.Summary.GatesUnknown, r.Summary.Gaps)
	fmt.Fprintf(&b, "exit code: %d\n", r.ExitCode)
	return b.String()
}

func (r *Report) writeFingerprint(b *strings.Builder, label string, fp Fingerprint, usedBy string) {
	if fp.Available {
		fmt.Fprintf(b, "  %-20s %s   (%s)\n", label, shortDigest(fp.Value), usedBy)
		return
	}
	fmt.Fprintf(b, "  %-20s UNAVAILABLE   (%s)\n", label, usedBy)
}

func writeItemFacts(b *strings.Builder, item Item) {
	fmt.Fprintf(b, "    exists: %s   readable: %s", yesNo(item.Exists), yesNo(item.Readable))
	if item.ReadError != "" {
		fmt.Fprintf(b, "   read_error: %s", item.ReadError)
	}
	b.WriteString("\n")
	if len(item.Summary) > 0 {
		keys := make([]string, 0, len(item.Summary))
		for key := range item.Summary {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Fprintf(b, "    %s: %s\n", key, formatValue(item.Summary[key]))
		}
	}
	writeItemFingerprint(b, item.Fingerprint)
}

func writeItemFingerprint(b *strings.Builder, fp ItemFingerprint) {
	switch fp.Match {
	case MatchNA:
		if fp.Note != "" {
			fmt.Fprintf(b, "    fingerprint: n/a (%s)\n", fp.Note)
		} else {
			b.WriteString("    fingerprint: n/a\n")
		}
	case MatchUnknown:
		fmt.Fprintf(b, "    fingerprint: UNKNOWN")
		if fp.Recorded != "" {
			fmt.Fprintf(b, "  recorded %s", shortDigest(fp.Recorded))
		}
		if fp.Note != "" {
			fmt.Fprintf(b, "  — %s", fp.Note)
		}
		b.WriteString("\n")
	default:
		fmt.Fprintf(b, "    fingerprint: recorded %s  current %s -> %s\n",
			shortDigest(fp.Recorded), shortDigest(fp.Current), strings.ToUpper(fp.Match))
		if fp.Note != "" {
			fmt.Fprintf(b, "    fingerprint note: %s\n", fp.Note)
		}
	}
}

func writeRemedy(b *strings.Builder, remedy Remedy) {
	fmt.Fprintf(b, "    CLEAR   %s\n", manualRemedyText(remedy))
	if remedy.DryRun != "" {
		fmt.Fprintf(b, "    LOOK    %s\n", remedy.DryRun)
	}
	if remedy.ResetStateTarget == nil {
		b.WriteString("    target  (none)\n")
	} else {
		fmt.Fprintf(b, "    target  %s\n", *remedy.ResetStateTarget)
	}
	if remedy.Note != "" {
		writeWrapped(b, "            ", remedy.Note)
	}
}

func manualRemedyText(remedy Remedy) string {
	if remedy.Command != "" {
		return remedy.Command
	}
	switch remedy.Kind {
	case RemedyFlag:
		return "(flag)"
	case RemedyResetState:
		return "(reset-state)"
	case RemedyAutomatic:
		return "(automatic)"
	default:
		return "(no CLI exit — manual)"
	}
}

func formatValue(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case []string:
		return strings.Join(typed, ", ")
	case bool:
		return yesNo(typed)
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			return fmt.Sprint(value)
		}
		return string(raw)
	}
}

// writeWrapped prints text with a fixed indent, without breaking tokens.
func writeWrapped(b *strings.Builder, indent, text string) {
	const width = 96
	words := strings.Fields(text)
	if len(words) == 0 {
		return
	}
	line := indent
	for _, word := range words {
		if len(line)+len(word)+1 > width && line != indent {
			b.WriteString(line + "\n")
			line = indent + word
			continue
		}
		if line == indent {
			line += word
		} else {
			line += " " + word
		}
	}
	b.WriteString(line + "\n")
}
