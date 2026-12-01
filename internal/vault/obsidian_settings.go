package vault

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

type obsidianVaultSettings struct {
	TemplatesFolder string
	DailyFolder     string
	DailyFormat     string // converted to Go time layout, or "" if unset/unsupported
	DailyTemplate   string
}

// readObsidianVaultSettings inspects a vault's own .obsidian/ plugin configs
// (read-only, internal to vault initialization) so each vault automatically
// honors its own Templates / Templater / Daily Notes settings without needing
// global env vars. Missing or malformed files are silently ignored.
func readObsidianVaultSettings(vaultRoot string) obsidianVaultSettings {
	var out obsidianVaultSettings
	obsDir := filepath.Join(vaultRoot, ".obsidian")

	// 1. Core Templates plugin: .obsidian/templates.json -> {"folder": "..."}
	if data, err := os.ReadFile(filepath.Join(obsDir, "templates.json")); err == nil {
		var cfg struct {
			Folder string `json:"folder"`
		}
		if json.Unmarshal(data, &cfg) == nil {
			if f := cleanConfigFolder(cfg.Folder); f != "" {
				out.TemplatesFolder = f
			}
		}
	}

	// 2. Templater community plugin fallback:
	//    .obsidian/plugins/templater-obsidian/data.json -> {"templates_folder": "..."}
	if out.TemplatesFolder == "" {
		tplPath := filepath.Join(obsDir, "plugins", "templater-obsidian", "data.json")
		if data, err := os.ReadFile(tplPath); err == nil {
			var cfg struct {
				TemplatesFolder string `json:"templates_folder"`
			}
			if json.Unmarshal(data, &cfg) == nil {
				if f := cleanConfigFolder(cfg.TemplatesFolder); f != "" {
					out.TemplatesFolder = f
				}
			}
		}
	}

	// 3. Core Daily Notes plugin: .obsidian/daily-notes.json -> {"folder": "...", "format": "...", "template": "..."}
	if data, err := os.ReadFile(filepath.Join(obsDir, "daily-notes.json")); err == nil {
		var cfg struct {
			Folder   string `json:"folder"`
			Format   string `json:"format"`
			Template string `json:"template"`
		}
		if json.Unmarshal(data, &cfg) == nil {
			if f := cleanConfigFolder(cfg.Folder); f != "" {
				out.DailyFolder = f
			}
			if layout := momentToGoDateLayout(cfg.Format); layout != "" {
				out.DailyFormat = layout
			}
			if t := cleanConfigFolder(cfg.Template); t != "" {
				out.DailyTemplate = t
			}
		}
	}

	return out
}

// detectCommonTemplatesFolder checks a small list of conventional template
// folder names at the vault root when neither explicit options nor .obsidian/
// configs name one.
func detectCommonTemplatesFolder(vaultRoot string) string {
	for _, candidate := range []string{"Templates", "templates", "_templates", "_Templates"} {
		info, err := os.Stat(filepath.Join(vaultRoot, candidate))
		if err == nil && info.IsDir() {
			return candidate
		}
	}
	return "Templates"
}

func cleanConfigFolder(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(filepath.ToSlash(s), "/")
	if s == "" || s == "." {
		return ""
	}
	return s
}

// momentToGoDateLayout converts common Obsidian/Moment.js daily-note date
// format strings (e.g. "YYYY-MM-DD", "YYYY/MM/YYYY-MM-DD", "DD-MM-YYYY") into
// a Go time layout. Returns "" for empty or unrecognized formats.
func momentToGoDateLayout(momentFmt string) string {
	s := strings.TrimSpace(momentFmt)
	if s == "" {
		return ""
	}
	// Longest tokens first so YYYY matches before YY, MMMM before MMM before MM, etc.
	replacements := [][2]string{
		{"YYYY", "2006"},
		{"YY", "06"},
		{"MMMM", "January"},
		{"MMM", "Jan"},
		{"MM", "01"},
		{"DD", "02"},
		{"dddd", "Monday"},
		{"ddd", "Mon"},
	}
	var b strings.Builder
	matchedAny := false
	for i := 0; i < len(s); {
		// Moment.js literal escape: [text]
		if s[i] == '[' {
			if end := strings.IndexByte(s[i+1:], ']'); end >= 0 {
				b.WriteString(s[i+1 : i+1+end])
				i += end + 2
				continue
			}
		}
		found := false
		for _, rep := range replacements {
			if strings.HasPrefix(s[i:], rep[0]) {
				b.WriteString(rep[1])
				i += len(rep[0])
				matchedAny = true
				found = true
				break
			}
		}
		if !found {
			b.WriteByte(s[i])
			i++
		}
	}
	if !matchedAny {
		return ""
	}
	return b.String()
}
