package main

import (
	"os"
	"path/filepath"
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
