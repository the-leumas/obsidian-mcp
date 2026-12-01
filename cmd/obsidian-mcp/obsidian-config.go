package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"time"
)

// obsidianConfig is the shape of Obsidian's own vault registry
// (obsidian.json), which records every vault the user has opened, its path,
// and which one is currently open.
type obsidianConfig struct {
	Vaults map[string]struct {
		Path string `json:"path"`
		Ts   int64  `json:"ts"`
		Open bool   `json:"open"`
	} `json:"vaults"`
}

// obsidianConfigPath locates the vault registry that Obsidian writes for the
// current platform. Returns "" when the platform is unknown.
func obsidianConfigPath() string {
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("APPDATA")
		if base == "" {
			return ""
		}
		return filepath.Join(base, "obsidian", "obsidian.json")
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, "Library", "Application Support", "obsidian", "obsidian.json")
		}
	case "linux", "freebsd":
		if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
			return filepath.Join(dir, "obsidian", "obsidian.json")
		}
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, ".config", "obsidian", "obsidian.json")
		}
	}
	return ""
}

// readObsidianConfigVaults returns the vaults Obsidian itself has registered.
// The list is ordered so the open vault comes first, then the rest by how
// recently they were opened, which is the order a user would expect.
//
// The registry is a cache Obsidian maintains, so it can name paths that have
// since moved or vanished; callers filter those against the filesystem.
func readObsidianConfigVaults() []obsidianConfigVault {
	path := obsidianConfigPath()
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var cfg obsidianConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil
	}

	vaults := make([]obsidianConfigVault, 0, len(cfg.Vaults))
	for _, entry := range cfg.Vaults {
		p := filepath.Clean(entry.Path)
		if p == "" || p == "." || p == string(filepath.Separator) {
			continue
		}
		vaults = append(vaults, obsidianConfigVault{
			Path:      p,
			OpenedAt:  entry.Ts,
			Currently: entry.Open,
		})
	}

	// The open vault leads. Then most recently opened first. Note that the map
	// above gives no stable ordering, so ties fall back to path to keep the
	// result deterministic.
	sort.SliceStable(vaults, func(i, j int) bool {
		if vaults[i].Currently != vaults[j].Currently {
			return vaults[i].Currently
		}
		if vaults[i].OpenedAt != vaults[j].OpenedAt {
			return vaults[i].OpenedAt > vaults[j].OpenedAt
		}
		return vaults[i].Path < vaults[j].Path
	})
	return vaults
}

type obsidianConfigVault struct {
	Path      string
	OpenedAt  int64
	Currently bool
}

// openedAt renders a registry timestamp, or the zero time when absent.
func openedAt(unixMillis int64) time.Time {
	if unixMillis <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(unixMillis).UTC()
}
