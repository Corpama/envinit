package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"envinit/internal/cosstore"
	cos "github.com/tencentyun/cos-go-sdk-v5"
)

// Only the menu changes at runtime. The binary, store and release version stay
// anchored to the embedded manifest, including when the network is unavailable.
func fetchProfiles(m releaseManifest) ([]manifestProfile, error) {
	client, err := m.Store.Client(controlHTTPClient())
	if err != nil {
		return nil, err
	}
	key := path.Join(path.Dir(m.Base.Path), "profiles.json")
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	headers := http.Header{"Cache-Control": {"no-cache"}}
	resp, err := client.Object.Get(ctx, key, &cos.ObjectGetOptions{XOptionHeader: &headers})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return readProfiles(resp.Body, m.Version)
}

var profileIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func readProfiles(reader io.Reader, version string) ([]manifestProfile, error) {
	const limit = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, fmt.Errorf("profiles.json exceeds %d bytes", limit)
	}
	var catalog struct {
		Version  string            `json:"version"`
		Profiles []manifestProfile `json:"profiles"`
	}
	if err := json.Unmarshal(raw, &catalog); err != nil {
		return nil, err
	}
	if catalog.Version != version || len(catalog.Profiles) == 0 {
		return nil, fmt.Errorf("expected a nonempty catalog for %s, got %q", version, catalog.Version)
	}
	seen := make(map[string]bool)
	for _, p := range catalog.Profiles {
		if !profileIDPattern.MatchString(p.ID) || seen[p.ID] || strings.TrimSpace(p.Model) == "" || strings.TrimSpace(p.Name) == "" || !cosstore.ValidKey(p.MaterialRoot) {
			return nil, fmt.Errorf("invalid or duplicate profile %q", p.ID)
		}
		seen[p.ID] = true
		for _, a := range append([]manifestAsset{p.Bundle, p.Inventory, p.MaterialIndex}, p.Assets...) {
			digest, err := hex.DecodeString(a.SHA256)
			if err != nil || len(digest) != 32 || !cosstore.ValidKey(a.Path) {
				return nil, fmt.Errorf("invalid asset %q for profile %q", a.Path, p.ID)
			}
		}
	}
	return catalog.Profiles, nil
}

// Old manifests without model metadata retain their original flat menu.
func modelMenu(profiles []manifestProfile) []manifestProfile {
	var models []manifestProfile
	seen := make(map[string]bool)
	for _, p := range profiles {
		if p.Model == "" {
			return nil
		}
		if !seen[p.Model] {
			models = append(models, manifestProfile{ID: p.Model, Name: p.Model})
			seen[p.Model] = true
		}
	}
	return models
}

func systemsForModel(profiles []manifestProfile, model string) []manifestProfile {
	var systems []manifestProfile
	for _, p := range profiles {
		if p.Model == model {
			systems = append(systems, p)
		}
	}
	return systems
}
