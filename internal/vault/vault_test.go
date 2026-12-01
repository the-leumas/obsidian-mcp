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
	if _, err := v.ReadNote(ReadNoteParams{Path: "../outside.md", IncludeBacklinks: boolPtr(false)}); !errors.Is(err, ErrOutsideVault) {
		t.Fatalf("expected ErrOutsideVault, got %v", err)
	}
	// Protected dirs
	if _, err := v.ReadNote(ReadNoteParams{Path: ".obsidian/app.json", IncludeBacklinks: boolPtr(false)}); err == nil {
		t.Fatal("expected error reading .obsidian")
	}
	if _, err := v.CreateNote(CreateNoteParams{Path: ".git/pwn.md", Content: "x"}); !errors.Is(err, ErrProtectedPath) {
		t.Fatalf("expected ErrProtectedPath, got %v", err)
	}
	// .agentignore
	if _, err := v.ReadNote(ReadNoteParams{Path: "Private/diary.md", IncludeBacklinks: boolPtr(false)}); !errors.Is(err, ErrIgnoredPath) {
		t.Fatalf("expected ErrIgnoredPath for Private/, got %v", err)
	}
	if _, err := v.ReadNote(ReadNoteParams{Path: "secret-keys.md", IncludeBacklinks: boolPtr(false)}); !errors.Is(err, ErrIgnoredPath) {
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
	if _, err := v.ReadNote(ReadNoteParams{Path: "evil-link.md", IncludeBacklinks: boolPtr(false)}); !errors.Is(err, ErrOutsideVault) {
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
	note, err := v.ReadNote(ReadNoteParams{Path: "Projects/Paragon", IncludeBacklinks: boolPtr(true)})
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
	archNote, err := v.ReadNote(ReadNoteParams{Path: "Architecture.md", IncludeBacklinks: boolPtr(false)})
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

	// A heading section read is line-numbered, and its range says where it came from.
	sec, err := v.ReadNote(ReadNoteParams{Path: "Sub/Target.md", Heading: "Details", IncludeBacklinks: boolPtr(false)})
	if err != nil {
		t.Fatalf("heading section read: %v", err)
	}
	// Body is line-numbered, and the range says where it came from. Numbers are
	// file-relative: this note's five-line frontmatter pushes `## Details` from
	// body line 3 to file line 8.
	if sec.Body != " 8 | ## Details\n 9 | Line A\n10 | " {
		t.Fatalf("unexpected section body: %q", sec.Body)
	}
	if sec.StartLine != 8 || sec.EndLine != 10 || sec.TotalLines != 12 {
		t.Fatalf("unexpected section range: %d..%d of %d", sec.StartLine, sec.EndLine, sec.TotalLines)
	}
	if _, err := v.ReadNote(ReadNoteParams{Path: "Sub/Target.md", Heading: "DoesNotExist"}); err == nil {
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

	// outline_only skips fenced code blocks and keeps real line numbers.
	if _, err := v.CreateNote(CreateNoteParams{
		Path:        "Outline.md",
		Frontmatter: map[string]any{"title": "Outline"},
		Content:     "# Top\n```md\n## NotAHeading\n```\n## RealSection\n",
	}); err != nil {
		t.Fatal(err)
	}
	outline, err := v.ReadNote(ReadNoteParams{Path: "Outline.md", OutlineOnly: true, IncludeBacklinks: boolPtr(false)})
	if err != nil {
		t.Fatalf("outline read: %v", err)
	}
	// Fenced code is not prose, so a heading inside a fence is not an outline entry.
	// Numbers are file-relative, so the three-line frontmatter shifts both headings.
	if !strings.Contains(outline.Body, "4 | # Top") || !strings.Contains(outline.Body, "8 | ## RealSection") {
		t.Fatalf("unexpected outline: %q", outline.Body)
	}
	if strings.Contains(outline.Body, "NotAHeading") {
		t.Fatalf("outline took a heading from inside a code fence: %q", outline.Body)
	}

	// BatchReadNotes reads multiple notes and reports per-item errors cleanly.
	batch, err := v.BatchReadNotes(BatchReadParams{
		Paths:           []string{"Index.md", "DoesNotExist.md"},
		MaxBytesPerNote: 512,
	})
	if err != nil {
		t.Fatalf("BatchReadNotes: %v", err)
	}
	if len(batch) != 2 || batch[0].Note == nil || batch[1].Error == "" {
		t.Fatalf("unexpected BatchReadNotes result: %+v", batch)
	}

	// AuditVault reports counts, and with detail the lists behind them.
	audit, err := v.AuditVault(AuditParams{})
	if err != nil {
		t.Fatalf("AuditVault: %v", err)
	}
	if audit.NoteCount != 3 || audit.BrokenLinkCount != 1 || audit.OrphanCount != 2 {
		t.Fatalf("unexpected audit counts: %+v", audit)
	}
	if len(audit.BrokenLinks) != 0 || len(audit.OrphanNotes) != 0 {
		t.Fatalf("detail lists returned without detail=true: %+v", audit)
	}
	detail, err := v.AuditVault(AuditParams{Detail: true})
	if err != nil {
		t.Fatalf("AuditVault detail: %v", err)
	}
	if len(detail.BrokenLinks) != 1 || detail.BrokenLinks[0].Target != "Missing" {
		t.Fatalf("unexpected broken links: %+v", detail.BrokenLinks)
	}
	if len(detail.OrphanNotes) != 2 {
		t.Fatalf("unexpected orphan notes: %+v", detail.OrphanNotes)
	}

	// VaultContext gathers scored matches, folders, shared tags, and unresolved links.
	ctxRes, err := v.VaultContext(VaultContextParams{Topic: "Target"})
	if err != nil {
		t.Fatalf("VaultContext: %v", err)
	}
	if len(ctxRes.Matches) < 2 || ctxRes.Matches[0].Path != "Sub/Target.md" {
		t.Fatalf("unexpected VaultContext matches: %+v", ctxRes.Matches)
	}

	// RenameTag updates both frontmatter and inline tags.
	if _, err := v.PatchNote(PatchNoteParams{
		Path:    "Outline.md",
		Mode:    "append",
		Content: "Inline #alpha tag\n",
	}); err != nil {
		t.Fatal(err)
	}
	renamed, err := v.RenameTag(RenameTagParams{OldTag: "alpha", NewTag: "gamma"})
	if err != nil || renamed.Count != 3 {
		t.Fatalf("unexpected RenameTag: %+v err=%v", renamed, err)
	}

	// BatchUpdateProperties updates frontmatter across multiple notes.
	batchedProps, err := v.BatchUpdateProperties(BatchUpdatePropertiesParams{
		Paths: []string{"Index.md", "Outline.md"},
		Set:   map[string]any{"reviewed": true},
	})
	if err != nil || len(batchedProps) != 2 || batchedProps[0].Error != "" || batchedProps[1].Error != "" {
		t.Fatalf("unexpected BatchUpdateProperties: %+v err=%v", batchedProps, err)
	}
}

// boolPtr lets a test set an optional *bool without a throwaway variable.
func boolPtr(b bool) *bool { return &b }

// read_note's line numbers must be file-relative, because query_tasks and
// toggle_task both index the raw file. A body-relative read_note hands back
// numbers that cannot be used to locate anything: the caller reads "line 4",
// asks for line 4, and gets a different line — or an error about a line that
// is frontmatter.
func TestReadNoteLineNumbersAreFileRelative(t *testing.T) {
	root := t.TempDir()
	v, err := New(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.CreateNote(CreateNoteParams{
		Path:        "Tasks.md",
		Frontmatter: map[string]any{"tags": []string{"task"}},
		Content:     "# Tasks\n\n- [ ] first\n- [ ] second\n",
	}); err != nil {
		t.Fatal(err)
	}

	// Ground truth from the file itself: the frontmatter is four lines, so
	// "- [ ] first" is file line 5.
	want := 7
	if got := fileLineOf(t, root, "Tasks.md", "- [ ] first"); got != want {
		t.Fatalf("test setup wrong: expected '- [ ] first' on file line %d, got %d", want, got)
	}

	// query_tasks reports file line 5 — the canonical number.
	tasks, err := v.QueryTasks(QueryTasksParams{Status: "all"})
	if err != nil {
		t.Fatalf("QueryTasks: %v", err)
	}
	if len(tasks) != 2 || tasks[0].Line != 7 || tasks[0].Text != "first" {
		t.Fatalf("expected query_tasks to report file line 7 for 'first', got %+v", tasks)
	}

	// read_note must agree: reading line 5 returns that task.
	read, err := v.ReadNote(ReadNoteParams{Path: "Tasks.md", StartLine: 7, EndLine: 7})
	if err != nil {
		t.Fatalf("ReadNote: %v", err)
	}
	if !strings.Contains(read.Body, "- [ ] first") {
		t.Fatalf("read_note line 5 should be the first task, got %q", read.Body)
	}
	if read.TotalLines != 8 {
		t.Fatalf("total_lines should count the whole file (8), got %d", read.TotalLines)
	}

	// The number read_note returns must be usable by toggle_task. Before the fix
	// this round-trip failed: read_note said line 3, toggle_task read line 3 of
	// the file (frontmatter) and reported "not a markdown checkbox task".
	if _, err := v.ToggleTask(ToggleTaskParams{Path: "Tasks.md", Line: 7}); err != nil {
		t.Fatalf("toggle_task on the line read_note reported: %v", err)
	}
	after, err := v.QueryTasks(QueryTasksParams{Status: "all"})
	if err != nil {
		t.Fatalf("QueryTasks after toggle: %v", err)
	}
	if !after[0].Checked {
		t.Fatal("expected the first task to be checked after toggling its file line")
	}

	// Every tool that reports a line number must agree with that same ground
	// truth, or a number from one tool is meaningless in another.
	found := -1
	hits, err := v.SearchVault(SearchParams{Query: "first"})
	if err != nil {
		t.Fatalf("SearchVault: %v", err)
	}
	for _, h := range hits {
		if h.Path == "Tasks.md" && strings.Contains(h.Snippet, "first") {
			found = h.Line
		}
	}
	if found != want {
		t.Fatalf("search_vault reported line %d, expected the ground-truth %d", found, want)
	}
	snippets := true
	ctx, err := v.VaultContext(VaultContextParams{Topic: "first", IncludeSnippets: &snippets})
	if err != nil {
		t.Fatalf("VaultContext: %v", err)
	}
	for _, m := range ctx.Matches {
		for _, s := range m.Snippets {
			if m.Path == "Tasks.md" && strings.Contains(s.Snippet, "first") && s.Line != want {
				t.Fatalf("vault_context reported line %d, expected %d", s.Line, want)
			}
		}
	}

	// Frontmatter lines are addressable by their real file numbers, and asking
	// past the end reports the file's length, not the body's.
	fm, err := v.ReadNote(ReadNoteParams{Path: "Tasks.md", StartLine: 1, EndLine: 2})
	if err != nil {
		t.Fatalf("ReadNote frontmatter range: %v", err)
	}
	if !strings.Contains(fm.Body, "tags:") {
		t.Fatalf("reading file lines 1-2 should show frontmatter, got %q", fm.Body)
	}
	if fm.StartLine != 1 || fm.EndLine != 2 {
		t.Fatalf("frontmatter range should be reported as asked (1..2), got %d..%d", fm.StartLine, fm.EndLine)
	}
	// A range that straddles the boundary shows the body half, not the frontmatter.
	straddle, err := v.ReadNote(ReadNoteParams{Path: "Tasks.md", StartLine: 3, EndLine: 7})
	if err != nil {
		t.Fatalf("ReadNote straddling range: %v", err)
	}
	if !strings.Contains(straddle.Body, "# Tasks") || strings.Contains(straddle.Body, "tags:") {
		t.Fatalf("a straddling range should show the body, got %q", straddle.Body)
	}
	if straddle.StartLine != 5 || straddle.EndLine != 7 {
		t.Fatalf("straddling range should be reported 5..7, got %d..%d", straddle.StartLine, straddle.EndLine)
	}
	if _, err := v.ReadNote(ReadNoteParams{Path: "Tasks.md", StartLine: 99, EndLine: 99}); err == nil {
		t.Fatal("expected an out-of-range error")
	} else if !strings.Contains(err.Error(), "8 lines") {
		t.Fatalf("out-of-range error should report the file's line count, got %v", err)
	}
}

// fileLineOf finds the 1-based file line holding needle, for tests that need
// ground truth from the file itself rather than from the reader under test.
func fileLineOf(t *testing.T, root, rel, needle string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	for i, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, needle) {
			return i + 1
		}
	}
	t.Fatalf("needle %q not found in %s", needle, rel)
	return 0
}
