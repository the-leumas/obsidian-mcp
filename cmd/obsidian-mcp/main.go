package main

import (
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/the-leumas/obsidian-mcp/internal/mcp"
	"github.com/the-leumas/obsidian-mcp/internal/vault"
)

type vaultSpec struct {
	Name string
	Path string
}

func main() {
	vaultFlag := flag.String("vault", os.Getenv("OBSIDIAN_VAULT_PATH"), "Path to a single Obsidian vault directory (or set OBSIDIAN_VAULT_PATH)")
	vaultsFlag := flag.String("vaults", os.Getenv("OBSIDIAN_VAULT_PATHS"), "Comma- or path-list-separated vault paths, optionally name=path (or set OBSIDIAN_VAULT_PATHS)")
	discoverFlag := flag.Bool("discover", envBool("OBSIDIAN_DISCOVER"), "Auto-discover all folders containing .obsidian under --discover-root (or set OBSIDIAN_DISCOVER=1)")
	discoverRoot := flag.String("discover-root", os.Getenv("OBSIDIAN_DISCOVER_ROOT"), "Root directory for vault auto-discovery (defaults to user home directory)")
	dailyFolder := flag.String("daily-folder", os.Getenv("OBSIDIAN_DAILY_FOLDER"), "Optional vault-relative folder for daily notes (e.g. Daily)")
	dailyFormat := flag.String("daily-format", os.Getenv("OBSIDIAN_DAILY_FORMAT"), "Optional Go date format for daily note filenames (default 2006-01-02)")
	flag.Parse()

	var specs []vaultSpec
	if *vaultFlag == "" && *vaultsFlag == "" && !*discoverFlag && flag.NArg() > 0 {
		*vaultFlag = flag.Arg(0)
	}
	if strings.TrimSpace(*vaultFlag) != "" {
		specs = append(specs, parseVaultSpec(*vaultFlag))
	}
	if strings.TrimSpace(*vaultsFlag) != "" {
		specs = append(specs, parseVaultList(*vaultsFlag)...)
	}
	if *discoverFlag {
		root := strings.TrimSpace(*discoverRoot)
		if root == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				fmt.Fprintf(os.Stderr, "obsidian-mcp: cannot determine home directory for discovery: %v\n", err)
			} else {
				root = home
			}
		}
		if root != "" {
			for _, p := range discoverVaults(root, 6) {
				specs = append(specs, vaultSpec{Path: p})
			}
		}
	}

	if len(specs) == 0 && !*discoverFlag {
		fmt.Fprintln(os.Stderr, "obsidian-mcp: --vault, --vaults, or --discover (OBSIDIAN_VAULT_PATH / OBSIDIAN_VAULT_PATHS / OBSIDIAN_DISCOVER=1) is required")
		os.Exit(2)
	}

	opts := vault.Options{
		DailyFolder: *dailyFolder,
		DailyFormat: *dailyFormat,
	}
	entries, err := registerVaults(specs, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "obsidian-mcp: %v\n", err)
		os.Exit(1)
	}

	srv := mcp.NewMultiServer(entries, os.Stdout)
	if err := srv.Serve(os.Stdin); err != nil {
		fmt.Fprintf(os.Stderr, "obsidian-mcp: serve error: %v\n", err)
		os.Exit(1)
	}
}

func envBool(key string) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func parseVaultSpec(raw string) vaultSpec {
	raw = strings.TrimSpace(raw)
	if idx := strings.IndexByte(raw, '='); idx > 0 {
		return vaultSpec{
			Name: strings.TrimSpace(raw[:idx]),
			Path: strings.TrimSpace(raw[idx+1:]),
		}
	}
	return vaultSpec{Path: raw}
}

func parseVaultList(raw string) []vaultSpec {
	var out []vaultSpec
	// Support both OS list separator (':' on Unix, ';' on Windows) and commas.
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == os.PathListSeparator
	})
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f != "" {
			out = append(out, parseVaultSpec(f))
		}
	}
	return out
}

func discoverVaults(root string, maxDepth int) []string {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil
	}
	var found []string
	skipDirs := map[string]bool{
		".git":         true,
		".cache":       true,
		".npm":         true,
		".nvm":         true,
		".cargo":       true,
		".rustup":      true,
		".Trash":       true,
		"node_modules": true,
		"Library":      true,
	}

	_ = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			return nil
		}
		name := d.Name()
		if path != absRoot {
			if skipDirs[name] || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			rel, relErr := filepath.Rel(absRoot, path)
			if relErr == nil {
				depth := strings.Count(filepath.ToSlash(rel), "/") + 1
				if depth > maxDepth {
					return filepath.SkipDir
				}
			}
		}
		obsDir := filepath.Join(path, ".obsidian")
		if info, statErr := os.Stat(obsDir); statErr == nil && info.IsDir() {
			found = append(found, path)
			return filepath.SkipDir
		}
		return nil
	})
	return found
}

func registerVaults(specs []vaultSpec, opts vault.Options) ([]mcp.VaultEntry, error) {
	seenPaths := make(map[string]bool)
	usedNames := make(map[string]int)
	var entries []mcp.VaultEntry

	for _, spec := range specs {
		if strings.TrimSpace(spec.Path) == "" {
			continue
		}
		v, err := vault.New(spec.Path, opts)
		if err != nil {
			return nil, fmt.Errorf("vault %q: %w", spec.Path, err)
		}
		realRoot := v.Guard().Root()
		if seenPaths[realRoot] {
			continue
		}
		seenPaths[realRoot] = true

		baseName := strings.TrimSpace(spec.Name)
		if baseName == "" {
			baseName = filepath.Base(realRoot)
		}
		if baseName == "" || baseName == "." || baseName == "/" {
			baseName = "vault"
		}
		lower := strings.ToLower(baseName)
		usedNames[lower]++
		finalName := baseName
		if usedNames[lower] > 1 {
			finalName = fmt.Sprintf("%s-%d", baseName, usedNames[lower])
		}

		entries = append(entries, mcp.VaultEntry{
			Name:    finalName,
			Path:    realRoot,
			Default: len(entries) == 0,
			Vault:   v,
		})
	}
	return entries, nil
}
