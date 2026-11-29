package vault

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	readExts  = []string{".md", ".canvas", ".base"}
	writeExts = []string{".md"}
	taskRe    = regexp.MustCompile(`^(\s*[-*+]\s+\[)([ xX])(\]\s*)(.*)$`)
	headingRe = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*#*\s*$`)
)

// Options configures optional vault conventions.
type Options struct {
	DailyFolder string // e.g. "Daily" or "" for vault root
	DailyFormat string // Go time layout, default "2006-01-02"
}

// Vault provides guarded read/write operations on an Obsidian vault.
type Vault struct {
	guard *Guard
	opts  Options
}

func New(vaultRoot string, opts Options) (*Vault, error) {
	g, err := NewGuard(vaultRoot)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.DailyFormat) == "" {
		opts.DailyFormat = "2006-01-02"
	}
	return &Vault{guard: g, opts: opts}, nil
}

func (v *Vault) Guard() *Guard { return v.guard }

/* ------------------------------------------------------------------------- *
 * Read-Only Operations
 * ------------------------------------------------------------------------- */

type SearchMatch struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Snippet string `json:"snippet"`
}

type SearchParams struct {
	Query         string `json:"query"`
	Folder        string `json:"folder,omitempty"`
	Tag           string `json:"tag,omitempty"`
	Regex         bool   `json:"regex,omitempty"`
	CaseSensitive bool   `json:"case_sensitive,omitempty"`
	Limit         int    `json:"limit,omitempty"`
}

func (v *Vault) SearchVault(p SearchParams) ([]SearchMatch, error) {
	if strings.TrimSpace(p.Query) == "" {
		return nil, errors.New("query is required")
	}
	if p.Limit <= 0 || p.Limit > 200 {
		p.Limit = 50
	}
	startDir, _, err := v.guard.ResolveFolder(p.Folder)
	if err != nil {
		return nil, err
	}

	var re *regexp.Regexp
	needle := p.Query
	if p.Regex {
		pat := p.Query
		if !p.CaseSensitive {
			pat = "(?i)" + pat
		}
		re, err = regexp.Compile(pat)
		if err != nil {
			return nil, fmt.Errorf("invalid regex: %w", err)
		}
	} else if !p.CaseSensitive {
		needle = strings.ToLower(needle)
	}

	wantTag := strings.TrimPrefix(strings.TrimSpace(p.Tag), "#")
	results := []SearchMatch{}

	err = v.walkMarkdown(startDir, func(absPath, relSlash string, _ fs.DirEntry) error {
		if len(results) >= p.Limit {
			return fs.SkipAll
		}
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		raw := string(rawBytes)
		if wantTag != "" {
			props, body, _ := SplitFrontmatter(raw)
			if !hasTag(ExtractTags(props, body), wantTag) {
				return nil
			}
		}
		lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
		for i, line := range lines {
			matched := false
			if re != nil {
				matched = re.MatchString(line)
			} else if p.CaseSensitive {
				matched = strings.Contains(line, needle)
			} else {
				matched = strings.Contains(strings.ToLower(line), needle)
			}
			if matched {
				results = append(results, SearchMatch{
					Path:    relSlash,
					Line:    i + 1,
					Snippet: truncate(strings.TrimSpace(line), 240),
				})
				if len(results) >= p.Limit {
					return fs.SkipAll
				}
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return nil, err
	}
	return results, nil
}

type NoteResult struct {
	Path          string         `json:"path"`
	Frontmatter   map[string]any `json:"frontmatter,omitempty"`
	Tags          []string       `json:"tags"`
	Body          string         `json:"body"`
	OutgoingLinks []string       `json:"outgoing_links"`
	Backlinks     []string       `json:"backlinks"`
	SizeBytes     int            `json:"size_bytes"`
	ModifiedAt    string         `json:"modified_at"`
}

func (v *Vault) ReadNote(relPath string, includeBacklinks bool) (NoteResult, error) {
	return v.ReadNoteSection(relPath, "", includeBacklinks)
}

// ReadNoteSection reads a note, or only the specified heading section when heading is non-empty.
func (v *Vault) ReadNoteSection(relPath, heading string, includeBacklinks bool) (NoteResult, error) {
	absPath, normRel, err := v.guard.ResolveNote(relPath, true, readExts)
	if err != nil {
		return NoteResult{}, err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return NoteResult{}, err
	}
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		return NoteResult{}, err
	}
	raw := string(rawBytes)
	props, body, _ := SplitFrontmatter(raw)
	links := ExtractWikiLinks(body)
	tags := ExtractTags(props, body)

	if want := strings.TrimSpace(strings.TrimLeft(heading, "#")); want != "" {
		lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
		startIdx, endIdx, _, ok := findHeadingSection(lines, want)
		if !ok {
			return NoteResult{}, fmt.Errorf("heading %q not found", want)
		}
		body = strings.TrimRight(strings.Join(lines[startIdx:endIdx], "\n"), "\n") + "\n"
	}

	backlinks := []string{}
	if includeBacklinks {
		backlinks, _ = v.findBacklinks(normRel)
	}

	return NoteResult{
		Path:          normRel,
		Frontmatter:   props,
		Tags:          tags,
		Body:          body,
		OutgoingLinks: links,
		Backlinks:     backlinks,
		SizeBytes:     len(rawBytes),
		ModifiedAt:    info.ModTime().UTC().Format(time.RFC3339),
	}, nil
}

type NoteSummary struct {
	Path       string   `json:"path"`
	Tags       []string `json:"tags,omitempty"`
	SizeBytes  int64    `json:"size_bytes"`
	ModifiedAt string   `json:"modified_at"`
	modTime    time.Time
}

type ListNotesParams struct {
	Folder         string `json:"folder,omitempty"`
	Tag            string `json:"tag,omitempty"`
	SortBy         string `json:"sort_by,omitempty"`         // "modified" | "oldest" | "name"
	ModifiedBefore string `json:"modified_before,omitempty"` // RFC3339 or YYYY-MM-DD
	Limit          int    `json:"limit,omitempty"`
}

func parseTimeFilter(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("invalid modified_before timestamp %q (use RFC3339 or YYYY-MM-DD)", raw)
}

func (v *Vault) ListNotes(p ListNotesParams) ([]NoteSummary, error) {
	if p.Limit <= 0 || p.Limit > 500 {
		p.Limit = 100
	}
	beforeTime, err := parseTimeFilter(p.ModifiedBefore)
	if err != nil {
		return nil, err
	}
	startDir, _, err := v.guard.ResolveFolder(p.Folder)
	if err != nil {
		return nil, err
	}
	wantTag := strings.TrimPrefix(strings.TrimSpace(p.Tag), "#")
	out := []NoteSummary{}

	err = v.walkMarkdown(startDir, func(absPath, relSlash string, d fs.DirEntry) error {
		info, iErr := d.Info()
		if iErr != nil {
			return nil
		}
		if !beforeTime.IsZero() && !info.ModTime().Before(beforeTime) {
			return nil
		}
		var tags []string
		if wantTag != "" {
			rawBytes, rErr := os.ReadFile(absPath)
			if rErr != nil {
				return nil
			}
			props, body, _ := SplitFrontmatter(string(rawBytes))
			tags = ExtractTags(props, body)
			if !hasTag(tags, wantTag) {
				return nil
			}
		}
		out = append(out, NoteSummary{
			Path:       relSlash,
			Tags:       tags,
			SizeBytes:  info.Size(),
			ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
			modTime:    info.ModTime(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	switch p.SortBy {
	case "name":
		sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	case "oldest":
		sort.Slice(out, func(i, j int) bool { return out[i].modTime.Before(out[j].modTime) })
	default:
		sort.Slice(out, func(i, j int) bool { return out[i].modTime.After(out[j].modTime) })
	}
	if len(out) > p.Limit {
		out = out[:p.Limit]
	}
	return out, nil
}

type TagCount struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

// ListTags returns all tags used in the vault (or a subfolder) with note counts.
func (v *Vault) ListTags(folder string) ([]TagCount, error) {
	startDir, _, err := v.guard.ResolveFolder(folder)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	err = v.walkMarkdown(startDir, func(absPath, _ string, _ fs.DirEntry) error {
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		props, body, _ := SplitFrontmatter(string(rawBytes))
		for _, t := range ExtractTags(props, body) {
			counts[t]++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]TagCount, 0, len(counts))
	for tag, count := range counts {
		out = append(out, TagCount{Tag: tag, Count: count})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Tag < out[j].Tag
	})
	return out, nil
}

type FolderSummary struct {
	Path      string `json:"path"`
	NoteCount int    `json:"note_count"`
}

// ListFolders returns all folders containing Markdown notes, with note counts.
func (v *Vault) ListFolders(folder string) ([]FolderSummary, error) {
	startDir, _, err := v.guard.ResolveFolder(folder)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	err = v.walkMarkdown(startDir, func(_, relSlash string, _ fs.DirEntry) error {
		dir := path.Dir(relSlash)
		counts[dir]++
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]FolderSummary, 0, len(counts))
	for dir, count := range counts {
		out = append(out, FolderSummary{Path: dir, NoteCount: count})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

type TaskItem struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Checked bool   `json:"checked"`
	Text    string `json:"text"`
}

type QueryTasksParams struct {
	Status string `json:"status,omitempty"` // "todo" | "done" | "all"
	Folder string `json:"folder,omitempty"`
	Tag    string `json:"tag,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

func (v *Vault) QueryTasks(p QueryTasksParams) ([]TaskItem, error) {
	if p.Status == "" {
		p.Status = "todo"
	}
	if p.Status != "todo" && p.Status != "done" && p.Status != "all" {
		return nil, fmt.Errorf("invalid status %q (use todo, done, or all)", p.Status)
	}
	if p.Limit <= 0 || p.Limit > 500 {
		p.Limit = 100
	}
	startDir, _, err := v.guard.ResolveFolder(p.Folder)
	if err != nil {
		return nil, err
	}
	wantTag := strings.TrimPrefix(strings.TrimSpace(p.Tag), "#")
	out := []TaskItem{}

	err = v.walkMarkdown(startDir, func(absPath, relSlash string, _ fs.DirEntry) error {
		if len(out) >= p.Limit {
			return fs.SkipAll
		}
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		raw := string(rawBytes)
		if wantTag != "" {
			props, body, _ := SplitFrontmatter(raw)
			if !hasTag(ExtractTags(props, body), wantTag) {
				return nil
			}
		}
		lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
		inFence := false
		for i, line := range lines {
			if strings.HasPrefix(strings.TrimSpace(line), "```") {
				inFence = !inFence
				continue
			}
			if inFence {
				continue
			}
			m := taskRe.FindStringSubmatch(line)
			if len(m) != 5 {
				continue
			}
			checked := m[2] == "x" || m[2] == "X"
			if p.Status == "todo" && checked {
				continue
			}
			if p.Status == "done" && !checked {
				continue
			}
			out = append(out, TaskItem{
				Path:    relSlash,
				Line:    i + 1,
				Checked: checked,
				Text:    strings.TrimSpace(m[4]),
			})
			if len(out) >= p.Limit {
				return fs.SkipAll
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return nil, err
	}
	return out, nil
}

type GraphNeighborsResult struct {
	Path            string   `json:"path"`
	OutgoingLinks   []string `json:"outgoing_links"`
	Backlinks       []string `json:"backlinks"`
	UnresolvedLinks []string `json:"unresolved_links"`
}

type noteIndex struct {
	existingByRel  map[string]string
	existingByBase map[string]string
}

func (v *Vault) indexMarkdownNotes() noteIndex {
	idx := noteIndex{
		existingByRel:  map[string]string{},
		existingByBase: map[string]string{},
	}
	_ = v.walkMarkdown(v.guard.Root(), func(_ string, relSlash string, _ fs.DirEntry) error {
		noExt := strings.TrimSuffix(relSlash, ".md")
		idx.existingByRel[strings.ToLower(noExt)] = relSlash
		base := strings.ToLower(path.Base(noExt))
		if _, dup := idx.existingByBase[base]; !dup {
			idx.existingByBase[base] = relSlash
		}
		return nil
	})
	return idx
}

func (idx noteIndex) resolveTarget(target string) (string, bool) {
	key := strings.ToLower(strings.TrimSuffix(target, ".md"))
	if p, ok := idx.existingByRel[key]; ok {
		return p, true
	}
	if p, ok := idx.existingByBase[strings.ToLower(path.Base(key))]; ok {
		return p, true
	}
	return "", false
}

func (v *Vault) GraphNeighbors(relPath string) (GraphNeighborsResult, error) {
	absPath, normRel, err := v.guard.ResolveNote(relPath, true, writeExts)
	if err != nil {
		return GraphNeighborsResult{}, err
	}
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		return GraphNeighborsResult{}, err
	}
	_, body, _ := SplitFrontmatter(string(rawBytes))
	rawLinks := ExtractWikiLinks(body)

	idx := v.indexMarkdownNotes()
	resolvedOut := []string{}
	unresolved := []string{}
	seenOut := map[string]struct{}{}
	seenUnresolved := map[string]struct{}{}
	for _, target := range rawLinks {
		if p, ok := idx.resolveTarget(target); ok {
			if _, dup := seenOut[p]; !dup {
				seenOut[p] = struct{}{}
				resolvedOut = append(resolvedOut, p)
			}
		} else if _, dup := seenUnresolved[target]; !dup {
			seenUnresolved[target] = struct{}{}
			unresolved = append(unresolved, target)
		}
	}
	sort.Strings(resolvedOut)
	sort.Strings(unresolved)

	backlinks, err := v.findBacklinks(normRel)
	if err != nil {
		return GraphNeighborsResult{}, err
	}

	return GraphNeighborsResult{
		Path:            normRel,
		OutgoingLinks:   resolvedOut,
		Backlinks:       backlinks,
		UnresolvedLinks: unresolved,
	}, nil
}

type OutlineHeading struct {
	Level int    `json:"level"`
	Text  string `json:"text"`
	Line  int    `json:"line"`
}

type NoteOutlineResult struct {
	Path     string           `json:"path"`
	Headings []OutlineHeading `json:"headings"`
}

// GetNoteOutline returns the heading structure and 1-based line numbers for a note.
func (v *Vault) GetNoteOutline(relPath string) (NoteOutlineResult, error) {
	absPath, normRel, err := v.guard.ResolveNote(relPath, true, readExts)
	if err != nil {
		return NoteOutlineResult{}, err
	}
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		return NoteOutlineResult{}, err
	}
	raw := strings.ReplaceAll(string(rawBytes), "\r\n", "\n")
	_, body, hasFM := SplitFrontmatter(raw)
	lineOffset := 0
	if hasFM {
		prefix := raw[:len(raw)-len(body)]
		lineOffset = strings.Count(prefix, "\n")
	}

	headings := []OutlineHeading{}
	inFence := false
	for i, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if m := headingRe.FindStringSubmatch(line); len(m) == 3 {
			headings = append(headings, OutlineHeading{
				Level: len(m[1]),
				Text:  strings.TrimSpace(m[2]),
				Line:  lineOffset + i + 1,
			})
		}
	}

	return NoteOutlineResult{
		Path:     normRel,
		Headings: headings,
	}, nil
}

type BatchReadParams struct {
	Paths            []string `json:"paths"`
	IncludeBacklinks bool     `json:"include_backlinks,omitempty"`
	MaxBytesPerNote  int      `json:"max_bytes_per_note,omitempty"`
}

type BatchReadItem struct {
	Path      string      `json:"path"`
	Note      *NoteResult `json:"note,omitempty"`
	Truncated bool        `json:"truncated,omitempty"`
	Error     string      `json:"error,omitempty"`
}

// BatchReadNotes reads up to 20 notes in one call with bounded body size per note.
func (v *Vault) BatchReadNotes(p BatchReadParams) ([]BatchReadItem, error) {
	if len(p.Paths) == 0 {
		return nil, errors.New("paths is required")
	}
	if len(p.Paths) > 20 {
		return nil, errors.New("paths exceeds maximum of 20")
	}
	maxBytes := p.MaxBytesPerNote
	if maxBytes <= 0 || maxBytes > 131072 {
		maxBytes = 32768
	}
	out := make([]BatchReadItem, 0, len(p.Paths))
	for _, rawPath := range p.Paths {
		note, err := v.ReadNoteSection(rawPath, "", p.IncludeBacklinks)
		if err != nil {
			out = append(out, BatchReadItem{Path: rawPath, Error: err.Error()})
			continue
		}
		truncated := false
		if len(note.Body) > maxBytes {
			note.Body = note.Body[:maxBytes]
			truncated = true
		}
		out = append(out, BatchReadItem{
			Path:      note.Path,
			Note:      &note,
			Truncated: truncated,
		})
	}
	return out, nil
}

type VaultStatsResult struct {
	NoteCount       int `json:"note_count"`
	FolderCount     int `json:"folder_count"`
	TagCount        int `json:"tag_count"`
	TotalLinks      int `json:"total_links"`
	BrokenLinkCount int `json:"broken_link_count"`
	OrphanCount     int `json:"orphan_count"`
}

// GetVaultStats returns note, folder, tag, link, broken-link, and orphan counts.
func (v *Vault) GetVaultStats(folder string) (VaultStatsResult, error) {
	startDir, _, err := v.guard.ResolveFolder(folder)
	if err != nil {
		return VaultStatsResult{}, err
	}
	idx := v.indexMarkdownNotes()
	incoming := map[string]struct{}{}
	_ = v.walkMarkdown(v.guard.Root(), func(absPath, relSlash string, _ fs.DirEntry) error {
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		_, body, _ := SplitFrontmatter(string(rawBytes))
		for _, target := range ExtractWikiLinks(body) {
			if p, ok := idx.resolveTarget(target); ok && p != relSlash {
				incoming[p] = struct{}{}
			}
		}
		return nil
	})

	folders := map[string]struct{}{}
	tags := map[string]struct{}{}
	var stats VaultStatsResult
	err = v.walkMarkdown(startDir, func(absPath, relSlash string, _ fs.DirEntry) error {
		stats.NoteCount++
		folders[path.Dir(relSlash)] = struct{}{}
		if _, hasIn := incoming[relSlash]; !hasIn {
			stats.OrphanCount++
		}
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		props, body, _ := SplitFrontmatter(string(rawBytes))
		for _, t := range ExtractTags(props, body) {
			tags[t] = struct{}{}
		}
		for _, target := range ExtractWikiLinks(body) {
			stats.TotalLinks++
			if _, ok := idx.resolveTarget(target); !ok {
				stats.BrokenLinkCount++
			}
		}
		return nil
	})
	if err != nil {
		return VaultStatsResult{}, err
	}
	stats.FolderCount = len(folders)
	stats.TagCount = len(tags)
	return stats, nil
}

type BrokenLink struct {
	SourcePath string `json:"source_path"`
	Target     string `json:"target"`
}

// FindBrokenLinks returns unresolved [[wikilinks]] across the vault or a subfolder.
func (v *Vault) FindBrokenLinks(folder string, limit int) ([]BrokenLink, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	startDir, _, err := v.guard.ResolveFolder(folder)
	if err != nil {
		return nil, err
	}
	idx := v.indexMarkdownNotes()
	out := []BrokenLink{}
	err = v.walkMarkdown(startDir, func(absPath, relSlash string, _ fs.DirEntry) error {
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		_, body, _ := SplitFrontmatter(string(rawBytes))
		for _, target := range ExtractWikiLinks(body) {
			if _, ok := idx.resolveTarget(target); !ok {
				out = append(out, BrokenLink{SourcePath: relSlash, Target: target})
				if len(out) >= limit {
					return fs.SkipAll
				}
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return nil, err
	}
	return out, nil
}

// FindOrphanNotes returns notes with no incoming wikilinks from any other note.
func (v *Vault) FindOrphanNotes(folder string, limit int) ([]NoteSummary, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	startDir, _, err := v.guard.ResolveFolder(folder)
	if err != nil {
		return nil, err
	}
	idx := v.indexMarkdownNotes()
	incoming := map[string]struct{}{}
	_ = v.walkMarkdown(v.guard.Root(), func(absPath, relSlash string, _ fs.DirEntry) error {
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		_, body, _ := SplitFrontmatter(string(rawBytes))
		for _, target := range ExtractWikiLinks(body) {
			if p, ok := idx.resolveTarget(target); ok && p != relSlash {
				incoming[p] = struct{}{}
			}
		}
		return nil
	})

	out := []NoteSummary{}
	err = v.walkMarkdown(startDir, func(_ string, relSlash string, d fs.DirEntry) error {
		if _, hasIn := incoming[relSlash]; hasIn {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil {
			return nil
		}
		out = append(out, NoteSummary{
			Path:       relSlash,
			SizeBytes:  info.Size(),
			ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
			modTime:    info.ModTime(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

type VaultContextParams struct {
	Topic           string `json:"topic"`
	Folder          string `json:"folder,omitempty"`
	Limit           int    `json:"limit,omitempty"`
	IncludeSnippets *bool  `json:"include_snippets,omitempty"`
}

type ContextSnippet struct {
	Line    int    `json:"line"`
	Snippet string `json:"snippet"`
}

type ContextNoteMatch struct {
	Path          string           `json:"path"`
	Score         int              `json:"score"`
	Tags          []string         `json:"tags,omitempty"`
	Snippets      []ContextSnippet `json:"snippets,omitempty"`
	OutgoingLinks []string         `json:"outgoing_links,omitempty"`
	Backlinks     []string         `json:"backlinks,omitempty"`
}

type VaultContextResult struct {
	Topic           string             `json:"topic"`
	Matches         []ContextNoteMatch `json:"matches"`
	RelatedFolders  []string           `json:"related_folders"`
	SharedTags      []TagCount         `json:"shared_tags"`
	UnresolvedLinks []string           `json:"unresolved_links"`
}

// VaultContext gathers a compact, scored context package for a topic in one call.
func (v *Vault) VaultContext(p VaultContextParams) (VaultContextResult, error) {
	topic := strings.TrimSpace(p.Topic)
	if topic == "" {
		return VaultContextResult{}, errors.New("topic is required")
	}
	limit := p.Limit
	if limit <= 0 || limit > 20 {
		limit = 8
	}
	includeSnippets := true
	if p.IncludeSnippets != nil {
		includeSnippets = *p.IncludeSnippets
	}
	startDir, _, err := v.guard.ResolveFolder(p.Folder)
	if err != nil {
		return VaultContextResult{}, err
	}

	idx := v.indexMarkdownNotes()
	backlinksMap := map[string][]string{}
	_ = v.walkMarkdown(v.guard.Root(), func(absPath, relSlash string, _ fs.DirEntry) error {
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		_, body, _ := SplitFrontmatter(string(rawBytes))
		for _, target := range ExtractWikiLinks(body) {
			if resolved, ok := idx.resolveTarget(target); ok && resolved != relSlash {
				backlinksMap[resolved] = append(backlinksMap[resolved], relSlash)
			}
		}
		return nil
	})

	lowerTopic := strings.ToLower(topic)
	type scoredEntry struct {
		match      ContextNoteMatch
		unresolved []string
	}
	candidates := []scoredEntry{}

	err = v.walkMarkdown(startDir, func(absPath, relSlash string, _ fs.DirEntry) error {
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		raw := string(rawBytes)
		props, body, _ := SplitFrontmatter(raw)
		tags := ExtractTags(props, body)

		score := 0
		base := strings.ToLower(strings.TrimSuffix(path.Base(relSlash), ".md"))
		if base == lowerTopic {
			score += 20
		} else if strings.Contains(strings.ToLower(relSlash), lowerTopic) {
			score += 10
		}
		for _, t := range tags {
			if strings.EqualFold(t, topic) || strings.Contains(strings.ToLower(t), lowerTopic) {
				score += 8
				break
			}
		}

		snippets := []ContextSnippet{}
		lineHits := 0
		for i, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
			if strings.Contains(strings.ToLower(line), lowerTopic) {
				lineHits++
				if includeSnippets && len(snippets) < 3 {
					snippets = append(snippets, ContextSnippet{
						Line:    i + 1,
						Snippet: strings.TrimSpace(line),
					})
				}
			}
		}
		if lineHits > 10 {
			score += 20
		} else {
			score += lineHits * 2
		}
		if score == 0 {
			return nil
		}

		seenOut := map[string]struct{}{}
		seenUnres := map[string]struct{}{}
		outLinks := []string{}
		unresLinks := []string{}
		for _, target := range ExtractWikiLinks(body) {
			if resolved, ok := idx.resolveTarget(target); ok {
				if _, dup := seenOut[resolved]; !dup {
					seenOut[resolved] = struct{}{}
					outLinks = append(outLinks, resolved)
				}
			} else if _, dup := seenUnres[target]; !dup {
				seenUnres[target] = struct{}{}
				unresLinks = append(unresLinks, target)
			}
		}
		sort.Strings(outLinks)
		bl := backlinksMap[relSlash]
		sort.Strings(bl)

		candidates = append(candidates, scoredEntry{
			match: ContextNoteMatch{
				Path:          relSlash,
				Score:         score,
				Tags:          tags,
				Snippets:      snippets,
				OutgoingLinks: outLinks,
				Backlinks:     bl,
			},
			unresolved: unresLinks,
		})
		return nil
	})
	if err != nil {
		return VaultContextResult{}, err
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].match.Score != candidates[j].match.Score {
			return candidates[i].match.Score > candidates[j].match.Score
		}
		return candidates[i].match.Path < candidates[j].match.Path
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}

	matches := make([]ContextNoteMatch, 0, len(candidates))
	folderSet := map[string]struct{}{}
	tagCounts := map[string]int{}
	unresSet := map[string]struct{}{}
	for _, c := range candidates {
		matches = append(matches, c.match)
		folderSet[path.Dir(c.match.Path)] = struct{}{}
		for _, t := range c.match.Tags {
			tagCounts[t]++
		}
		for _, u := range c.unresolved {
			unresSet[u] = struct{}{}
		}
	}

	relatedFolders := make([]string, 0, len(folderSet))
	for f := range folderSet {
		relatedFolders = append(relatedFolders, f)
	}
	sort.Strings(relatedFolders)

	sharedTags := make([]TagCount, 0, len(tagCounts))
	for t, c := range tagCounts {
		sharedTags = append(sharedTags, TagCount{Tag: t, Count: c})
	}
	sort.Slice(sharedTags, func(i, j int) bool {
		if sharedTags[i].Count != sharedTags[j].Count {
			return sharedTags[i].Count > sharedTags[j].Count
		}
		return sharedTags[i].Tag < sharedTags[j].Tag
	})

	unresolvedLinks := make([]string, 0, len(unresSet))
	for u := range unresSet {
		unresolvedLinks = append(unresolvedLinks, u)
	}
	sort.Strings(unresolvedLinks)

	return VaultContextResult{
		Topic:           topic,
		Matches:         matches,
		RelatedFolders:  relatedFolders,
		SharedTags:      sharedTags,
		UnresolvedLinks: unresolvedLinks,
	}, nil
}

/* ------------------------------------------------------------------------- *
 * Mutating Operations
 * ------------------------------------------------------------------------- */

type CreateNoteParams struct {
	Path        string         `json:"path"`
	Content     string         `json:"content,omitempty"`
	Frontmatter map[string]any `json:"frontmatter,omitempty"`
	Overwrite   bool           `json:"overwrite,omitempty"`
}

func (v *Vault) CreateNote(p CreateNoteParams) (string, error) {
	absPath, normRel, err := v.guard.ResolveNote(p.Path, true, writeExts)
	if err != nil {
		return "", err
	}
	if !p.Overwrite {
		if _, err := os.Stat(absPath); err == nil {
			return "", fmt.Errorf("note already exists: %s (pass overwrite=true to replace)", normRel)
		}
	}
	rendered, err := RenderNote(p.Frontmatter, p.Content)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(absPath, []byte(rendered), 0o644); err != nil {
		return "", err
	}
	return normRel, nil
}

type PatchNoteParams struct {
	Path       string `json:"path"`
	Mode       string `json:"mode"` // "append" | "prepend" | "append_heading" | "replace_heading" | "replace_text"
	Content    string `json:"content"`
	Heading    string `json:"heading,omitempty"`
	OldText    string `json:"old_text,omitempty"`
	ReplaceAll bool   `json:"replace_all,omitempty"`
}

func (v *Vault) PatchNote(p PatchNoteParams) (string, error) {
	absPath, normRel, err := v.guard.ResolveNote(p.Path, true, writeExts)
	if err != nil {
		return "", err
	}
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		return "", err
	}
	props, body, hasFM := SplitFrontmatter(string(rawBytes))

	var newBody string
	switch p.Mode {
	case "append":
		if body != "" && !strings.HasSuffix(body, "\n") {
			body += "\n"
		}
		newBody = body + p.Content
	case "prepend":
		sep := "\n"
		if strings.HasSuffix(p.Content, "\n") || body == "" {
			sep = ""
		}
		newBody = p.Content + sep + body
	case "replace_text":
		if p.OldText == "" {
			return "", errors.New("old_text is required for mode=replace_text")
		}
		if !strings.Contains(body, p.OldText) {
			return "", fmt.Errorf("old_text not found in %s", normRel)
		}
		if p.ReplaceAll {
			newBody = strings.ReplaceAll(body, p.OldText, p.Content)
		} else {
			newBody = strings.Replace(body, p.OldText, p.Content, 1)
		}
	case "append_heading", "replace_heading":
		if strings.TrimSpace(p.Heading) == "" {
			return "", fmt.Errorf("heading is required for mode=%s", p.Mode)
		}
		newBody, err = patchHeadingSection(body, p.Heading, p.Content, p.Mode == "replace_heading")
		if err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unsupported patch mode %q", p.Mode)
	}

	var final string
	if hasFM {
		final, err = RenderNote(props, newBody)
		if err != nil {
			return "", err
		}
	} else {
		final = newBody
	}
	if err := os.WriteFile(absPath, []byte(final), 0o644); err != nil {
		return "", err
	}
	return normRel, nil
}

func findHeadingSection(lines []string, targetHeading string) (startIdx, endIdx, startLevel int, ok bool) {
	want := strings.TrimSpace(strings.TrimLeft(targetHeading, "#"))
	startIdx = -1
	for i, line := range lines {
		m := headingRe.FindStringSubmatch(line)
		if len(m) == 3 && strings.EqualFold(strings.TrimSpace(m[2]), want) {
			startIdx = i
			startLevel = len(m[1])
			break
		}
	}
	if startIdx == -1 {
		return 0, 0, 0, false
	}
	endIdx = len(lines)
	for i := startIdx + 1; i < len(lines); i++ {
		if m := headingRe.FindStringSubmatch(lines[i]); len(m) == 3 && len(m[1]) <= startLevel {
			endIdx = i
			break
		}
	}
	return startIdx, endIdx, startLevel, true
}

func patchHeadingSection(body, targetHeading, content string, replace bool) (string, error) {
	want := strings.TrimSpace(strings.TrimLeft(targetHeading, "#"))
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")

	startIdx, endIdx, _, ok := findHeadingSection(lines, want)
	if !ok {
		return "", fmt.Errorf("heading %q not found", want)
	}

	insertLines := strings.Split(strings.TrimRight(strings.ReplaceAll(content, "\r\n", "\n"), "\n"), "\n")
	var out []string
	if replace {
		out = append(out, lines[:startIdx+1]...)
		out = append(out, insertLines...)
		if endIdx < len(lines) {
			out = append(out, "")
			out = append(out, lines[endIdx:]...)
		}
	} else {
		// Insert before trailing blank lines of this section.
		insertAt := endIdx
		for insertAt > startIdx+1 && strings.TrimSpace(lines[insertAt-1]) == "" {
			insertAt--
		}
		out = append(out, lines[:insertAt]...)
		out = append(out, insertLines...)
		out = append(out, lines[insertAt:]...)
	}
	return strings.Join(out, "\n"), nil
}

type UpdatePropertiesParams struct {
	Path   string         `json:"path"`
	Set    map[string]any `json:"set,omitempty"`
	Remove []string       `json:"remove,omitempty"`
}

func (v *Vault) UpdateProperties(p UpdatePropertiesParams) (map[string]any, error) {
	absPath, _, err := v.guard.ResolveNote(p.Path, true, writeExts)
	if err != nil {
		return nil, err
	}
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		return nil, err
	}
	props, body, _ := SplitFrontmatter(string(rawBytes))
	if props == nil {
		props = map[string]any{}
	}
	for k, val := range p.Set {
		props[k] = val
	}
	for _, k := range p.Remove {
		delete(props, k)
	}
	rendered, err := RenderNote(props, body)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(absPath, []byte(rendered), 0o644); err != nil {
		return nil, err
	}
	return props, nil
}

type ToggleTaskParams struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Checked *bool  `json:"checked,omitempty"`
}

func (v *Vault) ToggleTask(p ToggleTaskParams) (TaskItem, error) {
	if p.Line <= 0 {
		return TaskItem{}, errors.New("line must be >= 1")
	}
	absPath, normRel, err := v.guard.ResolveNote(p.Path, true, writeExts)
	if err != nil {
		return TaskItem{}, err
	}
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		return TaskItem{}, err
	}
	lines := strings.Split(strings.ReplaceAll(string(rawBytes), "\r\n", "\n"), "\n")
	if p.Line > len(lines) {
		return TaskItem{}, fmt.Errorf("line %d out of range (file has %d lines)", p.Line, len(lines))
	}
	idx := p.Line - 1
	m := taskRe.FindStringSubmatch(lines[idx])
	if len(m) != 5 {
		return TaskItem{}, fmt.Errorf("line %d is not a markdown checkbox task", p.Line)
	}
	curChecked := m[2] == "x" || m[2] == "X"
	nextChecked := !curChecked
	if p.Checked != nil {
		nextChecked = *p.Checked
	}
	mark := " "
	if nextChecked {
		mark = "x"
	}
	lines[idx] = m[1] + mark + m[3] + m[4]
	if err := os.WriteFile(absPath, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		return TaskItem{}, err
	}
	return TaskItem{
		Path:    normRel,
		Line:    p.Line,
		Checked: nextChecked,
		Text:    strings.TrimSpace(m[4]),
	}, nil
}

type DailyAppendParams struct {
	Content string `json:"content"`
	Date    string `json:"date,omitempty"` // YYYY-MM-DD; defaults to today
	Heading string `json:"heading,omitempty"`
}

func (v *Vault) DailyAppend(p DailyAppendParams) (string, error) {
	if strings.TrimSpace(p.Content) == "" {
		return "", errors.New("content is required")
	}
	day := time.Now()
	if strings.TrimSpace(p.Date) != "" {
		parsed, err := time.Parse("2006-01-02", strings.TrimSpace(p.Date))
		if err != nil {
			return "", fmt.Errorf("invalid date %q (expected YYYY-MM-DD)", p.Date)
		}
		day = parsed
	}
	fileName := day.Format(v.opts.DailyFormat) + ".md"
	rel := fileName
	if strings.TrimSpace(v.opts.DailyFolder) != "" {
		rel = path.Join(filepath.ToSlash(strings.TrimSpace(v.opts.DailyFolder)), fileName)
	}
	absPath, normRel, err := v.guard.ResolveNote(rel, true, writeExts)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(absPath); errors.Is(err, os.ErrNotExist) {
		initial := fmt.Sprintf("# %s\n\n", day.Format("2006-01-02"))
		if strings.TrimSpace(p.Heading) != "" {
			h := strings.TrimSpace(strings.TrimLeft(p.Heading, "#"))
			initial += fmt.Sprintf("## %s\n%s\n", h, strings.TrimRight(p.Content, "\n"))
		} else {
			initial += strings.TrimRight(p.Content, "\n") + "\n"
		}
		if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(absPath, []byte(initial), 0o644); err != nil {
			return "", err
		}
		return normRel, nil
	}

	if strings.TrimSpace(p.Heading) != "" {
		if _, err := v.PatchNote(PatchNoteParams{
			Path:    normRel,
			Mode:    "append_heading",
			Heading: p.Heading,
			Content: p.Content,
		}); err == nil {
			return normRel, nil
		}
		// Heading doesn't exist yet: append the heading + content at EOF.
		h := strings.TrimSpace(strings.TrimLeft(p.Heading, "#"))
		return v.PatchNote(PatchNoteParams{
			Path:    normRel,
			Mode:    "append",
			Content: fmt.Sprintf("\n## %s\n%s\n", h, strings.TrimRight(p.Content, "\n")),
		})
	}
	return v.PatchNote(PatchNoteParams{
		Path:    normRel,
		Mode:    "append",
		Content: strings.TrimRight(p.Content, "\n") + "\n",
	})
}

type MoveNoteResult struct {
	From         string   `json:"from"`
	To           string   `json:"to"`
	UpdatedLinks []string `json:"updated_links"`
}

func (v *Vault) MoveNote(fromPath, toPath string, updateLinks bool) (MoveNoteResult, error) {
	fromAbs, fromRel, err := v.guard.ResolveNote(fromPath, true, writeExts)
	if err != nil {
		return MoveNoteResult{}, err
	}
	toAbs, toRel, err := v.guard.ResolveNote(toPath, true, writeExts)
	if err != nil {
		return MoveNoteResult{}, err
	}
	if _, err := os.Stat(fromAbs); err != nil {
		return MoveNoteResult{}, err
	}
	if _, err := os.Stat(toAbs); err == nil {
		return MoveNoteResult{}, fmt.Errorf("destination already exists: %s", toRel)
	}
	if err := os.MkdirAll(filepath.Dir(toAbs), 0o755); err != nil {
		return MoveNoteResult{}, err
	}
	if err := os.Rename(fromAbs, toAbs); err != nil {
		return MoveNoteResult{}, err
	}

	updated := []string{}
	if updateLinks {
		oldNoExt := strings.TrimSuffix(fromRel, ".md")
		oldBase := path.Base(oldNoExt)
		newNoExt := strings.TrimSuffix(toRel, ".md")

		_ = v.walkMarkdown(v.guard.Root(), func(absPath, relSlash string, _ fs.DirEntry) error {
			rawBytes, rErr := os.ReadFile(absPath)
			if rErr != nil {
				return nil
			}
			orig := string(rawBytes)
			changed := false
			rewritten := wikiLinkRe.ReplaceAllStringFunc(orig, func(full string) string {
				inner := full[2 : len(full)-2]
				target := parseWikiTarget(inner)
				suffix := inner[len(target):]
				tNoExt := strings.TrimSuffix(target, ".md")
				if strings.EqualFold(tNoExt, oldNoExt) || strings.EqualFold(tNoExt, oldBase) {
					changed = true
					return "[[" + newNoExt + suffix + "]]"
				}
				return full
			})
			if changed && rewritten != orig {
				if os.WriteFile(absPath, []byte(rewritten), 0o644) == nil {
					updated = append(updated, relSlash)
				}
			}
			return nil
		})
	}

	return MoveNoteResult{
		From:         fromRel,
		To:           toRel,
		UpdatedLinks: updated,
	}, nil
}

type TrashNoteResult struct {
	Path      string `json:"path"`
	TrashedTo string `json:"trashed_to"`
}

func (v *Vault) TrashNote(relPath string) (TrashNoteResult, error) {
	absPath, normRel, err := v.guard.ResolveNote(relPath, true, writeExts)
	if err != nil {
		return TrashNoteResult{}, err
	}
	if _, err := os.Stat(absPath); err != nil {
		return TrashNoteResult{}, err
	}
	trashDir := filepath.Join(v.guard.Root(), ".trash")
	if err := os.MkdirAll(trashDir, 0o755); err != nil {
		return TrashNoteResult{}, err
	}
	stamp := time.Now().UTC().Format("20060102-150405")
	safeName := stamp + "-" + strings.ReplaceAll(normRel, "/", "__")
	dst := filepath.Join(trashDir, safeName)
	if err := os.Rename(absPath, dst); err != nil {
		return TrashNoteResult{}, err
	}
	return TrashNoteResult{
		Path:      normRel,
		TrashedTo: ".trash/" + safeName,
	}, nil
}

type RenameTagParams struct {
	OldTag string `json:"old_tag"`
	NewTag string `json:"new_tag"`
	Folder string `json:"folder,omitempty"`
}

type RenameTagResult struct {
	OldTag       string   `json:"old_tag"`
	NewTag       string   `json:"new_tag"`
	UpdatedNotes []string `json:"updated_notes"`
	Count        int      `json:"count"`
}

// RenameTag renames a tag in both YAML frontmatter and inline #tags across notes.
func (v *Vault) RenameTag(p RenameTagParams) (RenameTagResult, error) {
	oldTag := strings.TrimPrefix(strings.TrimSpace(p.OldTag), "#")
	newTag := strings.TrimPrefix(strings.TrimSpace(p.NewTag), "#")
	if oldTag == "" || newTag == "" {
		return RenameTagResult{}, errors.New("old_tag and new_tag are required")
	}
	if strings.ContainsAny(newTag, " \t\r\n") {
		return RenameTagResult{}, errors.New("new_tag must not contain whitespace")
	}
	if oldTag == newTag {
		return RenameTagResult{OldTag: oldTag, NewTag: newTag, UpdatedNotes: []string{}}, nil
	}
	startDir, _, err := v.guard.ResolveFolder(p.Folder)
	if err != nil {
		return RenameTagResult{}, err
	}

	tagTokenRe := regexp.MustCompile(`(^|[\s(])#` + regexp.QuoteMeta(oldTag) + `\b`)
	updated := []string{}

	err = v.walkMarkdown(startDir, func(absPath, relSlash string, _ fs.DirEntry) error {
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		raw := string(rawBytes)
		props, body, hasFM := SplitFrontmatter(raw)

		fmChanged := false
		if hasFM && props != nil {
			for _, key := range []string{"tags", "tag"} {
				val, ok := props[key]
				if !ok || val == nil {
					continue
				}
				switch tv := val.(type) {
				case string:
					parts := strings.FieldsFunc(tv, func(r rune) bool { return r == ',' || r == ' ' })
					var out []string
					seen := map[string]bool{}
					localChanged := false
					for _, part := range parts {
						clean := strings.TrimPrefix(strings.TrimSpace(part), "#")
						if clean == oldTag {
							clean = newTag
							localChanged = true
						}
						if clean != "" && !seen[clean] {
							seen[clean] = true
							out = append(out, clean)
						}
					}
					if localChanged {
						props[key] = out
						fmChanged = true
					}
				case []any:
					var out []string
					seen := map[string]bool{}
					localChanged := false
					for _, item := range tv {
						s, ok := item.(string)
						if !ok {
							continue
						}
						clean := strings.TrimPrefix(strings.TrimSpace(s), "#")
						if clean == oldTag {
							clean = newTag
							localChanged = true
						}
						if clean != "" && !seen[clean] {
							seen[clean] = true
							out = append(out, clean)
						}
					}
					if localChanged {
						props[key] = out
						fmChanged = true
					}
				case []string:
					var out []string
					seen := map[string]bool{}
					localChanged := false
					for _, s := range tv {
						clean := strings.TrimPrefix(strings.TrimSpace(s), "#")
						if clean == oldTag {
							clean = newTag
							localChanged = true
						}
						if clean != "" && !seen[clean] {
							seen[clean] = true
							out = append(out, clean)
						}
					}
					if localChanged {
						props[key] = out
						fmChanged = true
					}
				}
			}
		}

		bodyChanged := false
		lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
		inFence := false
		for i, line := range lines {
			if strings.HasPrefix(strings.TrimSpace(line), "```") {
				inFence = !inFence
				continue
			}
			if inFence {
				continue
			}
			replaced := tagTokenRe.ReplaceAllString(line, "${1}#"+newTag)
			if replaced != line {
				lines[i] = replaced
				bodyChanged = true
			}
		}
		if !fmChanged && !bodyChanged {
			return nil
		}
		newBody := body
		if bodyChanged {
			newBody = strings.Join(lines, "\n")
		}
		rendered, rErr := RenderNote(props, newBody)
		if rErr != nil {
			return nil
		}
		if os.WriteFile(absPath, []byte(rendered), 0o644) == nil {
			updated = append(updated, relSlash)
		}
		return nil
	})
	if err != nil {
		return RenameTagResult{}, err
	}
	sort.Strings(updated)
	return RenameTagResult{
		OldTag:       oldTag,
		NewTag:       newTag,
		UpdatedNotes: updated,
		Count:        len(updated),
	}, nil
}

type BatchUpdatePropertiesParams struct {
	Paths  []string       `json:"paths"`
	Set    map[string]any `json:"set,omitempty"`
	Remove []string       `json:"remove,omitempty"`
}

type BatchUpdatePropertiesItem struct {
	Path        string         `json:"path"`
	Frontmatter map[string]any `json:"frontmatter,omitempty"`
	Error       string         `json:"error,omitempty"`
}

// BatchUpdateProperties updates YAML frontmatter across up to 50 notes in one call.
func (v *Vault) BatchUpdateProperties(p BatchUpdatePropertiesParams) ([]BatchUpdatePropertiesItem, error) {
	if len(p.Paths) == 0 {
		return nil, errors.New("paths is required")
	}
	if len(p.Paths) > 50 {
		return nil, errors.New("paths exceeds maximum of 50")
	}
	out := make([]BatchUpdatePropertiesItem, 0, len(p.Paths))
	for _, rawPath := range p.Paths {
		props, err := v.UpdateProperties(UpdatePropertiesParams{
			Path:   rawPath,
			Set:    p.Set,
			Remove: p.Remove,
		})
		if err != nil {
			out = append(out, BatchUpdatePropertiesItem{Path: rawPath, Error: err.Error()})
			continue
		}
		out = append(out, BatchUpdatePropertiesItem{Path: rawPath, Frontmatter: props})
	}
	return out, nil
}

/* ------------------------------------------------------------------------- *
 * Helpers
 * ------------------------------------------------------------------------- */

func (v *Vault) walkMarkdown(startDir string, fn func(absPath, relSlash string, d fs.DirEntry) error) error {
	return filepath.WalkDir(startDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		rel, err := filepath.Rel(v.guard.Root(), p)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == "." {
			return nil
		}
		if d.IsDir() {
			if v.guard.IsExcluded(relSlash) {
				return filepath.SkipDir
			}
			return nil
		}
		if v.guard.IsExcluded(relSlash) {
			return nil
		}
		if strings.ToLower(path.Ext(relSlash)) != ".md" {
			return nil
		}
		return fn(p, relSlash, d)
	})
}

func (v *Vault) findBacklinks(targetRel string) ([]string, error) {
	targetNoExt := strings.TrimSuffix(targetRel, ".md")
	targetBase := path.Base(targetNoExt)
	backlinks := []string{}

	err := v.walkMarkdown(v.guard.Root(), func(absPath, relSlash string, _ fs.DirEntry) error {
		if relSlash == targetRel {
			return nil
		}
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		_, body, _ := SplitFrontmatter(string(rawBytes))
		for _, link := range ExtractWikiLinks(body) {
			lNoExt := strings.TrimSuffix(link, ".md")
			if strings.EqualFold(lNoExt, targetNoExt) || strings.EqualFold(lNoExt, targetBase) {
				backlinks = append(backlinks, relSlash)
				break
			}
		}
		return nil
	})
	sort.Strings(backlinks)
	return backlinks, err
}

func hasTag(tags []string, want string) bool {
	for _, t := range tags {
		if strings.EqualFold(t, want) || strings.HasPrefix(strings.ToLower(t), strings.ToLower(want)+"/") {
			return true
		}
	}
	return false
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
