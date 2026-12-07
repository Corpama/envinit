package spec

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestApplyTimeoutsPrefillsCompleteTable(t *testing.T) {
	b := Bundle{}
	b.ApplyDefaults()
	if b.ApplyTimeouts.DefaultSeconds != 360 {
		t.Fatalf("default_seconds = %d, want 360", b.ApplyTimeouts.DefaultSeconds)
	}
	want := map[string]int{
		"hostname": 60, "software": 360, "ofed": 0, "network": 360, "xre": 0, "xdr": 0,
		"firmware": 0, "container": 360, "mlxconfig": 360, "sysctl": 360,
		"kernel": 360, "post": 0, "udev": 360,
	}
	for stage, seconds := range want {
		if b.ApplyTimeouts.Stages[stage] != seconds {
			t.Fatalf("stage %q = %d, want %d", stage, b.ApplyTimeouts.Stages[stage], seconds)
		}
	}
}

func TestApplyTimeoutsValidateRejectsNegativeAndUnknown(t *testing.T) {
	neg := Bundle{ApplyTimeouts: ApplyTimeouts{DefaultSeconds: -1}}
	neg.ApplyDefaults()
	if err := neg.Validate(); err == nil {
		t.Fatal("negative default_seconds should fail validation")
	}

	unknown := Bundle{ApplyTimeouts: ApplyTimeouts{Stages: map[string]int{"bogus": 10}}}
	unknown.ApplyDefaults()
	if err := unknown.Validate(); err == nil {
		t.Fatal("unknown stage should fail validation")
	}

	negStage := Bundle{ApplyTimeouts: ApplyTimeouts{Stages: map[string]int{"ofed": -5}}}
	negStage.ApplyDefaults()
	if err := negStage.Validate(); err == nil {
		t.Fatal("negative stage timeout should fail validation")
	}
}

func TestApplyTimeoutsJSONSemantics(t *testing.T) {
	var explicitZero Bundle
	if err := json.Unmarshal([]byte(`{"apply_timeouts":{"default_seconds":0,"stages":{"ofed":"-","software":900}}}`), &explicitZero); err != nil {
		t.Fatal(err)
	}
	explicitZero.ApplyDefaults()
	if explicitZero.ApplyTimeouts.DefaultSeconds != 0 {
		t.Fatalf("an explicit default_seconds of 0 must mean no limit, got %d", explicitZero.ApplyTimeouts.DefaultSeconds)
	}
	if got := explicitZero.ApplyTimeouts.StageTimeout("ofed"); got != 0 {
		t.Fatalf("\"-\" must keep the built-in default (0 for ofed), got %s", got)
	}
	if got := explicitZero.ApplyTimeouts.StageTimeout("software"); got.Seconds() != 900 {
		t.Fatalf("explicit stage timeout lost: %s", got)
	}

	var absent Bundle
	if err := json.Unmarshal([]byte(`{}`), &absent); err != nil {
		t.Fatal(err)
	}
	absent.ApplyDefaults()
	if absent.ApplyTimeouts.DefaultSeconds != 360 {
		t.Fatalf("an absent default_seconds must use the built-in default, got %d", absent.ApplyTimeouts.DefaultSeconds)
	}

	for _, bad := range []string{
		`{"apply_timeouts":{"default_seconds":"none"}}`,
		`{"apply_timeouts":{"default_seconds":-1}}`,
		`{"apply_timeouts":{"default_seconds":86401}}`,
		`{"apply_timeouts":{"stages":{"software":86401}}}`,
		`{"apply_timeouts":{"bogus":1}}`,
	} {
		var b Bundle
		if err := json.Unmarshal([]byte(bad), &b); err == nil {
			t.Fatalf("expected %s to be rejected", bad)
		}
	}

	// A saved bundle must not freeze an absent default_seconds.
	encoded, err := json.Marshal(Bundle{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "default_seconds") {
		t.Fatalf("an unset default_seconds must not be serialized: %s", encoded)
	}
}
