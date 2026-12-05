package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestLiveCatalogExplicitModels(t *testing.T) {
	asset := manifestAsset{Path: "prepared/file", SHA256: strings.Repeat("a", 64)}
	p := manifestProfile{ID: "name-without-a-model", Model: "New card", Name: "New OS", MaterialRoot: "data/new", MaterialIndex: asset, Bundle: asset, Inventory: asset}
	other := p
	other.ID, other.Model = "contains-p900", "Different card"
	m := releaseManifest{Version: "v1", Profiles: []manifestProfile{other, p}}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := readProfiles(bytes.NewReader(raw), "v1")
	if err != nil || len(got) != 2 {
		t.Fatalf("catalog = %v, %v", got, err)
	}
	var out strings.Builder
	selected, err := selectProfile(m, "", strings.NewReader("2\n1\n"), &out)
	if err != nil || selected.ID != p.ID || !strings.Contains(out.String(), "New card") {
		t.Fatalf("selection = %v, %v; prompts %s", selected, err, &out)
	}
	selected, err = selectProfile(m, p.ID, nil, &out)
	if err != nil || selected.ID != p.ID {
		t.Fatalf("direct selection = %v, %v", selected, err)
	}
	for _, bad := range []string{
		strings.Replace(string(raw), `"v1"`, `"v2"`, 1),
		strings.Replace(string(raw), p.ID, other.ID, 1),
		strings.Replace(string(raw), p.Model, "", 1),
		strings.Replace(string(raw), asset.SHA256, "invalid", 1),
	} {
		if _, err := readProfiles(strings.NewReader(bad), "v1"); err == nil {
			t.Fatal("invalid catalog accepted")
		}
	}

	models := modelMenu(m.Profiles)
	ui := downloaderTUI{manifest: m, models: models, profiles: models, start: func(got manifestProfile) tea.Cmd {
		if got.ID != p.ID {
			t.Fatalf("started %s, want %s", got.ID, p.ID)
		}
		return nil
	}}
	key := func(k tea.KeyType) {
		next, _ := ui.Update(tea.KeyMsg{Type: k})
		ui = next.(downloaderTUI)
	}
	key(tea.KeyDown)
	key(tea.KeyEnter)
	if ui.started || len(ui.profiles) != 1 || ui.profiles[0].ID != p.ID {
		t.Fatal("entering model did not filter systems")
	}
	key(tea.KeyEsc)
	if ui.cancelled || ui.model != "" || ui.selected != 1 {
		t.Fatal("Esc did not return to previous model")
	}
	key(tea.KeyEnter)
	key(tea.KeyEnter)
	if !ui.started {
		t.Fatal("system selection did not start download")
	}
}
