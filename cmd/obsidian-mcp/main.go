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

// Overridden at build time by release.yml's
// -ldflags="-X main.version=${TAG_NAME}". Unset builds report "dev".
var version = "dev"

type vaultSpec struct {
	Name string
	Path string
	// CurrentlyOpen marks the vault Obsidian reports as open right now. Only
	// meaningful for vaults that came from the registry; it is what makes the
	// default a fact rather than a guess.
	CurrentlyOpen bool
}

type startupConfig struct {
	Vault            string
	Vaults           string
	DefaultVault     string
	Discover         bool
	DiscoverExplicit bool
	DiscoverRoot     string
	ObsidianConfig   bool
	DailyFolder      string
	DailyFormat      string
	TemplatesFolder  string
}

func main() {
	vaultFlag := flag.String("vault", os.Getenv("OBSIDIAN_VAULT_PATH"), "Optional path to a single Obsidian vault directory (or set OBSIDIAN_VAULT_PATH)")
	vaultsFlag := flag.String("vaults", os.Getenv("OBSIDIAN_VAULT_PATHS"), "Optional comma- or path-list-separated vault paths, optionally name=path (or set OBSIDIAN_VAULT_PATHS)")
	defaultVaultFlag := flag.String("default-vault", os.Getenv("OBSIDIAN_DEFAULT_VAULT"), "Optional default vault name or path (or set OBSIDIAN_DEFAULT_VAULT)")
	discoverFlag := flag.Bool("discover", envBool("OBSIDIAN_DISCOVER"), "Auto-discover folders containing .obsidian under --discover-root (defaults to true when no vault is configured; set --discover=false or OBSIDIAN_DISCOVER=0 to disable)")
	discoverRoot := flag.String("discover-root", os.Getenv("OBSIDIAN_DISCOVER_ROOT"), "Root directory for vault auto-discovery (defaults to user home directory)")
	useObsidianConfig := flag.Bool("obsidian-config", !envBool("OBSIDIAN_DISABLE_CONFIG_STATE"), "Read Obsidian's own vault registry (obsidian.json) first, so nested vaults and the open vault are both known. Set false to always use filesystem discovery")
	dailyFolder := flag.String("daily-folder", os.Getenv("OBSIDIAN_DAILY_FOLDER"), "Optional vault-relative folder for daily notes (e.g. Daily)")
	dailyFormat := flag.String("daily-format", os.Getenv("OBSIDIAN_DAILY_FORMAT"), "Optional Go date format for daily note filenames (default 2006-01-02)")
	templatesFolder := flag.String("templates-folder", os.Getenv("OBSIDIAN_TEMPLATES_FOLDER"), "Optional vault-relative folder for Markdown templates (default Templates)")
	showVersion := flag.Bool("version", false, "Print the server version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}

	setFlags := map[string]bool{}
	flag.Visit(func(f *flag.Flag) {
		setFlags[f.Name] = true
	})

	vFlag := strings.TrimSpace(*vaultFlag)
	if vFlag == "" && strings.TrimSpace(*vaultsFlag) == "" && !setFlags["discover"] && flag.NArg() > 0 {
		vFlag = strings.TrimSpace(flag.Arg(0))
	}

	cfg := startupConfig{
		Vault:            vFlag,
		Vaults:           strings.TrimSpace(*vaultsFlag),
		DefaultVault:     strings.TrimSpace(*defaultVaultFlag),
		Discover:         *discoverFlag,
		DiscoverExplicit: setFlags["discover"] || strings.TrimSpace(os.Getenv("OBSIDIAN_DISCOVER")) != "",
		DiscoverRoot:     strings.TrimSpace(*discoverRoot),
		ObsidianConfig:   *useObsidianConfig,
		DailyFolder:      strings.TrimSpace(*dailyFolder),
		DailyFormat:      strings.TrimSpace(*dailyFormat),
		TemplatesFolder:  strings.TrimSpace(*templatesFolder),
	}

	entries, warnings := resolveStartupVaults(cfg)
	for _, w := range warnings {
		fmt.Fprintf(os.Stderr, "obsidian-mcp: warning: %s\n", w)
	}

	srv := mcp.NewMultiServer(entries, os.Stdout)
	srv.SetVaultRefresher(func() []mcp.VaultEntry {
		fresh, _ := resolveStartupVaults(cfg)
		return fresh
	})
	if err := srv.Serve(os.Stdin); err != nil {
		fmt.Fprintf(os.Stderr, "obsidian-mcp: serve error: %v\n", err)
		os.Exit(1)
	}
}

func resolveStartupVaults(cfg startupConfig) ([]mcp.VaultEntry, []string) {
	var specs []vaultSpec
	var warnings []string

	if cfg.Vault != "" {
		specs = append(specs, parseVaultSpec(cfg.Vault))
	}
	if cfg.Vaults != "" {
		specs = append(specs, parseVaultList(cfg.Vaults)...)
	}

	// If --default-vault points to an existing directory on disk, include it as a vault spec too.
	defaultSpec := parseVaultSpec(cfg.DefaultVault)
	if defaultSpec.Path != "" {
		if info, err := os.Stat(defaultSpec.Path); err == nil && info.IsDir() {
			specs = append(specs, defaultSpec)
		}
	}

	// Vault sources, in precedence order:
	//
	//  1. --vault / --vaults      the user named them; nothing else is read
	//  2. Obsidian's registry     every vault they have opened, nested ones
	//                             included, with the open one marked
	//  3. filesystem discovery    everything else: any folder holding a
	//                             .obsidian directory is a vault, whether or not
	//                             Obsidian has ever opened it
	//
	// The registry leads because it is the only source that knows which vault is
	// open, and discovery follows because it is the only one that covers vaults
	// the app has never opened. registerVaults deduplicates by real path, so a
	// vault both sources know about registers once.
	explicitVaults := cfg.Vault != "" || cfg.Vaults != ""

	if !explicitVaults && cfg.ObsidianConfig {
		for _, v := range readObsidianConfigVaults() {
			specs = append(specs, vaultSpec{Path: v.Path, CurrentlyOpen: v.Currently})
		}
	}

	// Discovery supplements the registry whenever it isn't overridden: a folder
	// holding .obsidian is a vault whether or not the app has opened it. It is
	// only skipped when vaults were named explicitly, or discovery was turned off
	// with --discover=false / OBSIDIAN_DISCOVER=0.
	shouldDiscover := cfg.Discover || (!explicitVaults && !cfg.DiscoverExplicit)

	if shouldDiscover {
		root := cfg.DiscoverRoot
		if root == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("cannot determine home directory for discovery: %v", err))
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

	opts := vault.Options{
		DailyFolder:     cfg.DailyFolder,
		DailyFormat:     cfg.DailyFormat,
		TemplatesFolder: cfg.TemplatesFolder,
	}
	entries, regWarnings := registerVaults(specs, opts, cfg.DefaultVault)
	warnings = append(warnings, regWarnings...)
	return entries, warnings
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
			// Keep descending: a vault can live inside another vault's folder,
			// and skipping here would leave the nested one invisible. maxDepth
			// and the skip list keep this bounded.
			return nil
		}
		return nil
	})
	return found
}

func registerVaults(specs []vaultSpec, opts vault.Options, defaultTarget string) ([]mcp.VaultEntry, []string) {
	seenPaths := make(map[string]bool)
	var entries []mcp.VaultEntry
	var warnings []string

	for _, spec := range specs {
		if strings.TrimSpace(spec.Path) == "" {
			continue
		}
		v, err := vault.New(spec.Path, opts)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skipping vault %q: %v", spec.Path, err))
			continue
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
		// Names are labels, not keys: two vaults may share one, and callers
		// target by path (see resolveVault). Deduplicating here would hand out
		// an unguessable name like "Soul_Conduit-2" to paper over an ambiguity
		// that the resolver is better placed to report.
		entries = append(entries, mcp.VaultEntry{
			Name: baseName,
			Path: realRoot,
			// Set here rather than by index later: `entries` only holds the
			// vaults that registered, so an index into `specs` would point at
			// the wrong vault whenever one was skipped.
			Default: spec.CurrentlyOpen,
			Vault:   v,
		})
	}

	if len(entries) == 0 {
		return entries, warnings
	}

	if target := strings.TrimSpace(defaultTarget); target != "" {
		spec := parseVaultSpec(target)
		targetReal := ""
		if spec.Path != "" {
			if abs, err := filepath.Abs(spec.Path); err == nil {
				if real, err := filepath.EvalSymlinks(abs); err == nil {
					targetReal = real
				} else {
					targetReal = abs
				}
			}
		}
		matched := false
		for i := range entries {
			if (spec.Name != "" && strings.EqualFold(entries[i].Name, spec.Name)) ||
				strings.EqualFold(entries[i].Name, target) ||
				(targetReal != "" && entries[i].Path == targetReal) ||
				entries[i].Path == target {
				entries[i].Default = true
				matched = true
				break
			}
		}
		if !matched {
			warnings = append(warnings, fmt.Sprintf("default vault %q not found; falling back to %q", target, entries[0].Name))
			entries[0].Default = true
		}
	} else {
		// With no explicit default, the vault Obsidian reports as open wins: it
		// is the one the user is looking at, so it is the one they mean. The
		// per-entry flag was set when the entry was built, so only a fallback is
		// needed here.
		hasOpen := false
		for _, e := range entries {
			if e.Default {
				hasOpen = true
				break
			}
		}
		if !hasOpen {
			entries[0].Default = true
		}
	}

	return entries, warnings
}
