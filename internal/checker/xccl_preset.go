package checker

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"envinit/internal/spec"
)

// xcclPreset selects the XCCL parameter set. It follows xre.card_model so the
// bundle keeps a single source of truth for the card model.
type xcclPreset string

const (
	xcclPresetP800 xcclPreset = spec.CardModelP800
	xcclPresetP900 xcclPreset = spec.CardModelP900
)

func xcclPresetForBundle(bundle spec.Bundle) (xcclPreset, error) {
	model, err := spec.NormalizeCardModel(bundle.XRE.CardModel)
	if err != nil {
		return "", fmt.Errorf("resolve XCCL preset: %w", err)
	}
	return xcclPreset(model), nil
}

// xcclCase is a single mpirun invocation. Ranks 0 means "every discovered XPU".
type xcclCase struct {
	Operator string
	Ranks    int
	DataType string
}

func (c xcclCase) label() string {
	dataType := c.DataType
	if dataType == "" {
		dataType = "default"
	}
	return fmt.Sprintf("%s np=%d dtype=%s", c.Operator, c.Ranks, dataType)
}

// xcclP900Operators lists the collectives the P900 matrix can run. They map to
// the -O values accepted by systest/xccl_perf.
var xcclP900Operators = []string{"all_gather", "all_reduce", "all_to_all", "broadcast", "reduce", "reduce_scatter", "sendrecv"}

func xcclP900OperatorList(cfg spec.CheckXCCLConfig) ([]string, error) {
	raw := strings.TrimSpace(cfg.Operators)
	if raw == "" {
		return []string{"all_to_all"}, nil
	}
	if strings.EqualFold(raw, "all") {
		return append([]string(nil), xcclP900Operators...), nil
	}
	var operators []string
	seen := map[string]bool{}
	for _, item := range strings.Split(raw, ",") {
		name := strings.ToLower(strings.TrimSpace(item))
		if name == "" {
			continue
		}
		if _, ok := xcclCollectiveName(name); !ok {
			return nil, fmt.Errorf("bundle check.xccl.operators %q contains unsupported operator %q; use all or a comma-separated list of %s", cfg.Operators, item, strings.Join(xcclP900Operators, ", "))
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		operators = append(operators, name)
	}
	if len(operators) == 0 {
		return nil, errors.New("bundle check.xccl.operators must not be empty")
	}
	return operators, nil
}

func xcclP900RanksList(cfg spec.CheckXCCLConfig) ([]int, error) {
	raw := strings.TrimSpace(cfg.RanksList)
	if raw == "" {
		return nil, nil
	}
	var ranks []int
	seen := map[int]bool{}
	for _, item := range strings.Split(raw, ",") {
		text := strings.TrimSpace(item)
		if text == "" {
			continue
		}
		value, err := strconv.Atoi(text)
		if err != nil || value <= 0 {
			return nil, fmt.Errorf("bundle check.xccl.ranks_list %q must be a comma-separated list of positive integers", cfg.RanksList)
		}
		if seen[value] {
			continue
		}
		seen[value] = true
		ranks = append(ranks, value)
	}
	if len(ranks) == 0 {
		return nil, errors.New("bundle check.xccl.ranks_list must not be empty")
	}
	return ranks, nil
}

// xcclManagedEnvironment lists the variables envinit resolves per host or per
// run for both presets: topology discovery and runtime paths. They stay out of
// the bundle so a stale value can never override what the machine reports.
var xcclManagedEnvironment = []string{
	"PATH", "LD_LIBRARY_PATH", "XPU_HOME",
	"XPU_VISIBLE_DEVICES", "CUDA_VISIBLE_DEVICES",
	"BKCL_RDMA_NICS", "BKCL_FORCE_RDMA_NICS_ORDER", "BKCL_SOCKET_IFNAME",
	"MPIR_CVAR_CH3_INTERFACE_HOSTNAME", "MPICH_INTERFACE_HOSTNAME",
	"BCCL_UNIX_SOCKET_PATH", "BCCL_ERROR_FILE",
}

// xcclP900ManagedEnvironment adds the P900-only variables that are detected per
// host: the BMC FRU switch width and the mirrored sockets interface.
var xcclP900ManagedEnvironment = []string{"BKCL_SWITCH_10BIT", "FI_SOCKETS_IFACE"}

// xcclP900RequiredEnvironment lists the constant switch-fabric tuning the P900
// scripts always export. The P900 preset does not inject them: they have to be
// visible in check.xccl.environment so operators can see exactly what a run
// exports, and a bundle that omits one fails instead of silently running with a
// different fabric configuration.
var xcclP900RequiredEnvironment = []string{
	"BKCL_SWITCH_TOPO", "BKCL_TREE_THRESHOLD",
	"BKCL_MNXLINK", "BKCL_SWITCH_ONLY",
}

func xcclP900MissingEnvironment(cfg spec.CheckXCCLConfig) []string {
	var missing []string
	for _, key := range xcclP900RequiredEnvironment {
		if strings.TrimSpace(cfg.Environment[key]) == "" {
			missing = append(missing, key)
		}
	}
	return missing
}

// xcclP900EnvironmentValue reports the bundle value for a key the P900 preset
// also derives from a dedicated field. The environment wins so the exported
// value is always the one operators can read in the bundle.
func xcclP900EnvironmentValue(cfg spec.CheckXCCLConfig, key string) (string, bool) {
	value, ok := cfg.Environment[key]
	if !ok || strings.TrimSpace(value) == "" {
		return "", false
	}
	return value, true
}

func xcclP900UseSwitch(cfg spec.CheckXCCLConfig) (string, error) {
	raw := strings.TrimSpace(cfg.UseSwitch)
	if raw == "" {
		return "0,1,2,3", nil
	}
	var switches []string
	for _, item := range strings.Split(raw, ",") {
		text := strings.TrimSpace(item)
		if text == "" {
			continue
		}
		value, err := strconv.Atoi(text)
		if err != nil || value < 0 {
			return "", fmt.Errorf("bundle check.xccl.use_switch %q must be a comma-separated list of switch indexes", cfg.UseSwitch)
		}
		switches = append(switches, strconv.Itoa(value))
	}
	if len(switches) == 0 {
		return "", errors.New("bundle check.xccl.use_switch must not be empty")
	}
	return strings.Join(switches, ","), nil
}

// xcclP900DataTypes returns one entry per requested data type. An empty
// configuration yields a single entry that omits -d, matching the scripts.
func xcclP900DataTypes(cfg spec.CheckXCCLConfig) []string {
	raw := strings.TrimSpace(cfg.DataType)
	if raw == "" {
		return []string{""}
	}
	var dataTypes []string
	seen := map[string]bool{}
	for _, item := range strings.Split(raw, ",") {
		text := strings.TrimSpace(item)
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		dataTypes = append(dataTypes, text)
	}
	if len(dataTypes) == 0 {
		return []string{""}
	}
	return dataTypes
}

// xcclP900Cases expands operators x ranks x data types into one case per
// mpirun. Ranks 0 keeps the discovered XPU count.
func xcclP900Cases(cfg spec.CheckXCCLConfig) ([]xcclCase, error) {
	operators, err := xcclP900OperatorList(cfg)
	if err != nil {
		return nil, err
	}
	ranks, err := xcclP900RanksList(cfg)
	if err != nil {
		return nil, err
	}
	if len(ranks) == 0 {
		ranks = []int{0}
	}
	dataTypes := xcclP900DataTypes(cfg)
	cases := make([]xcclCase, 0, len(ranks)*len(operators)*len(dataTypes))
	for _, rank := range ranks {
		for _, operator := range operators {
			for _, dataType := range dataTypes {
				cases = append(cases, xcclCase{Operator: operator, Ranks: rank, DataType: dataType})
			}
		}
	}
	return cases, nil
}

// applyXCCLP900Preset pins the P900-only behavior and reports which P800 knobs
// stop applying. The P900 scripts always run a plain full-ring job without an
// automatic bandwidth verdict.
func applyXCCLP900Preset(opts Options, cfg spec.CheckXCCLConfig) spec.CheckXCCLConfig {
	fmt.Fprintln(opts.Output, "INFO xccl preset: P900 (xre.card_model=P900); evaluation_mode=disabled; layout/split_step/split_operation/machine_class/ranks/test are not used by this preset")
	cfg.Layout = "full_ring"
	cfg.EvaluationMode = "disabled"
	cfg.MachineClass = ""
	cfg.Ranks = 0
	return cfg
}

// xcclP900FRUCommand keeps stderr in the captured output so a missing or broken
// ipmitool can be reported verbatim.
const xcclP900FRUCommand = `out=$(ipmitool fru print 0 2>&1); status=$?; printf '%s\n' "$out"; exit $status`

func parseFRUProductName(output string) string {
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if !strings.HasPrefix(strings.ToLower(line), "product name") {
			continue
		}
		_, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if name := strings.TrimSpace(value); name != "" {
			return name
		}
	}
	return ""
}

// xcclP900XL32ProductPrefixes identify the XL32 machines, which need
// BKCL_SWITCH_10BIT=0. Everything else is treated as XL256.
var xcclP900XL32ProductPrefixes = []string{"TC20H3C", "TCMAGINFR", "TCINSPUR", "TCZTE"}

func xcclP900Switch10Bit(productName string) string {
	upper := strings.ToUpper(productName)
	for _, prefix := range xcclP900XL32ProductPrefixes {
		if strings.HasPrefix(upper, prefix) {
			return "0"
		}
	}
	return "1"
}

// resolveP900Switch10Bit reads the BMC FRU product name on every participating
// host. ipmitool is mandatory: a missing or failing tool fails the check with
// its own stderr instead of silently assuming XL256.
func resolveP900Switch10Bit(opts Options, plans []xcclTargetPlan) (map[string]string, error) {
	values := make(map[string]string, len(plans))
	products := make(map[string]string, len(plans))
	for _, plan := range plans {
		output, err := runDiscoveryCommand(opts, plan.Target, xcclP900FRUCommand)
		if err != nil {
			return nil, fmt.Errorf("P900 switch width detection on %s requires a working ipmitool (ipmitool fru print 0): %w\n%s", plan.Target.Name, err, strings.TrimSpace(output))
		}
		product := parseFRUProductName(output)
		if product == "" {
			return nil, fmt.Errorf("P900 switch width detection on %s: ipmitool fru print 0 returned no Product Name:\n%s", plan.Target.Name, strings.TrimSpace(output))
		}
		products[plan.Target.Name] = product
		values[plan.Target.Name] = xcclP900Switch10Bit(product)
		fmt.Fprintf(opts.Output, "INFO xccl p900 switch width: %s product_name=%s BKCL_SWITCH_10BIT=%s\n", plan.Target.Name, product, values[plan.Target.Name])
	}
	return values, nil
}

// confirmP900SwitchWidth reports hosts that disagree and requires an operator
// decision before continuing with mixed switch widths.
func confirmP900SwitchWidth(opts Options, values map[string]string) error {
	distinct := map[string]bool{}
	for _, value := range values {
		distinct[value] = true
	}
	if len(distinct) <= 1 {
		return nil
	}
	hosts := make([]string, 0, len(values))
	for host := range values {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	for _, host := range hosts {
		fmt.Fprintf(opts.Output, "WARN xccl p900 switch width: %s BKCL_SWITCH_10BIT=%s\n", host, values[host])
	}
	fmt.Fprintln(opts.Output, "WARN xccl p900 switch width: participating hosts report different switch widths; mixed XL32/XL256 fabrics are expected to fail")
	if opts.AssumeYes {
		fmt.Fprintln(opts.Output, "INFO xccl p900 switch width: continuing because --yes was given")
		return nil
	}
	if opts.checkTUI != nil || !terminalFile(os.Stdin) || !terminalFile(os.Stdout) {
		return errors.New("P900 switch width differs across hosts; review the warnings above and rerun with --yes to continue")
	}
	fmt.Fprint(opts.Output, "Continue with mixed switch widths? [y/N]: ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return fmt.Errorf("read P900 switch width confirmation: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	default:
		return errors.New("P900 switch width confirmation was declined")
	}
}
