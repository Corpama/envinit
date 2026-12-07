package checker

import "testing"

func TestReportDocumentEmitsEmptyArrays(t *testing.T) {
	report, err := newCheckReportIn(t.TempDir(), []string{"Preflight"}, nil)
	if err != nil {
		t.Fatalf("new report: %v", err)
	}
	defer report.close()
	doc := report.document()
	if doc.Stages == nil || doc.Hosts == nil || doc.Counters == nil || doc.Warnings == nil || doc.Retests == nil {
		t.Fatalf("document must not contain null collections: %+v", doc)
	}
	if len(doc.Stages) != 1 || doc.Stages[0].Headers == nil || doc.Stages[0].Items == nil {
		t.Fatalf("stage entry must carry empty arrays: %+v", doc.Stages)
	}
}

func TestReportKeepsRawValues(t *testing.T) {
	report, err := newCheckReportIn(t.TempDir(), []string{"Preflight"}, []string{"node1"})
	if err != nil {
		t.Fatalf("new report: %v", err)
	}
	defer report.close()
	report.setHosts([]string{"node1"})
	report.setWarnings([]string{"node1 192.168.32.11 gid 0xfe80000000000001"})
	doc := report.document()
	if len(doc.Hosts) != 1 || doc.Hosts[0] != "node1" {
		t.Fatalf("host names must stay untouched: %+v", doc.Hosts)
	}
	if len(doc.Warnings) != 1 || doc.Warnings[0] != "node1 192.168.32.11 gid 0xfe80000000000001" {
		t.Fatalf("warnings must stay untouched: %+v", doc.Warnings)
	}
}

func TestComparePortValuesSortsNumerically(t *testing.T) {
	if comparePortValues("1859", "18516") >= 0 {
		t.Fatal("1859 must sort before 18516")
	}
	if comparePortValues("18516", "1859") <= 0 {
		t.Fatal("18516 must sort after 1859")
	}
	if comparePortValues("18515", "18515") != 0 {
		t.Fatal("equal ports must compare equal")
	}
	if comparePortValues("auto", "auto") != 0 {
		t.Fatal("non-numeric labels must fall back to string comparison")
	}
}
