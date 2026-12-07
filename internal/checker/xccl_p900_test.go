package checker

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"envinit/internal/spec"
)

func p900Config(t *testing.T) spec.CheckXCCLConfig {
	t.Helper()
	dir := t.TempDir()
	mpichArchive := filepath.Join(dir, "mpich.tar.gz")
	xcclArchive := filepath.Join(dir, "xccl.tar.gz")
	for _, path := range []string{mpichArchive, xcclArchive} {
		if err := os.WriteFile(path, []byte("test"), 0o600); err != nil {
			t.Fatalf("write artifact: %v", err)
		}
	}
	return spec.CheckXCCLConfig{
		Enabled:      true,
		MPICHArchive: mpichArchive,
		XCCLArchive:  xcclArchive,
		WorkRoot:     "/tmp/envinit-xccl-check",
		XPUHome:      "/usr/local/xpu",
		MinBytes:     "1m",
		MaxBytes:     "512m",
		StepFactor:   2,
		Iterations:   20,
		Timeout:      600,
		Environment: map[string]string{
			"BKCL_SWITCH_TOPO":    "1",
			"BKCL_TREE_THRESHOLD": "0",
			"BKCL_MNXLINK":        "1",
			"BKCL_SWITCH_ONLY":    "1",
			"BKCL_USE_SWITCH":     "0,1,2,3",
			"BKCL_TIMEOUT":        "600",
		},
	}
}

func TestXCCLPresetFollowsCardModel(t *testing.T) {
	if _, err := xcclPresetForBundle(spec.Bundle{}); err == nil || !strings.Contains(err.Error(), "card_model") {
		t.Fatalf("missing card model must fail instead of guessing a preset: %v", err)
	}
	if _, err := xcclPresetForBundle(spec.Bundle{XRE: spec.XREConfig{CardModel: "p900"}}); err != nil {
		t.Fatalf("card model should be case-insensitive: %v", err)
	}
	preset, err := xcclPresetForBundle(spec.Bundle{XRE: spec.XREConfig{CardModel: "P800"}})
	if err != nil || preset != xcclPresetP800 {
		t.Fatalf("P800 preset = %q, %v", preset, err)
	}
}

func TestP900DoesNotReadTheP800PCIeSwitchField(t *testing.T) {
	cfg := p900Config(t)
	cfg.P800PCIeSwitch = true
	if err := validateXCCLConfigForPreset(cfg, xcclPresetP900); err != nil {
		t.Fatalf("P900 must accept the field and simply ignore it: %v", err)
	}
	plan := xcclTargetPlan{XPUCount: 8}
	env := xcclManagedRankEnvironmentForPreset(cfg, plan, "/tmp/run", false, xcclPresetP900)
	// P900 is switch-only by definition and writes the variable itself.
	if env["BKCL_SWITCH_TOPO"] != "1" {
		t.Fatalf("P900 switch topology must come from the bundle environment: %v", env)
	}
}

func TestP900RejectsBundleManagedSwitchVariables(t *testing.T) {
	cfg := p900Config(t)
	cfg.Environment["BKCL_SWITCH_10BIT"] = "1"
	if err := validateXCCLConfigForPreset(cfg, xcclPresetP900); err == nil || !strings.Contains(err.Error(), "BKCL_SWITCH_10BIT") {
		t.Fatalf("bundle must not pin the FRU-detected BKCL_SWITCH_10BIT on P900: %v", err)
	}
	cfg = p900Config(t)
	cfg.Environment["FI_SOCKETS_IFACE"] = "eth0"
	if err := validateXCCLConfigForPreset(cfg, xcclPresetP900); err == nil || !strings.Contains(err.Error(), "FI_SOCKETS_IFACE") {
		t.Fatalf("bundle must not pin the mirrored FI_SOCKETS_IFACE on P900: %v", err)
	}
	cfg = p900Config(t)
	cfg.Environment["BKCL_SOCKET_IFNAME"] = "eth0"
	if err := validateXCCLConfigForPreset(cfg, xcclPresetP900); err == nil || !strings.Contains(err.Error(), "BKCL_SOCKET_IFNAME") {
		t.Fatalf("bundle must not pin the discovered BKCL_SOCKET_IFNAME on P900: %v", err)
	}
}

func TestP900RequiresSwitchFabricEnvironment(t *testing.T) {
	cfg := p900Config(t)
	delete(cfg.Environment, "BKCL_SWITCH_TOPO")
	delete(cfg.Environment, "BKCL_MNXLINK")
	err := validateXCCLConfigForPreset(cfg, xcclPresetP900)
	if err == nil || !strings.Contains(err.Error(), "BKCL_SWITCH_TOPO") || !strings.Contains(err.Error(), "BKCL_MNXLINK") {
		t.Fatalf("P900 must fail when the switch-fabric tuning is not visible in the bundle: %v", err)
	}
	// P800 has no such requirement.
	cfg.Environment = map[string]string{"BKCL_TREE_THRESHOLD": "0", "BKCL_SWITCH_ONLY": "1"}
	cfg.Test = "all_reduce"
	cfg.DataType = "fp16"
	if err := validateXCCLConfigForPreset(cfg, xcclPresetP800); err != nil {
		t.Fatalf("P800 must not require the P900 environment set: %v", err)
	}
}

func TestP900EnvironmentOwnsConstantTuning(t *testing.T) {
	cfg := p900Config(t)
	cfg.UseSwitch = "0"
	cfg.Timeout = 120
	plan := xcclTargetPlan{XPUCount: 8, RDMANICOrder: []string{"ens11np0"}, Switch10Bit: "0", FISocketsIface: "bond0"}
	env := xcclManagedRankEnvironmentForPreset(cfg, plan, "/tmp/run", true, xcclPresetP900)
	for key, want := range map[string]string{
		// Written in the bundle, so the bundle value is what gets exported.
		"BKCL_USE_SWITCH":     "0,1,2,3",
		"BKCL_TIMEOUT":        "600",
		"BKCL_SWITCH_TOPO":    "1",
		"BKCL_TREE_THRESHOLD": "0",
		// Multi-host defaults from the program.
		"BKCL_RDMA_VERBS":   "1",
		"BKCL_ENABLE_XDR":   "1",
		"BKCL_USE_XDR_COPY": "1",
		// Still resolved per host.
		"BKCL_SWITCH_10BIT": "0",
		"FI_SOCKETS_IFACE":  "bond0",
	} {
		if env[key] != want {
			t.Fatalf("env[%s] = %q, want %q", key, env[key], want)
		}
	}
}

func TestScopeDecidesVerbsAndXDR(t *testing.T) {
	cfg := p900Config(t)
	plan := xcclTargetPlan{XPUCount: 8}
	single := xcclManagedRankEnvironmentForPreset(cfg, plan, "/tmp/run", false, xcclPresetP900)
	for _, key := range []string{"BKCL_RDMA_VERBS", "BKCL_ENABLE_XDR", "BKCL_USE_XDR_COPY"} {
		if _, ok := single[key]; ok {
			t.Fatalf("single-host run must not export %s: %v", key, single)
		}
	}
	multi := xcclManagedRankEnvironmentForPreset(cfg, plan, "/tmp/run", true, xcclPresetP900)
	for _, key := range []string{"BKCL_RDMA_VERBS", "BKCL_ENABLE_XDR", "BKCL_USE_XDR_COPY"} {
		if multi[key] != "1" {
			t.Fatalf("multi-host run must export %s=1: %v", key, multi)
		}
	}
	// The bundle environment still wins over the scope default.
	cfg.Environment["BKCL_ENABLE_XDR"] = "0"
	multi = xcclManagedRankEnvironmentForPreset(cfg, plan, "/tmp/run", true, xcclPresetP900)
	if multi["BKCL_ENABLE_XDR"] != "0" {
		t.Fatalf("bundle environment must win over the scope default: %v", multi)
	}
}

func TestP800PCIeSwitchAddsSwitchTopology(t *testing.T) {
	cfg := spec.CheckXCCLConfig{Timeout: 120, Environment: map[string]string{}}
	plan := xcclTargetPlan{XPUCount: 8}
	env := xcclManagedRankEnvironmentForPreset(cfg, plan, "/tmp/run", true, xcclPresetP800)
	if _, ok := env["BKCL_SWITCH_TOPO"]; ok {
		t.Fatalf("a plain P800 machine must not export BKCL_SWITCH_TOPO: %v", env)
	}
	cfg.P800PCIeSwitch = true
	env = xcclManagedRankEnvironmentForPreset(cfg, plan, "/tmp/run", true, xcclPresetP800)
	if env["BKCL_SWITCH_TOPO"] != "1" {
		t.Fatalf("p800_pcie_switch must export BKCL_SWITCH_TOPO=1: %v", env)
	}
	single := xcclManagedRankEnvironmentForPreset(cfg, plan, "/tmp/run", false, xcclPresetP800)
	if single["BKCL_SWITCH_TOPO"] != "1" || single["BKCL_TREE_THRESHOLD"] != "0" {
		t.Fatalf("single-host PCIe switch machine must disable the tree: %v", single)
	}
}

func TestP900FallsBackToFieldsWithoutEnvironment(t *testing.T) {
	cfg := p900Config(t)
	delete(cfg.Environment, "BKCL_USE_SWITCH")
	delete(cfg.Environment, "BKCL_TIMEOUT")
	cfg.UseSwitch = "0,2"
	cfg.Timeout = 300
	plan := xcclTargetPlan{XPUCount: 8}
	env := xcclManagedRankEnvironmentForPreset(cfg, plan, "/tmp/run", true, xcclPresetP900)
	if env["BKCL_USE_SWITCH"] != "0,2" || env["BKCL_TIMEOUT"] != "300" {
		t.Fatalf("field fallback changed: %v", env)
	}
}

func TestP900CaseMatrix(t *testing.T) {
	cfg := p900Config(t)
	cases, err := xcclP900Cases(cfg)
	if err != nil {
		t.Fatalf("default cases: %v", err)
	}
	if len(cases) != 1 || cases[0].Operator != "all_to_all" || cases[0].Ranks != 0 || cases[0].DataType != "" {
		t.Fatalf("unexpected default case set: %+v", cases)
	}

	cfg.Operators = "all"
	cfg.RanksList = "4,8"
	cfg.DataType = "bf16"
	cases, err = xcclP900Cases(cfg)
	if err != nil {
		t.Fatalf("matrix cases: %v", err)
	}
	if len(cases) != 2*len(xcclP900Operators) {
		t.Fatalf("expected ranks x operators cases, got %d", len(cases))
	}
	if cases[0].Ranks != 4 || cases[len(cases)-1].Ranks != 8 {
		t.Fatalf("ranks_list ordering changed: %+v", cases)
	}

	cfg.Operators = "all_reduce,not_an_operator"
	if _, err := xcclP900Cases(cfg); err == nil {
		t.Fatal("unsupported operator must fail")
	}
	cfg.Operators = "all_to_all"
	cfg.RanksList = "0"
	if _, err := xcclP900Cases(cfg); err == nil {
		t.Fatal("non-positive ranks_list entry must fail")
	}
}

func TestP900MPIRunArgsOmitEmptyDataType(t *testing.T) {
	cfg := p900Config(t)
	args := strings.Join(xcclMPIRunArgsForCase(cfg, xcclCase{Operator: "all_to_all", Ranks: 8}, "/tmp/run", 8, true), " ")
	if strings.Contains(args, " -d ") {
		t.Fatalf("empty data type must omit -d:\n%s", args)
	}
	if !strings.Contains(args, "-O alltoall") || !strings.Contains(args, "-b 1m -e 512m -f 2") {
		t.Fatalf("unexpected P900 mpirun args:\n%s", args)
	}
	args = strings.Join(xcclMPIRunArgsForCase(cfg, xcclCase{Operator: "all_to_all", Ranks: 8, DataType: "bf16"}, "/tmp/run", 8, true), " ")
	if !strings.Contains(args, "-d bf16") {
		t.Fatalf("explicit data type must be passed:\n%s", args)
	}
}

func TestP900RankEnvironmentDropsP800Defaults(t *testing.T) {
	cfg := p900Config(t)
	plan := xcclTargetPlan{
		XPUCount:        8,
		RDMANICOrder:    []string{"ens11np0"},
		SocketInterface: "bond0",
		MPIInterfaceIP:  "10.0.0.1",
		Switch10Bit:     "0",
		FISocketsIface:  "bond0",
	}
	env := xcclManagedRankEnvironmentForPreset(cfg, plan, "/tmp/run", true, xcclPresetP900)
	for key, want := range map[string]string{
		"BKCL_SWITCH_10BIT":  "0",
		"BKCL_USE_SWITCH":    "0,1,2,3",
		"FI_SOCKETS_IFACE":   "bond0",
		"BKCL_SOCKET_IFNAME": "bond0",
		"BKCL_SWITCH_TOPO":   "1",
		"BKCL_RDMA_VERBS":    "1",
		"BKCL_MNXLINK":       "1",
		"BKCL_SWITCH_ONLY":   "1",
	} {
		if env[key] != want {
			t.Fatalf("env[%s] = %q, want %q", key, env[key], want)
		}
	}
	for _, key := range []string{"BKCL_FLAT_RING", "BKCL_USE_AR", "BKCL_XLINK_C2C", "XPU_ZEBU_MODE"} {
		if _, ok := env[key]; ok {
			t.Fatalf("P900 preset must not inherit the P800 multi-host default %s", key)
		}
	}
	p800Env := xcclManagedRankEnvironment(cfg, plan, "/tmp/run", true)
	if p800Env["BKCL_FLAT_RING"] != "1" {
		t.Fatal("P800 multi-host defaults must stay unchanged")
	}
	if _, ok := p800Env["BKCL_SWITCH_10BIT"]; ok {
		t.Fatal("P800 must not export BKCL_SWITCH_10BIT")
	}
}

func TestP900SwitchWidthFromFRU(t *testing.T) {
	if got := parseFRUProductName(" Product Name        : TC20H3C1234\n"); got != "TC20H3C1234" {
		t.Fatalf("parsed product name = %q", got)
	}
	for _, name := range []string{"TC20H3C1", "TCMAGINFR2", "TCINSPUR3", "TCZTE4"} {
		if got := xcclP900Switch10Bit(name); got != "0" {
			t.Fatalf("%s should map to XL32 (0), got %s", name, got)
		}
	}
	if got := xcclP900Switch10Bit("TCOTHER"); got != "1" {
		t.Fatalf("unknown product should map to XL256 (1), got %s", got)
	}
}

func TestResolveP900Switch10BitFailsWithoutIPMITool(t *testing.T) {
	plans := []xcclTargetPlan{{Target: Target{Name: "node-a"}}}
	opts := Options{Output: &bytes.Buffer{}, CommandRunner: func(spec.CheckConfig, Target, string) (string, error) {
		return "ipmitool: command not found", fmt.Errorf("exit status 127")
	}}
	if _, err := resolveP900Switch10Bit(opts, plans); err == nil || !strings.Contains(err.Error(), "ipmitool") {
		t.Fatalf("a missing ipmitool must fail with its own stderr: %v", err)
	}
	opts.CommandRunner = func(spec.CheckConfig, Target, string) (string, error) {
		return "FRU Device Description : Builtin FRU Device\n", nil
	}
	if _, err := resolveP900Switch10Bit(opts, plans); err == nil || !strings.Contains(err.Error(), "Product Name") {
		t.Fatalf("a FRU without a product name must fail: %v", err)
	}
}

func TestConfirmP900SwitchWidthNeedsOperator(t *testing.T) {
	mixed := map[string]string{"node-a": "0", "node-b": "1"}
	output := &bytes.Buffer{}
	err := confirmP900SwitchWidth(Options{Output: output}, mixed)
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("mixed switch widths must require an operator decision: %v", err)
	}
	if !strings.Contains(output.String(), "node-a BKCL_SWITCH_10BIT=0") || !strings.Contains(output.String(), "node-b BKCL_SWITCH_10BIT=1") {
		t.Fatalf("mixed widths must list every host:\n%s", output.String())
	}
	if err := confirmP900SwitchWidth(Options{Output: &bytes.Buffer{}, AssumeYes: true}, mixed); err != nil {
		t.Fatalf("--yes must accept mixed widths: %v", err)
	}
	if err := confirmP900SwitchWidth(Options{Output: &bytes.Buffer{}}, map[string]string{"node-a": "1", "node-b": "1"}); err != nil {
		t.Fatalf("uniform widths must not prompt: %v", err)
	}
}

func TestP900DryRunRunsEveryCase(t *testing.T) {
	cfg := p900Config(t)
	cfg.Operators = "all_to_all,all_reduce"
	cfg.RanksList = "8,64"
	bundle := spec.Bundle{XRE: spec.XREConfig{CardModel: "P900"}, Check: spec.CheckConfig{XCCL: cfg}}
	bundle.ApplyDefaults()
	var output bytes.Buffer
	err := Run(Options{
		Bundle: bundle,
		Records: []spec.MachineRecord{
			{HostID: "node-a", MgmtIP: "10.0.0.1", RDMA: []spec.RDMARecord{{Name: "ens11np0", IP: "10.1.0.1"}, {Name: "ens13np0", IP: "10.2.0.1"}, {Name: "ens15np0", IP: "10.3.0.1"}, {Name: "ens17np0", IP: "10.4.0.1"}}},
			{HostID: "node-b", MgmtIP: "10.0.0.2", RDMA: []spec.RDMARecord{{Name: "ens11np0", IP: "10.1.0.2"}, {Name: "ens13np0", IP: "10.2.0.2"}, {Name: "ens15np0", IP: "10.3.0.2"}, {Name: "ens17np0", IP: "10.4.0.2"}}},
		},
		Hosts:   []string{"node-a,node-b"},
		RunXCCL: true,
		DryRun:  true,
		Output:  &output,
		CommandRunner: func(_ spec.CheckConfig, target Target, command string) (string, error) {
			switch {
			case strings.Contains(command, "ipmitool fru print 0"):
				return " Product Name        : TC20H3C0001\n", nil
			case command == "xpu-smi topo -m":
				return sampleXPUTopology, nil
			case strings.Contains(command, "/sys/class/net/"):
				for idx, iface := range []string{"ens11np0", "ens13np0", "ens15np0", "ens17np0"} {
					if strings.Contains(command, iface) {
						return fmt.Sprintf("mlx5_%d\n", idx+1), nil
					}
				}
			case strings.Contains(command, "ip -o -4 addr show"):
				if target.Name == "node-a" {
					return "2: bond0 inet 10.0.0.1/24 scope global bond0\n3: ens11np0 inet 10.1.0.1/24 scope global ens11np0\n", nil
				}
				return "2: bond0 inet 10.0.0.2/24 scope global bond0\n3: ens11np0 inet 10.1.0.2/24 scope global ens11np0\n", nil
			}
			return "", fmt.Errorf("unexpected command for %s: %s", target.Name, command)
		},
	})
	if err != nil {
		t.Fatalf("P900 dry-run: %v\n%s", err, output.String())
	}
	got := output.String()
	for _, want := range []string{
		"INFO xccl preset: P900",
		"INFO xccl p900 switch width: node-a product_name=TC20H3C0001 BKCL_SWITCH_10BIT=0",
		"INFO xccl p900 cases: 4",
		"dry-run xccl p900 case 1/4 coordinator=node-a ranks=8",
		"skipped, ranks exceed 16 discovered XPUs",
		"BKCL_SWITCH_10BIT='0'",
		"FI_SOCKETS_IFACE='bond0'",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in P900 dry-run output:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"machine class", "full-ring machine class", "export BKCL_FLAT_RING"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("did not expect %q in P900 dry-run output:\n%s", unwanted, got)
		}
	}
}
