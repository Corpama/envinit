package bundle

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// p800GoldenXCCL is the P800 XCCL parameter set. The P900 preset is a separate
// parameter set, so any change here is a deliberate P800 change and has to be
// made in this golden value as well.
const p800GoldenXCCL = `{
  "enabled": true,
  "mpich_archive": "data/misc/mpich-5.0.1-%s-x86_64.tar.gz",
  "xccl_archive": "data/misc/xccl_Linux_x86_64-3.2.2.0.tar.gz",
  "work_root": "/tmp/envinit-xccl-check",
  "xpu_home": "/usr/local/xpu",
  "test": "all_reduce",
  "min_bytes": "1m",
  "max_bytes": "2g",
  "step_factor": 2,
  "warmup_iterations": 0,
  "iterations": 20,
  "data_type": "fp16",
  "timeout": 120,
  "layout": "full_ring",
  "xpu_ordering": "auto",
  "machine_class": "",
  "ranks": 0,
  "split_step": 8,
  "split_operation": 0,
  "evaluation_mode": "auto",
  "validate_topology": true,
  "p800_pcie_switch": false,
  "socket_interface": "",
  "mpi_interface": "",
  "min_bus_bandwidth_gbs": 0,
  "environment": {
    "BKCL_USE_AR": "1",
    "BKCL_RING_OPT": "1",
    "BKCL_DEBUG": "0",
    "BKCL_PERF_DEBUG": "0",
    "BKCL_MPIRUN_PRINT_MISMATCH": "0",
    "BKCL_RDMA_PROXY_DISABLE": "1",
    "BKCL_RING_BUFFER_SIZE": "2097152",
    "XPU_ZEBU_MODE": "1",
    "BKCL_XLINK_D2D": "0",
    "BKCL_XLINK_C2C": "1",
    "BKCL_XLINK_ETH": "0",
    "BKCL_TREE_THRESHOLD": "1",
    "BKCL_RING_BUFFER_GM": "1",
    "BKCL_FLAT_RING": "1",
    "BKCL_USE_RDMA": "1",
    "BKCL_FORCE_L3_RDMA": "0",
    "BCCL_TRACE_HANG_ENABLE": "1"
  }
}`

func TestP800SampleBundlesKeepTheirXCCLParameters(t *testing.T) {
	cases := []struct {
		path  string
		mpich string
		xre   string
		fw    string
		ofed  string
	}{
		{
			path:  "../../examples/bundle.ubuntu22.sample.json",
			mpich: "ubuntu22.04",
			xre:   "data/xpu_driver/xre-Linux-x86_64-5.19.0.0.run",
			fw:    "data/xpu_firmware/p800/update_fw_p800_2.15_1.48.tar.gz",
			ofed:  "data/hca/mellanox/MLNX_OFED_LINUX-24.01-0.3.3.1-ubuntu22.04-x86_64.tgz",
		},
		{
			path:  "../../examples/bundle.kylin10sp3.sample.json",
			mpich: "kylin10sp3",
			xre:   "data/xpu_driver/xre-Linux-x86_64-5.19.0.0.run",
			fw:    "data/xpu_firmware/p800/update_fw_p800_2.15_1.48.tar.gz",
			ofed:  "data/hca/mellanox/MLNX_OFED_LINUX-24.01-0.3.3.1-kylin10sp3-x86_64.tar",
		},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			raw := readExampleBundleJSON(t, tc.path)
			assertJSONEqual(t, raw["xre"], map[string]any{"card_model": "P800"})
			artifacts, ok := raw["artifacts"].(map[string]any)
			if !ok {
				t.Fatal("sample must contain artifacts")
			}
			for key, want := range map[string]string{"xre_installer": tc.xre, "firmware_archive": tc.fw, "ofed_archive": tc.ofed} {
				if artifacts[key] != want {
					t.Fatalf("artifacts.%s = %v, want %q", key, artifacts[key], want)
				}
			}
			check, ok := raw["check"].(map[string]any)
			if !ok {
				t.Fatal("sample must contain check")
			}
			var want any
			if err := json.Unmarshal([]byte(strings.Replace(p800GoldenXCCL, "%s", tc.mpich, 1)), &want); err != nil {
				t.Fatalf("parse golden XCCL: %v", err)
			}
			assertJSONEqual(t, check["xccl"], want)
		})
	}
}

func TestP900BundlesAreSelfContained(t *testing.T) {
	profiles := readProfilesJSON(t)
	for _, profile := range profiles {
		if profile.Model != "P900" {
			continue
		}
		t.Run(profile.ID, func(t *testing.T) {
			// Every P900 profile ships one complete template. Overlay files hid
			// the real bundle contents and let a kylin10sp3 edit leak into
			// another platform, so they are no longer allowed.
			if len(profile.Templates) != 1 {
				t.Fatalf("P900 profile %s must use exactly one complete template, got %v", profile.ID, profile.Templates)
			}
			template := profile.Templates[0]
			if !strings.Contains(template, "p900") {
				t.Fatalf("P900 profile %s must not merge a P800 template: %s", profile.ID, template)
			}
			merged := readExampleBundleJSON(t, filepath.Join("../..", template))
			assertJSONEqual(t, merged["xre"], map[string]any{"card_model": "P900"})
			artifacts, _ := merged["artifacts"].(map[string]any)
			for key, want := range map[string]string{
				"xre_installer":    "data/xpu_driver/xre-Linux-x86_64-5.50.0.0.run",
				"firmware_archive": "data/xpu_firmware/p900/update_fw_p900_2.45_1.97.tar.gz",
			} {
				if artifacts[key] != want {
					t.Fatalf("artifacts.%s = %v, want %q", key, artifacts[key], want)
				}
			}
			// Kylin V11 installs DOCA from its own offline repository instead of
			// the MLNX_OFED tarball the other platforms use.
			ofed, _ := artifacts["ofed_archive"].(string)
			if profile.ID == "kylin11-x86_64-p900" {
				if ofed != "data/hca/mellanox/doca-host-3.6.0-070000_26.10_kylin11.x86_64.rpm" {
					t.Fatalf("Kylin V11 artifacts.ofed_archive = %v, want the DOCA offline package", artifacts["ofed_archive"])
				}
			} else if !strings.HasPrefix(ofed, "data/hca/mellanox/MLNX_OFED_LINUX-") {
				t.Fatalf("artifacts.ofed_archive = %v, want an MLNX_OFED archive", artifacts["ofed_archive"])
			}
			check, _ := merged["check"].(map[string]any)
			xccl, ok := check["xccl"].(map[string]any)
			if !ok {
				t.Fatal("P900 bundle must contain check.xccl")
			}
			if xccl["xccl_archive"] != "data/misc/xccl_Linux_x86_64_3.2.11.1.tar.gz" {
				t.Fatalf("unexpected XCCL archive: %v", xccl["xccl_archive"])
			}
			if xccl["evaluation_mode"] != "disabled" {
				t.Fatalf("P900 bundle must set evaluation_mode=disabled, got %v", xccl["evaluation_mode"])
			}
			if xccl["timeout"] != float64(600) {
				t.Fatalf("P900 bundle must set timeout=600, got %v", xccl["timeout"])
			}
			if xccl["data_type"] != "" {
				t.Fatalf("P900 bundle must leave data_type empty so -d is omitted, got %v", xccl["data_type"])
			}
			if xccl["operators"] != "all_to_all" {
				t.Fatalf("P900 bundle must default operators to all_to_all, got %v", xccl["operators"])
			}
			// P800-only keys must not survive into a P900 bundle.
			for _, key := range []string{"test", "layout", "machine_class", "split_step", "split_operation", "p800_pcie_switch"} {
				if _, ok := xccl[key]; ok {
					t.Fatalf("P900 bundle must not contain P800-only key check.xccl.%s", key)
				}
			}
			environment, _ := xccl["environment"].(map[string]any)
			// BKCL_RDMA_VERBS, BKCL_ENABLE_XDR and BKCL_USE_XDR_COPY are decided
			// by the execution scope, so they are not written here.
			assertJSONEqual(t, environment, map[string]any{
				"BKCL_SWITCH_TOPO":    "1",
				"BKCL_TREE_THRESHOLD": "0",
				"BKCL_MNXLINK":        "1",
				"BKCL_SWITCH_ONLY":    "1",
				"BKCL_USE_SWITCH":     "0,1,2,3",
				"BKCL_TIMEOUT":        "600",
			})
			if _, ok := xccl["use_switch"]; ok {
				t.Fatal("P900 bundle pins BKCL_USE_SWITCH in environment, so check.xccl.use_switch would be a second source")
			}
		})
	}
}

func TestProfileTemplatesSeparateCardModels(t *testing.T) {
	profiles := readProfilesJSON(t)
	if len(profiles) == 0 {
		t.Fatal("profiles.json must define profiles")
	}
	for _, profile := range profiles {
		if len(profile.Templates) == 0 {
			t.Fatalf("profile %s has no templates", profile.ID)
		}
		for _, template := range profile.Templates {
			if _, err := os.Stat(filepath.Join("../..", template)); err != nil {
				t.Fatalf("profile %s references a missing template %s: %v", profile.ID, template, err)
			}
			if profile.Model == "P800" && strings.Contains(template, "p900") {
				t.Fatalf("P800 profile %s must not use P900 template %s", profile.ID, template)
			}
		}
		if _, err := os.Stat("../../examples/bundle.p900.defaults.json"); err == nil {
			t.Fatal("examples/bundle.p900.defaults.json must be removed; P900 templates are self-contained")
		}
		if _, err := os.Stat("../../examples/bundle.kylin11.p900.overrides.json"); err == nil {
			t.Fatal("examples/bundle.kylin11.p900.overrides.json must be removed; Kylin V11 ships a complete template")
		}
	}
}

type profileDefinition struct {
	ID        string   `json:"id"`
	Model     string   `json:"model"`
	Templates []string `json:"templates"`
}

func readProfilesJSON(t *testing.T) []profileDefinition {
	t.Helper()
	data, err := os.ReadFile("../../profiles.json")
	if err != nil {
		t.Fatalf("read profiles.json: %v", err)
	}
	var raw struct {
		Profiles []profileDefinition `json:"profiles"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("parse profiles.json: %v", err)
	}
	return raw.Profiles
}

func assertJSONEqual(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", "  ")
		wantJSON, _ := json.MarshalIndent(want, "", "  ")
		t.Fatalf("unexpected JSON value:\n got: %s\nwant: %s", gotJSON, wantJSON)
	}
}
