package vault

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestObsidianVaultSettingsAutoDetection(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(".obsidian/templates.json", `{"folder": "04_Templates/"}`)
	mustWrite(".obsidian/daily-notes.json", `{"folder": "Journal/Daily", "format": "YYYY/MM/YYYY-MM-DD"}`)
	mustWrite("04_Templates/Meeting.md", "# {{title}}\nDate: {{date}}\n")

	v, err := New(dir, Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if tf := v.effectiveTemplatesFolder(); tf != "04_Templates" {
		t.Fatalf("effectiveTemplatesFolder = %q, want 04_Templates", tf)
	}
	df, dfmt, _ := v.effectiveDailySettings()
	if df != "Journal/Daily" {
		t.Fatalf("DailyFolder = %q, want Journal/Daily", df)
	}
	if dfmt != "2006/01/2006-01-02" {
		t.Fatalf("DailyFormat = %q, want 2006/01/2006-01-02", dfmt)
	}

	tpls, err := v.ListTemplates(ListTemplatesParams{})
	if err != nil {
		t.Fatalf("ListTemplates: %v", err)
	}
	if tpls.Folder != "04_Templates" || tpls.Count != 1 || tpls.Templates[0].Name != "Meeting" {
		t.Fatalf("unexpected templates result: %+v", tpls)
	}

	dailyPath, err := v.DailyAppend(DailyAppendParams{Date: "2026-12-01", Content: "- Checked settings"})
	if err != nil {
		t.Fatalf("DailyAppend: %v", err)
	}
	if dailyPath != "Journal/Daily/2026/12/2026-12-01.md" {
		t.Fatalf("dailyPath = %q, want Journal/Daily/2026/12/2026-12-01.md", dailyPath)
	}

	// .obsidian/ remains hard-blocked from MCP reads.
	if _, err := v.ReadNote(ReadNoteParams{Path: ".obsidian/templates.json"}); err == nil {
		t.Fatalf("expected .obsidian/templates.json to remain blocked")
	}
}

func TestTemplaterPluginFallbackAndExplicitOverride(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(".obsidian/plugins/templater-obsidian/data.json", `{"templates_folder": "_meta/tpls"}`)

	v, err := New(dir, Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if tf := v.effectiveTemplatesFolder(); tf != "_meta/tpls" {
		t.Fatalf("effectiveTemplatesFolder = %q, want _meta/tpls", tf)
	}

	// Explicit option overrides .obsidian config.
	vOverride, err := New(dir, Options{TemplatesFolder: "CustomTemplates"})
	if err != nil {
		t.Fatalf("New override: %v", err)
	}
	if tf := vOverride.effectiveTemplatesFolder(); tf != "CustomTemplates" {
		t.Fatalf("effectiveTemplatesFolder = %q, want CustomTemplates", tf)
	}
}

func TestCommonTemplatesFolderFallback(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "_templates"), 0o755); err != nil {
		t.Fatal(err)
	}
	v, err := New(dir, Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if tf := v.effectiveTemplatesFolder(); tf != "_templates" {
		t.Fatalf("effectiveTemplatesFolder = %q, want _templates", tf)
	}
}

func TestLiveReloadSettingsAndAgentIgnore(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(".obsidian/templates.json", `{"folder": "FolderA"}`)
	mustWrite("Secret/Note.md", "# Secret\n")

	v, err := New(dir, Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// 1. Live templates.json change without recreating Vault.
	r1, err := v.ListTemplates(ListTemplatesParams{})
	if err != nil || r1.Folder != "FolderA" {
		t.Fatalf("initial ListTemplates = %+v, err=%v", r1, err)
	}
	mustWrite(".obsidian/templates.json", `{"folder": "FolderB"}`)
	r2, err := v.ListTemplates(ListTemplatesParams{})
	if err != nil || r2.Folder != "FolderB" {
		t.Fatalf("live-reloaded ListTemplates = %+v, err=%v (want FolderB)", r2, err)
	}

	// 2. Live .agentignore creation & removal without recreating Vault/Guard.
	if _, err := v.ReadNote(ReadNoteParams{Path: "Secret/Note.md"}); err != nil {
		t.Fatalf("Secret/Note.md should be readable before .agentignore: %v", err)
	}
	mustWrite(".agentignore", "Secret/\n")
	if _, err := v.ReadNote(ReadNoteParams{Path: "Secret/Note.md"}); err == nil {
		t.Fatalf("Secret/Note.md should be blocked immediately after .agentignore is created")
	}
	if err := os.Remove(filepath.Join(dir, ".agentignore")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.ReadNote(ReadNoteParams{Path: "Secret/Note.md"}); err != nil {
		t.Fatalf("Secret/Note.md should be readable again after .agentignore is removed: %v", err)
	}
}

func TestDailyTemplateAutoAppliedAndFallback(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(".obsidian/daily-notes.json", `{"folder": "daily notes", "template": "daily notes/daily.md"}`)
	mustWrite("daily notes/daily.md", "---\ntype: daily\n---\n# {{date}}\n\n## Log\n")

	v, err := New(dir, Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// ListTemplates surfaces daily_template even when Templates/ is missing.
	tpls, err := v.ListTemplates(ListTemplatesParams{})
	if err != nil {
		t.Fatalf("ListTemplates: %v", err)
	}
	if tpls.DailyTemplate != "daily notes/daily.md" {
		t.Fatalf("DailyTemplate = %q, want daily notes/daily.md", tpls.DailyTemplate)
	}

	// DailyAppend automatically stamps the new daily note using daily notes/daily.md.
	p, err := v.DailyAppend(DailyAppendParams{
		Date:    "2026-12-01",
		Heading: "Log",
		Content: "- Auto-templated entry",
	})
	if err != nil {
		t.Fatalf("DailyAppend: %v", err)
	}
	if p != "daily notes/2026-12-01.md" {
		t.Fatalf("path = %q, want daily notes/2026-12-01.md", p)
	}
	note, err := v.ReadNote(ReadNoteParams{Path: p})
	if err != nil {
		t.Fatalf("ReadNote: %v", err)
	}
	if note.Frontmatter["type"] != "daily" || !strings.Contains(note.Body, "- Auto-templated entry") {
		t.Fatalf("expected auto-applied daily template, got fm=%+v body=%s", note.Frontmatter, note.Body)
	}

	// If daily-notes.json points to a missing template, DailyAppend still succeeds with default header.
	dirMissing := t.TempDir()
	obsDir := filepath.Join(dirMissing, ".obsidian")
	if err := os.MkdirAll(obsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(obsDir, "daily-notes.json"), []byte(`{"folder": "daily", "template": "missing.md"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	v2, err := New(dirMissing, Options{})
	if err != nil {
		t.Fatalf("New missing tpl: %v", err)
	}
	if _, err := v2.DailyAppend(DailyAppendParams{Date: "2026-12-01", Content: "- Still works"}); err != nil {
		t.Fatalf("DailyAppend should fall back gracefully when configured daily template is missing: %v", err)
	}
}
