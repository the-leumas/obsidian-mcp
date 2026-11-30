package vault

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These tests cover the behaviours that make a reading citable and an edit
// honest: line numbers that mean what they say, a hash that detects drift, and
// a refusal instead of a silent edit when a patch is ambiguous.

func TestReadNoteIsCitable(t *testing.T) {
	v, _ := setupTestVault(t)
	const body = "alpha\nbeta\ngamma\ndelta\nepsilon\n"
	if err := os.WriteFile(filepath.Join(v.Guard().Root(), "Doc.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	note, err := v.ReadNote(ReadNoteParams{Path: "Doc.md", IncludeBacklinks: boolPtr(false)})
	if err != nil {
		t.Fatalf("ReadNote: %v", err)
	}
	if note.TotalLines != 5 {
		t.Fatalf("total_lines = %d, want 5", note.TotalLines)
	}
	if note.StartLine != 1 || note.EndLine != 5 {
		t.Fatalf("range = %d..%d, want 1..5", note.StartLine, note.EndLine)
	}
	want := " 1 | alpha\n 2 | beta\n 3 | gamma\n 4 | delta\n 5 | epsilon"
	if note.Body != want {
		t.Fatalf("body =\n%q\nwant\n%q", note.Body, want)
	}
	if note.ContentHash == "" {
		t.Fatal("content_hash is empty; a reading cannot be verified")
	}
	if note.Truncated {
		t.Fatal("a five-line note should not truncate at the default budget")
	}

	// Each line carries its own number, so "lines 2-3" is checkable.
	for i, line := range strings.Split(note.Body, "\n") {
		wantPrefix := " " + string(rune('1'+i)) + " | "
		if i >= 5 {
			break
		}
		if !strings.HasPrefix(line, wantPrefix) {
			t.Fatalf("line %d lost its number: %q", i+1, line)
		}
	}
}

func TestReadNoteLineRangeNarrowsWithinAHeading(t *testing.T) {
	v, _ := setupTestVault(t)
	note := "# Title\n\n## Section\n\none\ntwo\nthree\n\n## Other\n\nfour\n"
	if err := os.WriteFile(filepath.Join(v.Guard().Root(), "Doc.md"), []byte(note), 0o644); err != nil {
		t.Fatal(err)
	}

	whole, err := v.ReadNote(ReadNoteParams{Path: "Doc.md", IncludeBacklinks: boolPtr(false)})
	if err != nil {
		t.Fatalf("ReadNote: %v", err)
	}
	if whole.StartLine != 1 || whole.EndLine != whole.TotalLines {
		t.Fatalf("whole-note range = %d..%d, want 1..%d", whole.StartLine, whole.EndLine, whole.TotalLines)
	}

	rangeRead, err := v.ReadNote(ReadNoteParams{Path: "Doc.md", StartLine: 5, EndLine: 7, IncludeBacklinks: boolPtr(false)})
	if err != nil {
		t.Fatalf("ReadNote range: %v", err)
	}
	if rangeRead.Body != " 5 | one\n 6 | two\n 7 | three" {
		t.Fatalf("range body = %q", rangeRead.Body)
	}

	// An explicit range narrows inside a heading section rather than defeating it.
	section, err := v.ReadNote(ReadNoteParams{Path: "Doc.md", Heading: "Section", StartLine: 6, EndLine: 7, IncludeBacklinks: boolPtr(false)})
	if err != nil {
		t.Fatalf("ReadNote section: %v", err)
	}
	if section.Body != " 6 | two\n 7 | three" {
		t.Fatalf("section+range body = %q", section.Body)
	}
	if section.StartLine != 6 || section.EndLine != 7 {
		t.Fatalf("section range = %d..%d, want 6..7", section.StartLine, section.EndLine)
	}
}

func TestReadNoteTruncationIsLineAligned(t *testing.T) {
	v, _ := setupTestVault(t)
	// Ten lines of 20 bytes each; a 100-byte budget must hold whole lines only.
	var sb strings.Builder
	for i := 0; i < 10; i++ {
		sb.WriteString("0123456789ABCDEFGHIJ\n")
	}
	if err := os.WriteFile(filepath.Join(v.Guard().Root(), "Doc.md"), []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	note, err := v.ReadNote(ReadNoteParams{Path: "Doc.md", MaxBytes: 100, IncludeBacklinks: boolPtr(false)})
	if err != nil {
		t.Fatalf("ReadNote: %v", err)
	}
	if !note.Truncated {
		t.Fatal("expected truncation at max_bytes=100")
	}
	// Every returned line is complete, and EndLine names the last one included.
	lines := strings.Split(note.Body, "\n")
	for _, line := range lines {
		if line == "" {
			continue
		}
		if !strings.HasSuffix(line, "0123456789ABCDEFGHIJ") {
			t.Fatalf("truncation split a line: %q", line)
		}
	}
	if note.EndLine != len(lines) {
		t.Fatalf("end_line = %d, want %d", note.EndLine, len(lines))
	}
	if note.EndLine >= note.TotalLines {
		t.Fatalf("end_line = %d should be short of total %d", note.EndLine, note.TotalLines)
	}
}

func TestContentHashDetectsDrift(t *testing.T) {
	v, _ := setupTestVault(t)
	if err := os.WriteFile(filepath.Join(v.Guard().Root(), "Doc.md"), []byte("first\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := v.ReadNote(ReadNoteParams{Path: "Doc.md", IncludeBacklinks: boolPtr(false)})
	if err != nil {
		t.Fatal(err)
	}
	after, err := v.ReadNote(ReadNoteParams{Path: "Doc.md", IncludeBacklinks: boolPtr(false)})
	if err != nil {
		t.Fatal(err)
	}
	if before.ContentHash != after.ContentHash {
		t.Fatal("hash changed between two reads of an unchanged note")
	}

	if _, err := v.PatchNote(PatchNoteParams{Path: "Doc.md", Mode: "append", Content: "second\n"}); err != nil {
		t.Fatalf("PatchNote: %v", err)
	}
	later, err := v.ReadNote(ReadNoteParams{Path: "Doc.md", IncludeBacklinks: boolPtr(false)})
	if err != nil {
		t.Fatal(err)
	}
	if later.ContentHash == before.ContentHash {
		t.Fatal("hash did not change after the note was written")
	}
}

func TestReadNoteOutlineOnlyReturnsHeadings(t *testing.T) {
	v, _ := setupTestVault(t)
	body := "# Top\n\nprose\n\n## Child\n\nmore prose\n\n### Grandchild\n"
	if err := os.WriteFile(filepath.Join(v.Guard().Root(), "Doc.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	note, err := v.ReadNote(ReadNoteParams{Path: "Doc.md", OutlineOnly: true, IncludeBacklinks: boolPtr(false)})
	if err != nil {
		t.Fatalf("ReadNote outline: %v", err)
	}
	if !strings.Contains(note.Body, "1 | # Top") ||
		!strings.Contains(note.Body, "5 | ## Child") ||
		!strings.Contains(note.Body, "9 | ### Grandchild") {
		t.Fatalf("outline missing headings or numbers: %q", note.Body)
	}
	if strings.Contains(note.Body, "prose") {
		t.Fatalf("outline_only returned body prose: %q", note.Body)
	}
}

func TestReadNoteRejectsOutOfRangeLine(t *testing.T) {
	v, _ := setupTestVault(t)
	if err := os.WriteFile(filepath.Join(v.Guard().Root(), "Doc.md"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := v.ReadNote(ReadNoteParams{Path: "Doc.md", StartLine: 99})
	if err == nil || !strings.Contains(err.Error(), "past the end") {
		t.Fatalf("expected an out-of-range error, got %v", err)
	}
}

/* ------------------------------------------------------------------------- */

func TestPatchReplaceTextRefusesAnAmbiguousMatch(t *testing.T) {
	v, _ := setupTestVault(t)
	body := "value = 1\nvalue = 2\n"
	if err := os.WriteFile(filepath.Join(v.Guard().Root(), "Doc.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := v.PatchNote(PatchNoteParams{Path: "Doc.md", Mode: "replace_text", OldText: "value", Content: "n"})
	if err == nil {
		t.Fatal("an ambiguous match was applied instead of refused")
	}
	// The error must name the lines, or the caller cannot disambiguate.
	if !strings.Contains(err.Error(), "lines 1, 2") {
		t.Fatalf("error does not name the matching lines: %v", err)
	}
	// And the file must be untouched.
	raw, rErr := os.ReadFile(filepath.Join(v.Guard().Root(), "Doc.md"))
	if rErr != nil {
		t.Fatal(rErr)
	}
	if string(raw) != body {
		t.Fatalf("a refused patch changed the file: %q", raw)
	}
}

func TestPatchReplaceTextReportsWhatItReplaced(t *testing.T) {
	v, _ := setupTestVault(t)
	if err := os.WriteFile(filepath.Join(v.Guard().Root(), "Doc.md"), []byte("a\nb\na\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// replace_all=false must refuse; see the ambiguity test above.
	if _, err := v.PatchNote(PatchNoteParams{Path: "Doc.md", Mode: "replace_text", OldText: "a", Content: "z"}); err == nil {
		t.Fatal("ambiguous match without replace_all should be refused")
	}

	all, err := v.PatchNote(PatchNoteParams{Path: "Doc.md", Mode: "replace_text", OldText: "a", Content: "z", ReplaceAll: true})
	if err != nil {
		t.Fatalf("PatchNote: %v", err)
	}
	if all.Replaced != 2 {
		t.Fatalf("replaced = %d, want 2", all.Replaced)
	}

	raw, _ := os.ReadFile(filepath.Join(v.Guard().Root(), "Doc.md"))
	if string(raw) != "z\nb\nz\n" {
		t.Fatalf("unexpected file after replace_all: %q", raw)
	}
}

func TestPatchAppendReportsOneOccurrence(t *testing.T) {
	v, _ := setupTestVault(t)
	if err := os.WriteFile(filepath.Join(v.Guard().Root(), "Doc.md"), []byte("body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := v.PatchNote(PatchNoteParams{Path: "Doc.md", Mode: "append", Content: "more\n"})
	if err != nil {
		t.Fatalf("PatchNote: %v", err)
	}
	if r.Replaced != 1 {
		t.Fatalf("replaced = %d, want 1", r.Replaced)
	}
	if r.Path != "Doc.md" {
		t.Fatalf("path = %q", r.Path)
	}
}

/* ------------------------------------------------------------------------- */

func TestBatchPatchNotesIsolatesFailures(t *testing.T) {
	v, _ := setupTestVault(t)
	for _, p := range []string{"A.md", "B.md"} {
		if err := os.WriteFile(filepath.Join(v.Guard().Root(), p), []byte("start\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(v.Guard().Root(), "Ambiguous.md"), []byte("x\nx\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := v.BatchPatchNotes(BatchPatchParams{Edits: []BatchPatchEdit{
		{Path: "A.md", Mode: "append", Content: "one\n"},
		{Path: "Ambiguous.md", Mode: "replace_text", OldText: "x", Content: "y", ReplaceAll: false},
		{Path: "B.md", Mode: "append", Content: "two\n"},
		{Path: "Missing.md", Mode: "append", Content: "never\n"},
	}})
	if err != nil {
		t.Fatalf("BatchPatchNotes: %v", err)
	}
	if len(out) != 4 {
		t.Fatalf("got %d results, want 4", len(out))
	}
	if out[0].Error != "" || out[2].Error != "" {
		t.Fatalf("edits that should have succeeded failed: %+v", out)
	}
	if out[1].Error == "" || !strings.Contains(out[1].Error, "lines 1, 2") {
		t.Fatalf("ambiguous edit did not report its lines: %+v", out[1])
	}
	if out[3].Error == "" {
		t.Fatal("a missing note should report an error, not succeed")
	}
	// The failure did not block the edit after it.
	raw, _ := os.ReadFile(filepath.Join(v.Guard().Root(), "B.md"))
	if string(raw) != "start\ntwo\n" {
		t.Fatalf("B.md was not patched after an earlier failure: %q", raw)
	}
}

func TestBatchPatchNotesBoundsItsInput(t *testing.T) {
	v, _ := setupTestVault(t)
	edits := make([]BatchPatchEdit, MaxBatchPatches+1)
	_, err := v.BatchPatchNotes(BatchPatchParams{Edits: edits})
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum") {
		t.Fatalf("expected a bound, got %v", err)
	}
}

/* ------------------------------------------------------------------------- */

func TestSearchRanksRelevanceBeforeLimit(t *testing.T) {
	v, _ := setupTestVault(t)
	// The relevant note sorts last alphabetically, so walk order would hide it.
	must := func(p, body string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(v.Guard().Root(), p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(v.Guard().Root(), p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must("Alpha.md", "# Notes\n\nnothing here at all\n")
	must("Beta.md", "# Notes\n\nnothing here at all\n")
	must("Charlie.md", "# Notes\n\nnothing here at all\n")
	must("Zeta/Gateway.md", "# Paragon Gateway\n\nThe gateway is the tool plane. Paragon Gateway again.\n\nThe gateway owns policy.\n")

	hit, err := v.SearchVault(SearchParams{Query: "gateway", Limit: 2})
	if err != nil {
		t.Fatalf("SearchVault: %v", err)
	}
	if len(hit) != 2 {
		t.Fatalf("got %d hits, want 2", len(hit))
	}
	if hit[0].Path != "Zeta/Gateway.md" {
		t.Fatalf("best match ranked %d: %s", 1, hit[0].Path)
	}
	// A hit stays verifiable: it carries the hash of the file it came from.
	if hit[0].ContentHash == "" {
		t.Fatal("search hit has no content_hash")
	}
}
