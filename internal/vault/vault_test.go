package vault

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupTestVault(t *testing.T) (*Vault, string) {
	t.Helper()
	dir := t.TempDir()
	// Protected directories that must be blocked.
	if err := os.MkdirAll(filepath.Join(dir, ".obsidian"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".obsidian", "app.json"), []byte(`{"secret":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".agentignore"), []byte("Private/\nsecret-*.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "Private"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Private", "diary.md"), []byte("top secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret-keys.md"), []byte("api keys"), 0o644); err != nil {
		t.Fatal(err)
	}

	v, err := New(dir, Options{DailyFolder: "Daily"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return v, dir
}

func TestGuardrails(t *testing.T) {
	v, dir := setupTestVault(t)

	// Path traversal
	if _, err := v.ReadNote("../outside.md", false); !errors.Is(err, ErrOutsideVault) {
		t.Fatalf("expected ErrOutsideVault, got %v", err)
	}
	// Protected dirs
	if _, err := v.ReadNote(".obsidian/app.json", false); err == nil {
		t.Fatal("expected error reading .obsidian")
	}
	if _, err := v.CreateNote(CreateNoteParams{Path: ".git/pwn.md", Content: "x"}); !errors.Is(err, ErrProtectedPath) {
		t.Fatalf("expected ErrProtectedPath, got %v", err)
	}
	// .agentignore
	if _, err := v.ReadNote("Private/diary.md", false); !errors.Is(err, ErrIgnoredPath) {
		t.Fatalf("expected ErrIgnoredPath for Private/, got %v", err)
	}
	if _, err := v.ReadNote("secret-keys.md", false); !errors.Is(err, ErrIgnoredPath) {
		t.Fatalf("expected ErrIgnoredPath for secret-*.md, got %v", err)
	}

	// Symlink escape
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "escape.md")
	if err := os.WriteFile(outsideFile, []byte("escaped"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "evil-link.md")
	if err := os.Symlink(outsideFile, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := v.ReadNote("evil-link.md", false); !errors.Is(err, ErrOutsideVault) {
		t.Fatalf("expected ErrOutsideVault for symlink escape, got %v", err)
	}
}

func TestVaultReadWriteWorkflow(t *testing.T) {
	v, _ := setupTestVault(t)

	// Create notes
	created, err := v.CreateNote(CreateNoteParams{
		Path:        "Projects/Paragon",
		Frontmatter: map[string]any{"status": "active", "tags": []string{"mcp", "go"}},
		Content:     "# Paragon\n\n## Tasks\n- [ ] Ship Obsidian MCP\n- [x] Fix VAPID\n\nSee [[Architecture]] and [[MissingNote]].\n",
	})
	if err != nil {
		t.Fatalf("CreateNote: %v", err)
	}
	if created != "Projects/Paragon.md" {
		t.Fatalf("unexpected created path: %s", created)
	}
	if _, err := v.CreateNote(CreateNoteParams{Path: "Projects/Paragon", Content: "dup"}); err == nil {
		t.Fatal("expected overwrite protection error")
	}

	if _, err := v.CreateNote(CreateNoteParams{
		Path:    "Architecture.md",
		Content: "# Architecture\n\nLinks back to [[Projects/Paragon|Paragon Gateway]] #design\n",
	}); err != nil {
		t.Fatalf("CreateNote Architecture: %v", err)
	}

	// Read note + backlinks + tags
	note, err := v.ReadNote("Projects/Paragon", true)
	if err != nil {
		t.Fatalf("ReadNote: %v", err)
	}
	if len(note.Backlinks) != 1 || note.Backlinks[0] != "Architecture.md" {
		t.Fatalf("unexpected backlinks: %v", note.Backlinks)
	}
	if len(note.Tags) != 2 {
		t.Fatalf("unexpected tags: %v", note.Tags)
	}

	// Graph neighbors
	graph, err := v.GraphNeighbors("Projects/Paragon.md")
	if err != nil {
		t.Fatalf("GraphNeighbors: %v", err)
	}
	if len(graph.OutgoingLinks) != 1 || graph.OutgoingLinks[0] != "Architecture.md" {
		t.Fatalf("unexpected outgoing: %v", graph.OutgoingLinks)
	}
	if len(graph.UnresolvedLinks) != 1 || graph.UnresolvedLinks[0] != "MissingNote" {
		t.Fatalf("unexpected unresolved: %v", graph.UnresolvedLinks)
	}

	// Search (should skip Private/diary.md)
	matches, err := v.SearchVault(SearchParams{Query: "secret"})
	if err != nil {
		t.Fatalf("SearchVault: %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("expected 0 matches from ignored files, got %v", matches)
	}

	// Query and toggle task
	tasks, err := v.QueryTasks(QueryTasksParams{Status: "todo"})
	if err != nil {
		t.Fatalf("QueryTasks: %v", err)
	}
	if len(tasks) != 1 || tasks[0].Text != "Ship Obsidian MCP" {
		t.Fatalf("unexpected todo tasks: %v", tasks)
	}
	toggled, err := v.ToggleTask(ToggleTaskParams{Path: tasks[0].Path, Line: tasks[0].Line})
	if err != nil || !toggled.Checked {
		t.Fatalf("ToggleTask failed: %+v err=%v", toggled, err)
	}

	// Patch heading & update properties
	if _, err := v.PatchNote(PatchNoteParams{
		Path:    "Projects/Paragon.md",
		Mode:    "append_heading",
		Heading: "Tasks",
		Content: "- [ ] Add CLI bridge",
	}); err != nil {
		t.Fatalf("PatchNote append_heading: %v", err)
	}
	props, err := v.UpdateProperties(UpdatePropertiesParams{
		Path:   "Projects/Paragon.md",
		Set:    map[string]any{"priority": "high"},
		Remove: []string{"status"},
	})
	if err != nil {
		t.Fatalf("UpdateProperties: %v", err)
	}
	if props["priority"] != "high" || props["status"] != nil {
		t.Fatalf("unexpected updated props: %v", props)
	}

	// Daily append
	dailyPath, err := v.DailyAppend(DailyAppendParams{
		Date:    "2026-11-29",
		Heading: "Log",
		Content: "- Built standalone obsidian-mcp",
	})
	if err != nil || dailyPath != "Daily/2026-11-29.md" {
		t.Fatalf("DailyAppend: path=%s err=%v", dailyPath, err)
	}

	// Move note with wikilink rewrite
	moved, err := v.MoveNote("Projects/Paragon.md", "Projects/ParagonGateway.md", true)
	if err != nil {
		t.Fatalf("MoveNote: %v", err)
	}
	if len(moved.UpdatedLinks) != 1 || moved.UpdatedLinks[0] != "Architecture.md" {
		t.Fatalf("expected Architecture.md link rewrite, got %v", moved.UpdatedLinks)
	}
	archNote, err := v.ReadNote("Architecture.md", false)
	if err != nil || !strings.Contains(archNote.Body, "[[Projects/ParagonGateway|Paragon Gateway]]") {
		t.Fatalf("wikilink not rewritten cleanly: %s", archNote.Body)
	}

	// Soft-delete to .trash
	trashed, err := v.TrashNote("Daily/2026-11-29.md")
	if err != nil || !strings.HasPrefix(trashed.TrashedTo, ".trash/") {
		t.Fatalf("TrashNote failed: %+v err=%v", trashed, err)
	}
}

func TestGraphDeduplicationHeadingReadAndListings(t *testing.T) {
	v, err := New(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := v.CreateNote(CreateNoteParams{
		Path:        "Sub/Target.md",
		Frontmatter: map[string]any{"tags": []string{"alpha", "beta"}},
		Content:     "# Target\n\n## Details\nLine A\n\n## Next\nLine B\n",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.CreateNote(CreateNoteParams{
		Path:        "Index.md",
		Frontmatter: map[string]any{"tags": []string{"alpha"}},
		Content:     "See [[Target]], [[Sub/Target]], [[Target#Details]], and [[Missing]].\n",
	}); err != nil {
		t.Fatal(err)
	}

	// GraphNeighbors deduplicates multiple links resolving to the same target.
	gn, err := v.GraphNeighbors("Index.md")
	if err != nil {
		t.Fatalf("GraphNeighbors: %v", err)
	}
	if len(gn.OutgoingLinks) != 1 || gn.OutgoingLinks[0] != "Sub/Target.md" {
		t.Fatalf("expected deduplicated OutgoingLinks [Sub/Target.md], got %v", gn.OutgoingLinks)
	}
	if len(gn.UnresolvedLinks) != 1 || gn.UnresolvedLinks[0] != "Missing" {
		t.Fatalf("expected UnresolvedLinks [Missing], got %v", gn.UnresolvedLinks)
	}

	// ReadNoteSection returns only the requested heading section.
	sec, err := v.ReadNoteSection("Sub/Target.md", "Details", false)
	if err != nil {
		t.Fatalf("ReadNoteSection: %v", err)
	}
	if sec.Body != "## Details\nLine A\n" {
		t.Fatalf("unexpected section body: %q", sec.Body)
	}
	if _, err := v.ReadNoteSection("Sub/Target.md", "DoesNotExist", false); err == nil {
		t.Fatal("expected error for missing heading")
	}

	// ListTags counts tags across notes.
	tags, err := v.ListTags("")
	if err != nil {
		t.Fatalf("ListTags: %v", err)
	}
	if len(tags) != 2 || tags[0].Tag != "alpha" || tags[0].Count != 2 {
		t.Fatalf("unexpected ListTags result: %+v", tags)
	}

	// ListFolders returns folders with note counts.
	folders, err := v.ListFolders("")
	if err != nil {
		t.Fatalf("ListFolders: %v", err)
	}
	if len(folders) != 2 || folders[0].Path != "." || folders[1].Path != "Sub" {
		t.Fatalf("unexpected ListFolders result: %+v", folders)
	}
}
