package vault

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupFeatureVault(t *testing.T) *Vault {
	t.Helper()
	dir := t.TempDir()

	writeFile := func(rel, content string) {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeFile("Projects/Paragon.md", `---
status: active
priority: 1
due: 2026-12-10
tags:
  - mcp
  - gateway
cover: "[[banner.png]]"
---
# Paragon Gateway

Connects [[JSON-RPC]] and [[Tool Registry]].
![[arch.png|500]]
`)

	writeFile("Projects/VaultTools.md", `---
status: active
priority: 2
due: 2026-12-20
tags:
  - mcp
---
# Vault Tools

Uses [[JSON-RPC]] and [[Tool Registry]] for MCP servers.
![diagram](Assets/flow%20chart.pdf)
`)

	writeFile("Projects/ArchiveNote.md", `---
status: archived
priority: 5
---
# Old Project

Links to [[Paragon]].
`)

	writeFile("Notes/JSON-RPC.md", "# JSON-RPC\n\nProtocol spec.\n")
	writeFile("Notes/Tool Registry.md", "# Tool Registry\n\nTool indexing.\n")

	writeFile("Assets/arch.png", "fake-png-bytes")
	writeFile("Assets/banner.png", "fake-banner-bytes")
	writeFile("Assets/flow chart.pdf", "fake-pdf-bytes")
	writeFile("Assets/orphan.jpg", "fake-orphan-bytes")

	writeFile("Templates/Project.md", `---
status: draft
created: {{date}}
owner: {{owner}}
---
# {{title}}

Created at {{time}}.
`)

	writeFile("Templates/Daily.md", `---
type: daily
date: {{date}}
---
# {{date}}

## Log
`)

	v, err := New(dir, Options{DailyFolder: "Daily", TemplatesFolder: "Templates"})
	if err != nil {
		t.Fatalf("New vault: %v", err)
	}
	return v
}

func TestQueryProperties(t *testing.T) {
	v := setupFeatureVault(t)

	res, err := v.QueryProperties(QueryPropertiesParams{
		Where: []PropertyFilter{
			{Key: "status", Op: "eq", Value: "active"},
			{Key: "priority", Op: "lte", Value: 2},
		},
		Select: []string{"status", "priority"},
		SortBy: "property:priority",
	})
	if err != nil {
		t.Fatalf("QueryProperties: %v", err)
	}
	if res.Count != 2 || res.TotalMatched != 2 || res.Truncated {
		t.Fatalf("unexpected counts: %+v", res)
	}
	if res.Notes[0].Path != "Projects/Paragon.md" || res.Notes[1].Path != "Projects/VaultTools.md" {
		t.Fatalf("unexpected sort order: %+v", res.Notes)
	}
	if _, hasDue := res.Notes[0].Properties["due"]; hasDue {
		t.Fatalf("select projection leaked unselected key 'due': %+v", res.Notes[0].Properties)
	}

	// Date comparison + missing operator.
	dueRes, err := v.QueryProperties(QueryPropertiesParams{
		Where: []PropertyFilter{
			{Key: "due", Op: "lt", Value: "2026-12-15"},
		},
	})
	if err != nil {
		t.Fatalf("QueryProperties date: %v", err)
	}
	if dueRes.Count != 1 || dueRes.Notes[0].Path != "Projects/Paragon.md" {
		t.Fatalf("expected only Paragon before 2026-12-15, got %+v", dueRes.Notes)
	}

	missRes, err := v.QueryProperties(QueryPropertiesParams{
		Folder: "Projects",
		Where:  []PropertyFilter{{Key: "due", Op: "missing"}},
	})
	if err != nil {
		t.Fatalf("QueryProperties missing: %v", err)
	}
	if missRes.Count != 1 || missRes.Notes[0].Path != "Projects/ArchiveNote.md" {
		t.Fatalf("expected only ArchiveNote missing due, got %+v", missRes.Notes)
	}

	// Remaining operators: neq, contains, gt, gte, exists.
	opRes, err := v.QueryProperties(QueryPropertiesParams{
		Folder: "Projects",
		Where: []PropertyFilter{
			{Key: "status", Op: "neq", Value: "archived"},
			{Key: "tags", Op: "contains", Value: "gate"},
			{Key: "priority", Op: "gte", Value: 1},
			{Key: "cover", Op: "exists"},
		},
	})
	if err != nil {
		t.Fatalf("QueryProperties neq/contains/gte/exists: %v", err)
	}
	if opRes.Count != 1 || opRes.Notes[0].Path != "Projects/Paragon.md" {
		t.Fatalf("expected only Paragon for neq/contains/gte/exists, got %+v", opRes.Notes)
	}

	gtRes, err := v.QueryProperties(QueryPropertiesParams{
		Folder: "Projects",
		Where:  []PropertyFilter{{Key: "priority", Op: "gt", Value: 2}},
	})
	if err != nil {
		t.Fatalf("QueryProperties gt: %v", err)
	}
	if gtRes.Count != 1 || gtRes.Notes[0].Path != "Projects/ArchiveNote.md" {
		t.Fatalf("expected only ArchiveNote with priority > 2, got %+v", gtRes.Notes)
	}
}

func TestFindRelatedNotes(t *testing.T) {
	v := setupFeatureVault(t)

	res, err := v.FindRelatedNotes(FindRelatedParams{
		Path:          "Projects/Paragon.md",
		ExcludeLinked: true,
	})
	if err != nil {
		t.Fatalf("FindRelatedNotes: %v", err)
	}
	if res.Count == 0 {
		t.Fatalf("expected related notes, got 0")
	}
	top := res.Related[0]
	if top.Path != "Projects/VaultTools.md" {
		t.Fatalf("expected Projects/VaultTools.md as top unlinked related note, got %+v", res.Related)
	}
	if top.AlreadyLinked {
		t.Fatalf("expected AlreadyLinked=false when ExcludeLinked=true")
	}
	if len(top.SharedLinks) != 2 || len(top.SharedTags) != 1 || len(top.Reasons) == 0 {
		t.Fatalf("expected shared links, shared tags, and reasons; got %+v", top)
	}
	// ArchiveNote links directly to Paragon so ExcludeLinked should omit it.
	for _, r := range res.Related {
		if r.Path == "Projects/ArchiveNote.md" {
			t.Fatalf("ArchiveNote should have been excluded by ExcludeLinked=true")
		}
	}
}

func TestListAttachmentsAndAudit(t *testing.T) {
	v := setupFeatureVault(t)

	all, err := v.ListAttachments(ListAttachmentsParams{})
	if err != nil {
		t.Fatalf("ListAttachments all: %v", err)
	}
	if all.Count != 4 {
		t.Fatalf("expected 4 attachments, got %d: %+v", all.Count, all.Attachments)
	}
	for _, a := range all.Attachments {
		if len(a.ReferencedBy) != 0 {
			t.Fatalf("expected ReferencedBy omitted when include_refs=false, got %+v", a)
		}
	}

	unused, err := v.ListAttachments(ListAttachmentsParams{Status: "unused"})
	if err != nil {
		t.Fatalf("ListAttachments unused: %v", err)
	}
	if unused.Count != 1 || unused.Attachments[0].Path != "Assets/orphan.jpg" {
		t.Fatalf("expected only Assets/orphan.jpg unused, got %+v", unused.Attachments)
	}

	// Query a specific attachment with include_refs=true (tests URL-decoded markdown link).
	pdf, err := v.ListAttachments(ListAttachmentsParams{
		Query:       "flow chart",
		IncludeRefs: true,
	})
	if err != nil {
		t.Fatalf("ListAttachments query: %v", err)
	}
	if pdf.Count != 1 || pdf.Attachments[0].RefCount != 1 || pdf.Attachments[0].ReferencedBy[0] != "Projects/VaultTools.md" {
		t.Fatalf("expected VaultTools.md referencing flow chart.pdf, got %+v", pdf.Attachments)
	}

	// AuditVault should report attachment counts and unused list when detail=true.
	audit, err := v.AuditVault(AuditParams{Detail: true})
	if err != nil {
		t.Fatalf("AuditVault: %v", err)
	}
	if audit.AttachmentCount != 4 || audit.UnusedAttachmentCount != 1 {
		t.Fatalf("unexpected audit attachment counts: %+v", audit)
	}
	if len(audit.UnusedAttachments) != 1 || audit.UnusedAttachments[0].Path != "Assets/orphan.jpg" {
		t.Fatalf("unexpected audit unused attachments: %+v", audit.UnusedAttachments)
	}
}

func TestTemplatesCreateAndDailyAppend(t *testing.T) {
	v := setupFeatureVault(t)

	tpls, err := v.ListTemplates(ListTemplatesParams{})
	if err != nil {
		t.Fatalf("ListTemplates: %v", err)
	}
	if tpls.Count != 2 {
		t.Fatalf("expected 2 templates, got %+v", tpls)
	}

	created, err := v.CreateNote(CreateNoteParams{
		Path:         "Projects/NewInit.md",
		Template:     "Project",
		TemplateVars: map[string]string{"owner": "Sam"},
		Frontmatter:  map[string]any{"priority": 1},
		Content:      "Extra notes.",
	})
	if err != nil {
		t.Fatalf("CreateNote with template: %v", err)
	}
	note, err := v.ReadNote(ReadNoteParams{Path: created})
	if err != nil {
		t.Fatalf("ReadNote: %v", err)
	}
	if note.Frontmatter["owner"] != "Sam" || note.Frontmatter["status"] != "draft" || note.Frontmatter["priority"] != 1 {
		t.Fatalf("unexpected merged frontmatter: %+v", note.Frontmatter)
	}
	if !strings.Contains(note.Body, "# NewInit") || !strings.Contains(note.Body, "Extra notes.") {
		t.Fatalf("unexpected rendered body: %s", note.Body)
	}

	dailyPath, err := v.DailyAppend(DailyAppendParams{
		Date:     "2026-12-01",
		Heading:  "Log",
		Template: "Daily",
		Content:  "- Shipped new tools",
	})
	if err != nil {
		t.Fatalf("DailyAppend with template: %v", err)
	}
	daily, err := v.ReadNote(ReadNoteParams{Path: dailyPath})
	if err != nil {
		t.Fatalf("ReadNote daily: %v", err)
	}
	if daily.Frontmatter["type"] != "daily" || !strings.Contains(daily.Body, "- Shipped new tools") {
		t.Fatalf("unexpected daily note: fm=%+v body=%s", daily.Frontmatter, daily.Body)
	}
}

func TestExpectedHashOptimisticConcurrency(t *testing.T) {
	v := setupFeatureVault(t)

	note, err := v.ReadNote(ReadNoteParams{Path: "Notes/JSON-RPC.md"})
	if err != nil {
		t.Fatalf("ReadNote: %v", err)
	}

	// Wrong hash should fail and leave file untouched.
	if _, err := v.PatchNote(PatchNoteParams{
		Path:         "Notes/JSON-RPC.md",
		Mode:         "append",
		Content:      "- [ ] Should not land\n",
		ExpectedHash: "00000000000000000000000000000000",
	}); err == nil || !strings.Contains(err.Error(), "hash mismatch") {
		t.Fatalf("expected hash mismatch error, got %v", err)
	}

	// Right hash should succeed and return new ContentHash.
	pr, err := v.PatchNote(PatchNoteParams{
		Path:         "Notes/JSON-RPC.md",
		Mode:         "append",
		Content:      "- [ ] Verify hash chaining\n",
		ExpectedHash: note.ContentHash,
	})
	if err != nil {
		t.Fatalf("PatchNote with valid hash: %v", err)
	}
	if pr.ContentHash == "" || pr.ContentHash == note.ContentHash {
		t.Fatalf("expected updated content_hash, got %q (old %q)", pr.ContentHash, note.ContentHash)
	}

	// Chain update_properties using the returned ContentHash.
	ur, err := v.UpdatePropertiesWithHash(UpdatePropertiesParams{
		Path:         "Notes/JSON-RPC.md",
		Set:          map[string]any{"reviewed": true},
		ExpectedHash: pr.ContentHash,
	})
	if err != nil {
		t.Fatalf("UpdatePropertiesWithHash: %v", err)
	}
	if ur.ContentHash == "" || ur.ContentHash == pr.ContentHash {
		t.Fatalf("expected new content_hash after UpdatePropertiesWithHash")
	}

	// Stale hash on ToggleTask should fail.
	if _, err := v.ToggleTask(ToggleTaskParams{
		Path:         "Notes/JSON-RPC.md",
		Line:         7,
		ExpectedHash: pr.ContentHash, // stale after UpdateProperties
	}); err == nil || !strings.Contains(err.Error(), "hash mismatch") {
		t.Fatalf("expected hash mismatch on ToggleTask, got %v", err)
	}

	// BatchPatchNotes isolates a stale expected_hash failure without blocking a valid edit.
	otherNote, err := v.ReadNote(ReadNoteParams{Path: "Notes/Tool Registry.md"})
	if err != nil {
		t.Fatalf("ReadNote Tool Registry: %v", err)
	}
	batchRes, err := v.BatchPatchNotes(BatchPatchParams{
		Edits: []BatchPatchEdit{
			{Path: "Notes/JSON-RPC.md", Mode: "append", Content: "nope\n", ExpectedHash: "badhash"},
			{Path: "Notes/Tool Registry.md", Mode: "append", Content: "ok\n", ExpectedHash: otherNote.ContentHash},
		},
	})
	if err != nil {
		t.Fatalf("BatchPatchNotes: %v", err)
	}
	if len(batchRes) != 2 || !strings.Contains(batchRes[0].Error, "hash mismatch") || batchRes[1].Error != "" || batchRes[1].ContentHash == "" {
		t.Fatalf("unexpected batch expected_hash results: %+v", batchRes)
	}
}

func TestGraphDepthAndTraceLinkPath(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, body string) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("A.md", "Links to [[B]].\n")
	mustWrite("B.md", "Links to [[C]].\n")
	mustWrite("C.md", "Links to [[D]].\n")
	mustWrite("D.md", "Leaf node.\n")
	mustWrite("Island.md", "Disconnected.\n")

	v, err := New(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}

	g2, err := v.GraphNeighborsWithDepth("A.md", 2)
	if err != nil {
		t.Fatalf("GraphNeighborsWithDepth: %v", err)
	}
	if g2.Depth != 2 || len(g2.SecondHopNeighbors) != 1 || g2.SecondHopNeighbors[0] != "C.md" {
		t.Fatalf("expected 2-hop neighbor [C.md], got %+v", g2)
	}

	tr, err := v.TraceLinkPath(TraceLinkPathParams{From: "A", To: "D"})
	if err != nil {
		t.Fatalf("TraceLinkPath: %v", err)
	}
	if !tr.Found || tr.Hops != 3 || strings.Join(tr.Path, "->") != "A.md->B.md->C.md->D.md" {
		t.Fatalf("unexpected trace result: %+v", tr)
	}

	// Directed reverse search D -> A should not find a path, while undirected should.
	trRevDir, err := v.TraceLinkPath(TraceLinkPathParams{From: "D", To: "A", Directed: true})
	if err != nil || trRevDir.Found {
		t.Fatalf("expected directed D->A not found, got %+v err=%v", trRevDir, err)
	}
	trRevUndir, err := v.TraceLinkPath(TraceLinkPathParams{From: "D", To: "A", Directed: false})
	if err != nil || !trRevUndir.Found || trRevUndir.Hops != 3 {
		t.Fatalf("expected undirected D->A found in 3 hops, got %+v err=%v", trRevUndir, err)
	}

	trNone, err := v.TraceLinkPath(TraceLinkPathParams{From: "A", To: "Island"})
	if err != nil || trNone.Found {
		t.Fatalf("expected A->Island not found, got %+v err=%v", trNone, err)
	}
}

func TestFindDuplicateNotes(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, body string) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	baseText := "The Paragon MCP gateway connects local and remote coding agents to multiple upstream servers with structured permissions and zero runtime dependencies across every platform."
	nearText := "The Paragon MCP gateway connects local and remote coding agents to multiple upstream servers with structured permissions and zero runtime dependencies across Linux and macOS."
	diffText := "Sourdough bread requires flour, water, salt, and patience during bulk fermentation before baking in a preheated Dutch oven."

	mustWrite("Notes/One.md", baseText)
	mustWrite("Notes/OneCopy.md", "---\ntitle: Copy\n---\n"+baseText)
	mustWrite("Notes/Near.md", nearText)
	mustWrite("Notes/Bread.md", diffText)
	mustWrite("Notes/Stub.md", "Too short.")

	v, err := New(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}

	res, err := v.FindDuplicateNotes(FindDuplicatesParams{Threshold: 0.7})
	if err != nil {
		t.Fatalf("FindDuplicateNotes: %v", err)
	}
	if res.Count < 2 {
		t.Fatalf("expected exact + near duplicate pairs, got %+v", res)
	}
	if res.Pairs[0].Kind != "exact" || res.Pairs[0].Similarity != 1.0 {
		t.Fatalf("expected first pair to be exact duplicate, got %+v", res.Pairs[0])
	}
	foundNear := false
	for _, p := range res.Pairs {
		if p.Kind == "near" && (p.PathA == "Notes/Near.md" || p.PathB == "Notes/Near.md") {
			foundNear = true
		}
		if p.PathA == "Notes/Bread.md" || p.PathB == "Notes/Bread.md" {
			t.Fatalf("unrelated Bread.md should not be flagged as duplicate: %+v", p)
		}
	}
	if !foundNear {
		t.Fatalf("expected Near.md near-duplicate pair, got %+v", res.Pairs)
	}
}

func TestCreateFolder(t *testing.T) {
	v, err := New(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}

	res, err := v.CreateFolder(CreateFolderParams{
		Paths: []string{
			"01_Projects/Novel/Characters/Main",
			"02_Areas",
			"03_Resources",
		},
	})
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	if len(res.Created) != 3 || len(res.AlreadyExisted) != 0 {
		t.Fatalf("unexpected CreateFolder result: %+v", res)
	}

	// Idempotent second call reports already_existed.
	res2, err := v.CreateFolder(CreateFolderParams{Path: "02_Areas"})
	if err != nil {
		t.Fatalf("CreateFolder idempotent: %v", err)
	}
	if len(res2.Created) != 0 || len(res2.AlreadyExisted) != 1 || res2.AlreadyExisted[0] != "02_Areas" {
		t.Fatalf("expected 02_Areas already_existed, got %+v", res2)
	}

	// Guardrail: protected directory rejected.
	if _, err := v.CreateFolder(CreateFolderParams{Path: ".obsidian/hack"}); err == nil {
		t.Fatalf("expected protected .obsidian folder creation to be rejected")
	}
}
