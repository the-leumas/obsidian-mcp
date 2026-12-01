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
	"strconv"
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
	DailyFolder     string // e.g. "Daily" or "" for vault root
	DailyFormat     string // Go time layout, default "2006-01-02"
	DailyTemplate   string // optional template path/name used when creating a new daily note
	TemplatesFolder string // e.g. "Templates" (default "Templates")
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
	return &Vault{guard: g, opts: opts}, nil
}

// effectiveTemplatesFolder resolves the templates folder live on each call:
// explicit Options override > .obsidian/templates.json > Templater > common
// root folder fallback ("Templates", "templates", "_templates", "_Templates").
func (v *Vault) effectiveTemplatesFolder() string {
	if tf := strings.TrimSpace(v.opts.TemplatesFolder); tf != "" {
		return tf
	}
	if detected := readObsidianVaultSettings(v.guard.Root()); detected.TemplatesFolder != "" {
		return detected.TemplatesFolder
	}
	return detectCommonTemplatesFolder(v.guard.Root())
}

// effectiveDailySettings resolves daily note folder, Go date format, and daily
// template live on each call: explicit Options override > .obsidian/daily-notes.json
// > default format "2006-01-02".
func (v *Vault) effectiveDailySettings() (folder, format, dailyTemplate string) {
	detected := readObsidianVaultSettings(v.guard.Root())

	folder = strings.TrimSpace(v.opts.DailyFolder)
	if folder == "" {
		folder = detected.DailyFolder
	}

	format = strings.TrimSpace(v.opts.DailyFormat)
	if format == "" {
		if detected.DailyFormat != "" {
			format = detected.DailyFormat
		} else {
			format = "2006-01-02"
		}
	}

	dailyTemplate = strings.TrimSpace(v.opts.DailyTemplate)
	if dailyTemplate == "" {
		dailyTemplate = detected.DailyTemplate
	}
	return folder, format, dailyTemplate
}

func (v *Vault) Guard() *Guard { return v.guard }

/* ------------------------------------------------------------------------- *
 * Read-Only Operations
 * ------------------------------------------------------------------------- */

type SearchMatch struct {
	Path        string `json:"path"`
	Line        int    `json:"line"`
	Snippet     string `json:"snippet"`
	ContentHash string `json:"content_hash,omitempty"`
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

	// Collect every match, then rank the files before applying the limit.
	// Ranking last means the limit keeps the relevant files rather than the
	// alphabetically first ones: a walk-order limit silently drops the best hit
	// in a late folder and returns a confident wrong answer.
	type fileMatches struct {
		path  string
		hash  string
		hits  []SearchMatch
		score float64
	}
	var files []fileMatches

	err = v.walkMarkdown(startDir, func(absPath, relSlash string, _ fs.DirEntry) error {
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
		hits := []SearchMatch{}
		headingHits := 0
		for i, line := range lines {
			matched := false
			if re != nil {
				matched = re.MatchString(line)
			} else if p.CaseSensitive {
				matched = strings.Contains(line, needle)
			} else {
				matched = strings.Contains(strings.ToLower(line), needle)
			}
			if !matched {
				continue
			}
			if headingRe.MatchString(line) {
				headingHits++
			}
			hits = append(hits, SearchMatch{
				Path:        relSlash,
				Line:        i + 1,
				Snippet:     truncate(strings.TrimSpace(line), 240),
				ContentHash: ContentHash(rawBytes),
			})
		}
		if len(hits) == 0 {
			return nil
		}
		files = append(files, fileMatches{
			path:  relSlash,
			hash:  ContentHash(rawBytes),
			hits:  hits,
			score: searchScore(relSlash, len(lines), len(hits), headingHits, needle, re),
		})
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return nil, err
	}

	sort.SliceStable(files, func(i, j int) bool {
		if files[i].score != files[j].score {
			return files[i].score > files[j].score
		}
		return files[i].path < files[j].path
	})

	results := make([]SearchMatch, 0, p.Limit)
	for _, f := range files {
		for _, m := range f.hits {
			if len(results) >= p.Limit {
				return results, nil
			}
			results = append(results, m)
		}
	}
	return results, nil
}

// searchScore ranks one matching file. A match in the filename outranks a match
// in a heading, which outranks a match in prose; density breaks remaining ties
// so a file saturated with the query outranks one that mentions it once.
func searchScore(relPath string, lineCount, hitCount, headingHits int, needle string, re *regexp.Regexp) float64 {
	score := 0.0
	name := strings.ToLower(relPath)
	nameHit := false
	if re != nil {
		nameHit = re.MatchString(name)
	} else {
		nameHit = strings.Contains(name, strings.ToLower(needle))
	}
	if nameHit {
		score += 100
	} else if headingHits > 0 {
		score += 50
	}
	if lineCount > 0 {
		score += float64(headingHits)*2 + (float64(hitCount)/float64(lineCount))*10
	}
	return score
}

// DefaultReadBytes and MaxReadBytes bound a single read so one enormous note
// cannot flood the caller's context. MaxReadBytes matches batch_read_notes.
const (
	DefaultReadBytes = 32768
	MaxReadBytes     = 131072
)

// NoteResult is a citable reading: line-numbered body, the line range actually
// returned, and a content hash so a later reader can tell whether the note
// changed since. An agent that quotes "Notes/X.md lines 40-45" can have that
// claim checked, which is the difference between an answer and a guess.
type NoteResult struct {
	Path          string         `json:"path"`
	Frontmatter   map[string]any `json:"frontmatter,omitempty"`
	Tags          []string       `json:"tags"`
	Body          string         `json:"body"`
	TotalLines    int            `json:"total_lines"`
	StartLine     int            `json:"start_line"`
	EndLine       int            `json:"end_line"`
	Truncated     bool           `json:"truncated"`
	ContentHash   string         `json:"content_hash"`
	OutgoingLinks []string       `json:"outgoing_links"`
	Backlinks     []string       `json:"backlinks"`
	SizeBytes     int            `json:"size_bytes"`
	ModifiedAt    string         `json:"modified_at"`
}

// ReadNoteParams selects what part of a note to read. A heading names a
// section; an explicit line range narrows within it, because a caller naming
// lines is being more specific than a caller naming a heading.
type ReadNoteParams struct {
	Path             string `json:"path"`
	Heading          string `json:"heading,omitempty"`
	StartLine        int    `json:"start_line,omitempty"`
	EndLine          int    `json:"end_line,omitempty"`
	MaxBytes         int    `json:"max_bytes,omitempty"`
	IncludeBacklinks *bool  `json:"include_backlinks"`
	OutlineOnly      bool   `json:"outline_only,omitempty"`
}

func (v *Vault) ReadNote(p ReadNoteParams) (NoteResult, error) {
	return v.readNote(p)
}

func (v *Vault) readNote(p ReadNoteParams) (NoteResult, error) {
	absPath, normRel, err := v.guard.ResolveNote(p.Path, true, readExts)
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

	// Line numbers are file-relative, so they match query_tasks, toggle_task,
	// and the rendered body itself. The frontmatter occupies the first `offset`
	// lines, so a caller's file line N is body index N-1-offset.
	fileLines := splitLines(raw)
	lines := splitLines(body)
	offset := len(fileLines) - len(lines)
	startIdx, endIdx := 0, len(lines)

	if want := strings.TrimSpace(strings.TrimLeft(p.Heading, "#")); want != "" {
		s, e, _, ok := findHeadingSection(lines, want)
		if !ok {
			return NoteResult{}, fmt.Errorf("heading %q not found", want)
		}
		startIdx, endIdx = s, e
	}
	if p.StartLine > 0 {
		if want := p.StartLine - 1 - offset; want > startIdx {
			startIdx = want
		}
		if startIdx >= len(lines) {
			return NoteResult{}, fmt.Errorf("line %d is past the end of %s (%d lines)", p.StartLine, normRel, len(fileLines))
		}
	}
	if p.EndLine > 0 {
		if want := p.EndLine - offset; want < endIdx {
			if want < 0 {
				want = 0
			}
			endIdx = want
		}
	}
	if endIdx > len(lines) {
		endIdx = len(lines)
	}
	if startIdx > endIdx {
		startIdx = endIdx
	}

	var numbered string
	var truncated bool
	var lastLine int
	// A range that falls entirely inside the frontmatter has no body lines to
	// show, so those raw lines come from the file instead. Keeps "read line 1"
	// reading line 1 rather than returning nothing. Reported range is the range
	// asked for, since none of it lands in the body.
	frontmatterRange := p.StartLine > 0 && p.EndLine > 0 && p.EndLine <= offset
	if frontmatterRange {
		lo := p.StartLine - 1
		hi := p.EndLine
		if lo < 0 {
			lo = 0
		}
		if hi > offset {
			hi = offset
		}
		numbered, truncated, lastLine = numberLines(fileLines[lo:hi], lo+1, readBudget(p.MaxBytes))
		lastLine = p.EndLine
	} else if p.OutlineOnly {
		// An outline keeps each heading's real line number, so the numbers are
		// the lines a reader would jump to rather than a recount of the outline.
		headings, numbers := headingEntries(lines, startIdx, endIdx)
		for i := range numbers {
			numbers[i] += offset
		}
		numbered = numberEntries(headings, numbers)
		if len(numbers) > 0 {
			lastLine = numbers[len(numbers)-1]
		} else {
			lastLine = startIdx + offset
		}
	} else {
		numbered, truncated, lastLine = numberLines(lines[startIdx:endIdx], startIdx+1+offset, readBudget(p.MaxBytes))
	}

	inc := true
	if p.IncludeBacklinks != nil {
		inc = *p.IncludeBacklinks
	}
	backlinks := []string{}
	if inc {
		backlinks, _ = v.findBacklinks(normRel)
	}

	return NoteResult{
		Path:          normRel,
		Frontmatter:   props,
		Tags:          tags,
		Body:          numbered,
		TotalLines:    len(fileLines),
		StartLine:     startLineReport(startIdx, endIdx, offset, p, frontmatterRange),
		EndLine:       lastLine,
		Truncated:     truncated,
		ContentHash:   ContentHash(rawBytes),
		OutgoingLinks: links,
		Backlinks:     backlinks,
		SizeBytes:     len(rawBytes),
		ModifiedAt:    info.ModTime().UTC().Format(time.RFC3339),
	}, nil
}

func readBudget(requested int) int {
	if requested <= 0 {
		return DefaultReadBytes
	}
	if requested > MaxReadBytes {
		return MaxReadBytes
	}
	return requested
}

// splitLines splits a body into lines the way an editor counts them: "a\nb\n"
// is two lines, not three. Cutting off the trailing empty element keeps
// total_lines equal to what a reader sees and `wc -l` reports.
func splitLines(body string) []string {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// startLineOf keeps the reported range coherent when a selection is empty.
func startLineOf(startIdx, endIdx int) int {
	if endIdx > startIdx {
		return startIdx + 1
	}
	return endIdx
}

// startLineReport decides the start_line a read_note answer should carry. A
// range chosen inside the frontmatter is reported as asked, because the body
// holds none of it; every other range is the body's first line moved onto the
// file's numbering.
func startLineReport(startIdx, endIdx, offset int, p ReadNoteParams, frontmatterRange bool) int {
	if frontmatterRange {
		return p.StartLine
	}
	return startLineOf(startIdx, endIdx) + offset
}

// headingEntries collects the headings in a line range that are not inside a
// fenced code block, paired with the real 1-based line number of each. A
// "# heading" written inside a fence is sample text, not structure: offering it
// as an outline entry sends the reader into a code sample.
func headingEntries(lines []string, from, to int) ([]string, []int) {
	texts := []string{}
	numbers := []int{}
	inFence := false
	for i := from; i < to && i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(strings.TrimSpace(line), "```") || strings.HasPrefix(strings.TrimSpace(line), "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if headingRe.MatchString(line) {
			texts = append(texts, line)
			numbers = append(numbers, i+1)
		}
	}
	return texts, numbers
}

// numberEntries numbers pre-filtered lines with numbers the caller supplies,
// so an outline can report its headings at their real positions.
func numberEntries(texts []string, numbers []int) string {
	if len(texts) == 0 {
		return ""
	}
	width := 2
	for _, n := range numbers {
		if w := len(strconv.Itoa(n)); w > width {
			width = w
		}
	}
	var b strings.Builder
	for i, text := range texts {
		b.WriteString(fmt.Sprintf("%*d | %s\n", width, numbers[i], text))
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// numberLines prefixes each line with its 1-based line number and stops before
// the byte budget is exceeded. Truncation is line-aligned: it never splits a
// line, so every number reported is the line's true position in the note.
// Returns the numbered body, whether it was truncated, and the last line
// number actually included.
func numberLines(lines []string, firstLine, maxBytes int) (string, bool, int) {
	if len(lines) == 0 {
		return "", false, firstLine - 1
	}
	width := len(strconv.Itoa(firstLine + len(lines) - 1))
	if width < 2 {
		width = 2
	}
	var b strings.Builder
	last := firstLine - 1
	for i, line := range lines {
		entry := fmt.Sprintf("%*d | %s\n", width, firstLine+i, line)
		if maxBytes > 0 && b.Len()+len(entry) > maxBytes {
			return strings.TrimSuffix(b.String(), "\n"), true, last
		}
		b.WriteString(entry)
		last = firstLine + i
	}
	return strings.TrimSuffix(b.String(), "\n"), false, last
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
	Path        string `json:"path"`
	Line        int    `json:"line"`
	Checked     bool   `json:"checked"`
	Text        string `json:"text"`
	ContentHash string `json:"content_hash,omitempty"`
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
	Path               string   `json:"path"`
	Depth              int      `json:"depth,omitempty"`
	OutgoingLinks      []string `json:"outgoing_links"`
	Backlinks          []string `json:"backlinks"`
	UnresolvedLinks    []string `json:"unresolved_links"`
	SecondHopNeighbors []string `json:"second_hop_neighbors,omitempty"`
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
	inc := p.IncludeBacklinks
	maxBytes := readBudget(p.MaxBytesPerNote)
	out := make([]BatchReadItem, 0, len(p.Paths))
	for _, rawPath := range p.Paths {
		note, err := v.readNote(ReadNoteParams{
			Path:             rawPath,
			MaxBytes:         maxBytes,
			IncludeBacklinks: &inc,
		})
		if err != nil {
			out = append(out, BatchReadItem{Path: rawPath, Error: err.Error()})
			continue
		}
		out = append(out, BatchReadItem{
			Path:      note.Path,
			Note:      &note,
			Truncated: note.Truncated,
		})
	}
	return out, nil
}

// AuditParams scopes a vault audit and chooses how much detail comes back.
// Counts are always reported; Detail also returns the lists, bounded by Limit.
type AuditParams struct {
	Folder string `json:"folder,omitempty"`
	Detail bool   `json:"detail,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// BrokenLink is one unresolved wikilink: the note holding it and the target it
// names. Useful for repair, which the counts alone cannot drive.
type BrokenLink struct {
	SourcePath string `json:"source_path"`
	Target     string `json:"target"`
}

// AuditResult reports vault shape and link health in one pass over the notes.
// The counts answer "how healthy is this"; Detail answers "where exactly".
type AuditResult struct {
	NoteCount             int                 `json:"note_count"`
	FolderCount           int                 `json:"folder_count"`
	TagCount              int                 `json:"tag_count"`
	TotalLinks            int                 `json:"total_links"`
	BrokenLinkCount       int                 `json:"broken_link_count"`
	OrphanCount           int                 `json:"orphan_count"`
	AttachmentCount       int                 `json:"attachment_count"`
	UnusedAttachmentCount int                 `json:"unused_attachment_count"`
	BrokenLinks           []BrokenLink        `json:"broken_links,omitempty"`
	OrphanNotes           []NoteSummary       `json:"orphan_notes,omitempty"`
	UnusedAttachments     []AttachmentSummary `json:"unused_attachments,omitempty"`
}

// AuditVault walks the vault once and reports shape, link health, and orphans.
// It replaces three separate tools that each walked the vault to produce one
// slice of this answer.
func (v *Vault) AuditVault(p AuditParams) (AuditResult, error) {
	if p.Limit <= 0 || p.Limit > 500 {
		p.Limit = 100
	}
	startDir, _, err := v.guard.ResolveFolder(p.Folder)
	if err != nil {
		return AuditResult{}, err
	}
	idx := v.indexMarkdownNotes()

	// Incoming links are vault-wide by definition: an orphan inside a subfolder
	// is not an orphan if a note outside that folder links to it.
	incoming := map[string]struct{}{}
	if err := v.walkMarkdown(v.guard.Root(), func(absPath, relSlash string, _ fs.DirEntry) error {
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		_, body, _ := SplitFrontmatter(string(rawBytes))
		for _, target := range ExtractWikiLinks(body) {
			if to, ok := idx.resolveTarget(target); ok && to != relSlash {
				incoming[to] = struct{}{}
			}
		}
		return nil
	}); err != nil && !errors.Is(err, fs.SkipAll) {
		return AuditResult{}, err
	}

	folders := map[string]struct{}{}
	tags := map[string]struct{}{}
	res := AuditResult{BrokenLinks: []BrokenLink{}, OrphanNotes: []NoteSummary{}}

	if err := v.walkMarkdown(startDir, func(absPath, relSlash string, d fs.DirEntry) error {
		res.NoteCount++
		folders[path.Dir(relSlash)] = struct{}{}
		if _, hasIn := incoming[relSlash]; !hasIn {
			res.OrphanCount++
			if p.Detail && len(res.OrphanNotes) < p.Limit {
				if info, iErr := d.Info(); iErr == nil {
					res.OrphanNotes = append(res.OrphanNotes, NoteSummary{
						Path:       relSlash,
						SizeBytes:  info.Size(),
						ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
						modTime:    info.ModTime(),
					})
				}
			}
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
			res.TotalLinks++
			if _, ok := idx.resolveTarget(target); !ok {
				res.BrokenLinkCount++
				if p.Detail && len(res.BrokenLinks) < p.Limit {
					res.BrokenLinks = append(res.BrokenLinks, BrokenLink{SourcePath: relSlash, Target: target})
				}
			}
		}
		return nil
	}); err != nil && !errors.Is(err, fs.SkipAll) {
		return AuditResult{}, err
	}

	res.FolderCount = len(folders)
	res.TagCount = len(tags)
	sort.Slice(res.OrphanNotes, func(i, j int) bool { return res.OrphanNotes[i].Path < res.OrphanNotes[j].Path })

	if attachments, aErr := v.scanAttachments(startDir); aErr == nil {
		res.AttachmentCount = len(attachments)
		for _, a := range attachments {
			if a.RefCount == 0 {
				res.UnusedAttachmentCount++
				if p.Detail && len(res.UnusedAttachments) < p.Limit {
					a.ReferencedBy = nil
					res.UnusedAttachments = append(res.UnusedAttachments, a)
				}
			}
		}
	}

	if !p.Detail {
		res.BrokenLinks = nil
		res.OrphanNotes = nil
		res.UnusedAttachments = nil
	}
	return res, nil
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
	Path         string            `json:"path"`
	Content      string            `json:"content,omitempty"`
	Frontmatter  map[string]any    `json:"frontmatter,omitempty"`
	Template     string            `json:"template,omitempty"`
	TemplateVars map[string]string `json:"template_vars,omitempty"`
	Overwrite    bool              `json:"overwrite,omitempty"`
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

	props := map[string]any{}
	body := p.Content
	if strings.TrimSpace(p.Template) != "" {
		tplProps, tplBody, tErr := v.renderTemplate(p.Template, normRel, time.Now(), p.TemplateVars)
		if tErr != nil {
			return "", tErr
		}
		for k, val := range tplProps {
			props[k] = val
		}
		if strings.TrimSpace(p.Content) != "" {
			if tplBody != "" && !strings.HasSuffix(tplBody, "\n") {
				tplBody += "\n"
			}
			body = tplBody + p.Content
		} else {
			body = tplBody
		}
	}
	for k, val := range p.Frontmatter {
		props[k] = val
	}

	var fm map[string]any
	if len(props) > 0 {
		fm = props
	}
	rendered, err := RenderNote(fm, body)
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

// PatchResult reports what a patch actually did. Replaced counts the
// occurrences changed: a replace_all that hit three sites and one that hit a
// single site are indistinguishable from the file alone.
type PatchResult struct {
	Path        string `json:"path"`
	Replaced    int    `json:"replaced"`
	ContentHash string `json:"content_hash,omitempty"`
}

type PatchNoteParams struct {
	Path         string `json:"path"`
	Mode         string `json:"mode"` // "append" | "prepend" | "append_heading" | "replace_heading" | "replace_text"
	Content      string `json:"content"`
	Heading      string `json:"heading,omitempty"`
	OldText      string `json:"old_text,omitempty"`
	ReplaceAll   bool   `json:"replace_all,omitempty"`
	ExpectedHash string `json:"expected_hash,omitempty"`
}

func (v *Vault) PatchNote(p PatchNoteParams) (PatchResult, error) {
	absPath, normRel, err := v.guard.ResolveNote(p.Path, true, writeExts)
	if err != nil {
		return PatchResult{}, err
	}
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		return PatchResult{}, err
	}
	if err := checkExpectedHash(p.ExpectedHash, rawBytes); err != nil {
		return PatchResult{}, err
	}
	props, body, hasFM := SplitFrontmatter(string(rawBytes))

	var newBody string
	replaced := 1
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
			return PatchResult{}, errors.New("old_text is required for mode=replace_text")
		}
		n := strings.Count(body, p.OldText)
		if n == 0 {
			return PatchResult{}, fmt.Errorf("old_text not found in %s", normRel)
		}
		// An ambiguous match used to replace the first occurrence silently,
		// which edits the wrong region and still reports success. Refuse it and
		// name the lines, so the caller can widen old_text or say replace_all.
		if n > 1 && !p.ReplaceAll {
			return PatchResult{}, fmt.Errorf(
				"old_text matches %d times in %s (lines %s). Pass replace_all=true to change all of them, or use a longer old_text to name one.",
				n, normRel, occurrenceLines(body, p.OldText))
		}
		if p.ReplaceAll {
			newBody = strings.ReplaceAll(body, p.OldText, p.Content)
			replaced = n
		} else {
			newBody = strings.Replace(body, p.OldText, p.Content, 1)
		}
	case "append_heading", "replace_heading":
		if strings.TrimSpace(p.Heading) == "" {
			return PatchResult{}, fmt.Errorf("heading is required for mode=%s", p.Mode)
		}
		newBody, err = patchHeadingSection(body, p.Heading, p.Content, p.Mode == "replace_heading")
		if err != nil {
			return PatchResult{}, err
		}
	default:
		return PatchResult{}, fmt.Errorf("unsupported patch mode %q", p.Mode)
	}

	var final string
	if hasFM {
		final, err = RenderNote(props, newBody)
		if err != nil {
			return PatchResult{}, err
		}
	} else {
		final = newBody
	}
	finalBytes := []byte(final)
	if err := os.WriteFile(absPath, finalBytes, 0o644); err != nil {
		return PatchResult{}, err
	}
	return PatchResult{Path: normRel, Replaced: replaced, ContentHash: ContentHash(finalBytes)}, nil
}

// occurrenceLines lists the 1-based line numbers holding needle. A line with
// two occurrences is listed once: the numbers point at the region to narrow,
// not at individual matches.
func occurrenceLines(body, needle string) string {
	found := []string{}
	for i, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if strings.Contains(line, needle) {
			found = append(found, strconv.Itoa(i+1))
			if len(found) == 10 {
				break
			}
		}
	}
	return strings.Join(found, ", ")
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
	Path         string         `json:"path"`
	Set          map[string]any `json:"set,omitempty"`
	Remove       []string       `json:"remove,omitempty"`
	ExpectedHash string         `json:"expected_hash,omitempty"`
}

type UpdatePropertiesResult struct {
	Path        string         `json:"path"`
	Frontmatter map[string]any `json:"frontmatter"`
	ContentHash string         `json:"content_hash"`
}

func (v *Vault) UpdateProperties(p UpdatePropertiesParams) (map[string]any, error) {
	res, err := v.UpdatePropertiesWithHash(p)
	if err != nil {
		return nil, err
	}
	return res.Frontmatter, nil
}

func (v *Vault) UpdatePropertiesWithHash(p UpdatePropertiesParams) (UpdatePropertiesResult, error) {
	absPath, normRel, err := v.guard.ResolveNote(p.Path, true, writeExts)
	if err != nil {
		return UpdatePropertiesResult{}, err
	}
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		return UpdatePropertiesResult{}, err
	}
	if err := checkExpectedHash(p.ExpectedHash, rawBytes); err != nil {
		return UpdatePropertiesResult{}, err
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
		return UpdatePropertiesResult{}, err
	}
	outBytes := []byte(rendered)
	if err := os.WriteFile(absPath, outBytes, 0o644); err != nil {
		return UpdatePropertiesResult{}, err
	}
	return UpdatePropertiesResult{
		Path:        normRel,
		Frontmatter: props,
		ContentHash: ContentHash(outBytes),
	}, nil
}

type ToggleTaskParams struct {
	Path         string `json:"path"`
	Line         int    `json:"line"`
	Checked      *bool  `json:"checked,omitempty"`
	ExpectedHash string `json:"expected_hash,omitempty"`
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
	if err := checkExpectedHash(p.ExpectedHash, rawBytes); err != nil {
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
	outBytes := []byte(strings.Join(lines, "\n"))
	if err := os.WriteFile(absPath, outBytes, 0o644); err != nil {
		return TaskItem{}, err
	}
	return TaskItem{
		Path:        normRel,
		Line:        p.Line,
		Checked:     nextChecked,
		Text:        strings.TrimSpace(m[4]),
		ContentHash: ContentHash(outBytes),
	}, nil
}

type DailyAppendParams struct {
	Content  string `json:"content"`
	Date     string `json:"date,omitempty"` // YYYY-MM-DD; defaults to today
	Heading  string `json:"heading,omitempty"`
	Template string `json:"template,omitempty"`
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
	dailyFolder, dailyFormat, autoTpl := v.effectiveDailySettings()
	fileName := day.Format(dailyFormat) + ".md"
	rel := fileName
	if dailyFolder != "" {
		rel = path.Join(filepath.ToSlash(dailyFolder), fileName)
	}
	absPath, normRel, err := v.guard.ResolveNote(rel, true, writeExts)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(absPath); errors.Is(err, os.ErrNotExist) {
		explicitTpl := strings.TrimSpace(p.Template)

		createdFromTemplate := false
		if explicitTpl != "" {
			tplProps, tplBody, tErr := v.renderTemplate(explicitTpl, normRel, day, nil)
			if tErr != nil {
				return "", tErr
			}
			rendered, rErr := RenderNote(tplProps, tplBody)
			if rErr != nil {
				return "", rErr
			}
			if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
				return "", err
			}
			if err := os.WriteFile(absPath, []byte(rendered), 0o644); err != nil {
				return "", err
			}
			createdFromTemplate = true
		} else if autoTpl != "" {
			// Best-effort: if the vault's daily-notes.json points to a missing
			// template file, fall back cleanly to the default header.
			if tplProps, tplBody, tErr := v.renderTemplate(autoTpl, normRel, day, nil); tErr == nil {
				if rendered, rErr := RenderNote(tplProps, tplBody); rErr == nil {
					if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
						return "", err
					}
					if err := os.WriteFile(absPath, []byte(rendered), 0o644); err != nil {
						return "", err
					}
					createdFromTemplate = true
				}
			}
		}

		if !createdFromTemplate {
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
		r, err := v.PatchNote(PatchNoteParams{
			Path:    normRel,
			Mode:    "append",
			Content: fmt.Sprintf("\n## %s\n%s\n", h, strings.TrimRight(p.Content, "\n")),
		})
		return r.Path, err
	}
	r, err := v.PatchNote(PatchNoteParams{
		Path:    normRel,
		Mode:    "append",
		Content: strings.TrimRight(p.Content, "\n") + "\n",
	})
	return r.Path, err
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
 * Batch Patching
 * ------------------------------------------------------------------------- */

// MaxBatchPatches bounds one batch call, matching batch_update_properties.
const MaxBatchPatches = 50

// BatchPatchEdit is one note's patch, identical in shape to a patch_note call.
type BatchPatchEdit = PatchNoteParams

// BatchPatchParams applies several independent patches in one call. Each edit
// carries its own path, so a failure in one does not block the rest — every
// result reports its own outcome, and an ambiguous replace_text refuses that
// edit alone rather than the batch.
type BatchPatchParams struct {
	Edits []BatchPatchEdit `json:"edits"`
}

// BatchPatchItem reports one edit's outcome: the note it touched, how many
// occurrences changed, or why it did not happen.
type BatchPatchItem struct {
	Path        string `json:"path"`
	Replaced    int    `json:"replaced,omitempty"`
	ContentHash string `json:"content_hash,omitempty"`
	Error       string `json:"error,omitempty"`
}

func (v *Vault) BatchPatchNotes(p BatchPatchParams) ([]BatchPatchItem, error) {
	if len(p.Edits) == 0 {
		return nil, errors.New("edits is required")
	}
	if len(p.Edits) > MaxBatchPatches {
		return nil, fmt.Errorf("edits exceeds maximum of %d", MaxBatchPatches)
	}
	out := make([]BatchPatchItem, 0, len(p.Edits))
	for _, edit := range p.Edits {
		r, err := v.PatchNote(edit)
		if err != nil {
			out = append(out, BatchPatchItem{Path: edit.Path, Error: err.Error()})
			continue
		}
		out = append(out, BatchPatchItem{Path: r.Path, Replaced: r.Replaced, ContentHash: r.ContentHash})
	}
	return out, nil
}

/* ------------------------------------------------------------------------- *
 * Helpers
 * ------------------------------------------------------------------------- */

func checkExpectedHash(expected string, rawBytes []byte) error {
	want := strings.TrimSpace(expected)
	if want == "" {
		return nil
	}
	got := ContentHash(rawBytes)
	if !strings.EqualFold(want, got) {
		return fmt.Errorf("hash mismatch: expected %s, got %s — note changed since it was read; re-read before retrying", want, got)
	}
	return nil
}

func (v *Vault) walkFiles(startDir string, fn func(absPath, relSlash string, d fs.DirEntry) error) error {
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
		return fn(p, relSlash, d)
	})
}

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
