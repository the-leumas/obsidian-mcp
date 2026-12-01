package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveStartupVaults_ZeroConfigConnects(t *testing.T) {
	emptyDir := t.TempDir()
	entries, warnings := resolveStartupVaults(startupConfig{
		DiscoverRoot: emptyDir,
	})
	if len(entries) != 0 {
		t.Fatalf("expected 0 vaults in empty root, got %d", len(entries))
	}
	if len(warnings) != 0 {
		t.Fatalf("expected no warnings, got %v", warnings)
	}
}

func TestResolveStartupVaults_AutoDiscoverAndDefaultVault(t *testing.T) {
	root := t.TempDir()
	alpha := filepath.Join(root, "Alpha")
	beta := filepath.Join(root, "Beta")
	for _, dir := range []string{alpha, beta} {
		if err := os.MkdirAll(filepath.Join(dir, ".obsidian"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	entries, warnings := resolveStartupVaults(startupConfig{
		DefaultVault: "Beta",
		DiscoverRoot: root,
	})
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 discovered vaults, got %d", len(entries))
	}

	defaultName := ""
	for _, e := range entries {
		if e.Default {
			defaultName = e.Name
		}
	}
	if defaultName != "Beta" {
		t.Fatalf("expected default vault to be Beta, got %q", defaultName)
	}
}

func TestResolveStartupVaults_InvalidVaultWarnsInsteadOfFailing(t *testing.T) {
	entries, warnings := resolveStartupVaults(startupConfig{
		Vault:            filepath.Join(t.TempDir(), "does-not-exist"),
		Discover:         false,
		DiscoverExplicit: true,
	})
	if len(entries) != 0 {
		t.Fatalf("expected 0 entries for invalid vault, got %d", len(entries))
	}
	if len(warnings) == 0 {
		t.Fatal("expected warning for non-existent vault path")
	}
}

// A vault nested inside another vault's folder is invisible to a walk that
// stops when it finds the outer vault: skipping the directory hides everything
// below it, Obsidian itself opens vaults that way.
func TestDiscoverVaultsFindsNestedVaults(t *testing.T) {
	root := t.TempDir()
	outer := filepath.Join(root, "Outer")
	inner := filepath.Join(outer, "Inner")
	sibling := filepath.Join(root, "Sibling")
	for _, dir := range []string{outer, inner, sibling} {
		if err := os.MkdirAll(filepath.Join(dir, ".obsidian"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A real note in the nested vault, so it is unmistakably a vault and not an
	// empty stub directory.
	if err := os.WriteFile(filepath.Join(inner, "note.md"), []byte("# note"), 0o644); err != nil {
		t.Fatal(err)
	}

	found := discoverVaults(root, 6)
	sawOuter, sawInner, sawSibling := false, false, false
	for _, p := range found {
		switch p {
		case outer:
			sawOuter = true
		case inner:
			sawInner = true
		case sibling:
			sawSibling = true
		}
	}
	if !sawOuter || !sawSibling {
		t.Fatalf("expected the outer vault and the sibling vault, got %v", found)
	}
	if !sawInner {
		t.Fatalf("nested vault %q was never discovered: %v", inner, found)
	}
}

// A vault under a dot-prefixed directory is not a vault Obsidian would ever
// open, and the walk skips dot directories wholesale, so it stays hidden. The
// registry path covers that case by listing paths directly; discovery is the
// fallback and this documents what it does.
func TestDiscoverVaultsSkipsDotDirectories(t *testing.T) {
	root := t.TempDir()
	hidden := filepath.Join(root, ".hidden", "Vault")
	if err := os.MkdirAll(filepath.Join(hidden, ".obsidian"), 0o755); err != nil {
		t.Fatal(err)
	}
	found := discoverVaults(root, 6)
	for _, p := range found {
		if p == hidden {
			t.Fatalf("vault under a dot directory should stay out of discovery: %v", found)
		}
	}
}

// The registry decides the default when nothing names one: the vault Obsidian
// reports as open is the one the user is looking at. Before this, the default
// was registration order, which is alphabetical and therefore arbitrary.
func TestObsidianConfigMarksOpenVaultAsDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	cfgDir := filepath.Join(home, ".config", "obsidian")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}

	alpha := t.TempDir()
	beta := t.TempDir()
	if err := os.MkdirAll(filepath.Join(alpha, ".obsidian"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(beta, ".obsidian"), 0o755); err != nil {
		t.Fatal(err)
	}
	// beta is open; alpha is the more recently opened by timestamp, so only the
	// open flag can make beta win.
	cfg := map[string]any{"vaults": map[string]any{
		"a": map[string]any{"path": alpha, "ts": 2000},
		"b": map[string]any{"path": beta, "ts": 1000, "open": true},
	}}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "obsidian.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	entries, warnings := resolveStartupVaults(startupConfig{ObsidianConfig: true})
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if len(entries) != 2 {
		t.Fatalf("expected the two registry vaults, got %d (%+v)", len(entries), entries)
	}
	for _, e := range entries {
		if e.Default && e.Path != beta {
			t.Fatalf("default should be the open vault %q, got %q", beta, e.Path)
		}
		if !e.Default && e.Path == beta {
			t.Fatalf("open vault %q was not marked default", beta)
		}
	}
}

// A stale registry entry names a path that no longer exists. That must not stop
// the vaults that do exist from registering, and it must not become the default.
func TestObsidianConfigSkipsMissingPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	cfgDir := filepath.Join(home, ".config", "obsidian")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	real := t.TempDir()
	if err := os.MkdirAll(filepath.Join(real, ".obsidian"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := map[string]any{"vaults": map[string]any{
		"gone":  map[string]any{"path": filepath.Join(home, "does-not-exist"), "ts": 3000, "open": true},
		"there": map[string]any{"path": real, "ts": 1000},
	}}
	data, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(cfgDir, "obsidian.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	entries, warnings := resolveStartupVaults(startupConfig{ObsidianConfig: true})
	if len(entries) != 1 || entries[0].Path != real {
		t.Fatalf("expected only the existing vault %q, got %+v", real, entries)
	}
	if !entries[0].Default {
		t.Fatal("the remaining vault should be the default")
	}
	if len(warnings) != 1 {
		t.Fatalf("expected one warning about the missing vault, got %v", warnings)
	}
}

// The registry and discovery cover different things, so both run: the registry
// knows nested vaults and which one is open, discovery knows vaults the app has
// never opened. Neither alone is the whole answer.
func TestRegistryAndDiscoveryBothContribute(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	cfgDir := filepath.Join(home, ".config", "obsidian")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Two vaults Obsidian has opened, one of them nested inside the other's
	// folder — the case discovery alone cannot see. A third folder has .obsidian
	// but is absent from the registry, so it arrives through discovery only.
	opened := filepath.Join(home, "Opened")
	nested := filepath.Join(opened, "Nested")
	unregistered := filepath.Join(home, "Unregistered")
	for _, dir := range []string{opened, nested, unregistered} {
		if err := os.MkdirAll(filepath.Join(dir, ".obsidian"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := map[string]any{"vaults": map[string]any{
		"a": map[string]any{"path": opened, "ts": 2000, "open": true},
		"b": map[string]any{"path": nested, "ts": 1000},
	}}
	data, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(cfgDir, "obsidian.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	entries, warnings := resolveStartupVaults(startupConfig{
		ObsidianConfig: true,
		DiscoverRoot:   home,
	})
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 vaults, got %d: %+v", len(entries), entries)
	}

	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.Path] = true
		if strings.HasPrefix(e.Path, nested) && e.Path != nested {
			t.Fatalf("unexpected vault under the nested path: %q", e.Path)
		}
	}
	for _, want := range []string{opened, nested, unregistered} {
		if !seen[want] {
			t.Fatalf("vault %q missing from %v", want, entries)
		}
	}

	// The open vault from the registry is still the default, even though
	// discovery found more vaults than the registry listed.
	for _, e := range entries {
		if e.Default && e.Path != opened {
			t.Fatalf("default should be the open vault %q, got %q", opened, e.Path)
		}
	}
}

// --discover=false turns the supplement off, leaving the registry as the only
// source beyond the flags.
func TestDiscoverFalseLeavesRegistryAlone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	cfgDir := filepath.Join(home, ".config", "obsidian")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	opened := filepath.Join(home, "Opened")
	unregistered := filepath.Join(home, "Unregistered")
	for _, dir := range []string{opened, unregistered} {
		if err := os.MkdirAll(filepath.Join(dir, ".obsidian"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := map[string]any{"vaults": map[string]any{"a": map[string]any{"path": opened, "open": true}}}
	data, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(cfgDir, "obsidian.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	entries, warnings := resolveStartupVaults(startupConfig{
		ObsidianConfig:   true,
		Discover:         false,
		DiscoverExplicit: true,
		DiscoverRoot:     home,
	})
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if len(entries) != 1 || entries[0].Path != opened {
		t.Fatalf("expected only the registered vault, got %+v", entries)
	}
}
