package configure

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"envinit/internal/spec"
)

// MaterialOptions lists local delivery files, not packages for the machine
// running config. All returned paths use the target bundle's slash notation.
func MaterialOptions(project string, b spec.Bundle) (map[string][]string, error) {
	patterns := map[string][]string{
		"artifacts.xre_installer": {"data/xpu_driver/xre-*.run"},
		"artifacts.xdr_archive":   {"data/xpu_driver/xdr*.tar.gz"},
		"artifacts.ofed_archive":  {"data/hca/mellanox/MLNX_OFED*.tar", "data/hca/mellanox/MLNX_OFED*.tgz", "data/hca/mellanox/MLNX_OFED*.tar.gz"},
	}
	if b.Platform.PackageManager == "yum" {
		patterns["artifacts.ofed_archive"] = append(patterns["artifacts.ofed_archive"], "data/hca/mellanox/doca-host-*.rpm")
	}
	model := strings.ToLower(strings.TrimSpace(b.XRE.CardModel))
	if model == "p800" || model == "p900" {
		patterns["artifacts.firmware_archive"] = []string{"data/xpu_firmware/" + model + "/update_fw_" + model + "_*.tar.gz"}
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	options := make(map[string][]string)
	for field, globs := range patterns {
		for _, pattern := range globs {
			matches, err := fs.Glob(root.FS(), pattern)
			if err != nil {
				return nil, err
			}
			for _, match := range matches {
				info, err := root.Lstat(filepath.FromSlash(match))
				if err == nil && info.Mode().IsRegular() {
					options[field] = append(options[field], match)
				}
			}
		}
		sort.Strings(options[field])
	}
	return options, nil
}

// InspectMaterials checks only names and presence, never hashes large payloads.
func (t *Template) InspectMaterials(project string) error {
	paths := map[string]string{
		"offline_repo.material_path": t.Bundle.OfflineRepo.MaterialPath,
		"artifacts.ofed_archive":     t.Bundle.Artifacts.OFEDArchive,
		"artifacts.xre_installer":    t.Bundle.Artifacts.XREInstaller,
		"artifacts.xdr_archive":      t.Bundle.Artifacts.XDRArchive,
		"artifacts.firmware_archive": t.Bundle.Artifacts.FirmwareArchive,
	}
	for i, path := range t.Bundle.Artifacts.ContainerPackages {
		paths[fmt.Sprintf("artifacts.container_packages[%d]", i)] = path
	}
	keys := make([]string, 0, len(paths))
	for key := range paths {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		path := paths[key]
		if path == "" {
			continue
		}
		if strings.ContainsRune(path, 0) {
			return fmt.Errorf("%s: invalid material path", key)
		}
		if !filepath.IsAbs(path) {
			clean := filepath.Clean(path)
			if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
				return fmt.Errorf("%s: material path escapes project", key)
			}
			path = filepath.Join(project, clean)
		}
		if _, err := os.Stat(path); os.IsNotExist(err) {
			t.Review = append(t.Review, key+": 材料尚未就绪 "+path)
		} else if err != nil {
			return err
		} else {
			t.Info = append(t.Info, key+": 材料路径存在（SHA256 由 downloader 校验）")
		}
	}
	return nil
}
