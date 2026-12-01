package vault

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var mdLinkRe = regexp.MustCompile(`!?\[[^\]]*\]\(([^)\n]+)\)`)

// ListAttachmentsParams configures attachment discovery and reference filtering.
type ListAttachmentsParams struct {
	Status      string `json:"status,omitempty"` // "" / "all" (default) | "unused" | "used"
	IncludeRefs bool   `json:"include_refs,omitempty"`
	Query       string `json:"query,omitempty"`
	Folder      string `json:"folder,omitempty"`
	Ext         string `json:"ext,omitempty"`
	SortBy      string `json:"sort_by,omitempty"` // path (default) | size | modified | refs
	Limit       int    `json:"limit,omitempty"`
}

// AttachmentSummary describes one non-Markdown attachment file in the vault.
type AttachmentSummary struct {
	Path         string   `json:"path"`
	Ext          string   `json:"ext"`
	SizeBytes    int64    `json:"size_bytes"`
	Modified     string   `json:"modified"`
	RefCount     int      `json:"ref_count"`
	ReferencedBy []string `json:"referenced_by,omitempty"`
	modTime      time.Time
}

// ListAttachmentsResult is returned by ListAttachments.
type ListAttachmentsResult struct {
	Count          int                 `json:"count"`
	TotalMatched   int                 `json:"total_matched"`
	Truncated      bool                `json:"truncated"`
	TotalSizeBytes int64               `json:"total_size_bytes"`
	Attachments    []AttachmentSummary `json:"attachments"`
}

// ListAttachments lists non-Markdown files in the vault (or a folder) with
// reference counts and optional referencing note lists.
func (v *Vault) ListAttachments(p ListAttachmentsParams) (ListAttachmentsResult, error) {
	if p.Limit <= 0 || p.Limit > 500 {
		p.Limit = 100
	}
	status := strings.ToLower(strings.TrimSpace(p.Status))
	if status == "" {
		status = "all"
	}
	switch status {
	case "all", "unused", "used":
	default:
		return ListAttachmentsResult{}, fmt.Errorf("unsupported status %q (expected 'all', 'unused', or 'used')", p.Status)
	}
	sortBy := strings.ToLower(strings.TrimSpace(p.SortBy))
	if sortBy == "" {
		sortBy = "path"
	}
	switch sortBy {
	case "path", "size", "modified", "refs":
	default:
		return ListAttachmentsResult{}, fmt.Errorf("unsupported sort_by %q (expected 'path', 'size', 'modified', or 'refs')", p.SortBy)
	}

	startDir, _, err := v.guard.ResolveFolder(p.Folder)
	if err != nil {
		return ListAttachmentsResult{}, err
	}

	all, err := v.scanAttachments(startDir)
	if err != nil {
		return ListAttachmentsResult{}, err
	}

	wantExt := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(p.Ext), "."))
	wantQuery := strings.ToLower(strings.TrimSpace(p.Query))

	filtered := make([]AttachmentSummary, 0, len(all))
	var totalSize int64
	for _, a := range all {
		if status == "unused" && a.RefCount != 0 {
			continue
		}
		if status == "used" && a.RefCount == 0 {
			continue
		}
		if wantExt != "" && a.Ext != wantExt {
			continue
		}
		if wantQuery != "" && !strings.Contains(strings.ToLower(a.Path), wantQuery) {
			continue
		}
		if !p.IncludeRefs {
			a.ReferencedBy = nil
		}
		totalSize += a.SizeBytes
		filtered = append(filtered, a)
	}

	switch sortBy {
	case "size":
		sort.SliceStable(filtered, func(i, j int) bool {
			if filtered[i].SizeBytes != filtered[j].SizeBytes {
				return filtered[i].SizeBytes > filtered[j].SizeBytes
			}
			return filtered[i].Path < filtered[j].Path
		})
	case "modified":
		sort.SliceStable(filtered, func(i, j int) bool {
			if !filtered[i].modTime.Equal(filtered[j].modTime) {
				return filtered[i].modTime.After(filtered[j].modTime)
			}
			return filtered[i].Path < filtered[j].Path
		})
	case "refs":
		sort.SliceStable(filtered, func(i, j int) bool {
			if filtered[i].RefCount != filtered[j].RefCount {
				return filtered[i].RefCount > filtered[j].RefCount
			}
			return filtered[i].Path < filtered[j].Path
		})
	default:
		sort.SliceStable(filtered, func(i, j int) bool {
			return filtered[i].Path < filtered[j].Path
		})
	}

	totalMatched := len(filtered)
	truncated := totalMatched > p.Limit
	if truncated {
		filtered = filtered[:p.Limit]
	}

	return ListAttachmentsResult{
		Count:          len(filtered),
		TotalMatched:   totalMatched,
		Truncated:      truncated,
		TotalSizeBytes: totalSize,
		Attachments:    filtered,
	}, nil
}

// scanAttachments walks startDir for all non-Markdown files (excluding .md,
// .canvas, .base, protected dirs, and ignored paths) and cross-references them
// against all Markdown notes in the vault.
func (v *Vault) scanAttachments(startDir string) ([]AttachmentSummary, error) {
	byPath := map[string]*AttachmentSummary{}
	byLowerPath := map[string]string{}
	byLowerBase := map[string][]string{}

	err := v.walkFiles(startDir, func(_ string, relSlash string, d fs.DirEntry) error {
		ext := strings.ToLower(path.Ext(relSlash))
		if ext == ".md" || ext == ".canvas" || ext == ".base" {
			return nil
		}
		// Skip dotfiles like .DS_Store, .agentignore, .obsidianmcpignore.
		if strings.HasPrefix(path.Base(relSlash), ".") {
			return nil
		}
		var size int64
		var modTime time.Time
		if info, iErr := d.Info(); iErr == nil {
			size = info.Size()
			modTime = info.ModTime()
		}
		a := &AttachmentSummary{
			Path:      relSlash,
			Ext:       strings.TrimPrefix(ext, "."),
			SizeBytes: size,
			Modified:  modTime.UTC().Format(time.RFC3339),
			modTime:   modTime,
		}
		byPath[relSlash] = a
		lowerPath := strings.ToLower(relSlash)
		byLowerPath[lowerPath] = relSlash
		lowerBase := strings.ToLower(path.Base(relSlash))
		byLowerBase[lowerBase] = append(byLowerBase[lowerBase], relSlash)
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return nil, err
	}
	if len(byPath) == 0 {
		return []AttachmentSummary{}, nil
	}

	refs := map[string]map[string]struct{}{}
	recordRef := func(attPath, notePath string) {
		if refs[attPath] == nil {
			refs[attPath] = map[string]struct{}{}
		}
		refs[attPath][notePath] = struct{}{}
	}

	resolveTarget := func(noteRel, rawTarget string) {
		t := cleanAttachmentTarget(rawTarget)
		if t == "" {
			return
		}
		// Ignore web URLs and data URIs.
		low := strings.ToLower(t)
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") ||
			strings.HasPrefix(low, "mailto:") || strings.HasPrefix(low, "data:") {
			return
		}

		// 1. Exact vault-relative path match.
		if matched, ok := byLowerPath[low]; ok {
			recordRef(matched, noteRel)
			return
		}

		// 2. Relative to the note's folder (e.g. ./img.png or ../assets/img.png).
		noteDir := path.Dir(noteRel)
		if noteDir != "." {
			joined := strings.ToLower(path.Clean(path.Join(noteDir, t)))
			if matched, ok := byLowerPath[joined]; ok {
				recordRef(matched, noteRel)
				return
			}
		}

		// 3. Suffix / basename match (Obsidian shortest-path resolution).
		base := strings.ToLower(path.Base(t))
		if candidates, ok := byLowerBase[base]; ok {
			if len(candidates) == 1 {
				recordRef(candidates[0], noteRel)
				return
			}
			// Multiple files share the basename: prefer suffix match.
			for _, c := range candidates {
				if strings.HasSuffix(strings.ToLower(c), "/"+low) || strings.EqualFold(c, t) {
					recordRef(c, noteRel)
				}
			}
		}
	}

	// Always scan the entire vault for references: an attachment in a subfolder
	// is still "used" if a note outside that folder embeds it.
	err = v.walkMarkdown(v.guard.Root(), func(absPath, relSlash string, _ fs.DirEntry) error {
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		props, body, _ := SplitFrontmatter(string(rawBytes))

		// 1. Wikilinks and embeds ([[...]] and ![[...]]) in body.
		for _, target := range ExtractWikiLinks(body) {
			resolveTarget(relSlash, target)
		}

		// 2. Standard Markdown links and embeds ([alt](path) and ![alt](path)).
		stripped := codeFenceRe.ReplaceAllString(body, "")
		for _, m := range mdLinkRe.FindAllStringSubmatch(stripped, -1) {
			if len(m) > 1 {
				resolveTarget(relSlash, m[1])
			}
		}

		// 3. Frontmatter values (e.g. cover: "[[banner.png]]" or image: Assets/banner.png).
		if props != nil {
			walkFrontmatterStrings(props, func(s string) {
				if strings.Contains(s, "[[") {
					for _, target := range ExtractWikiLinks(s) {
						resolveTarget(relSlash, target)
					}
				} else if strings.Contains(s, ".") {
					resolveTarget(relSlash, s)
				}
			})
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return nil, err
	}

	out := make([]AttachmentSummary, 0, len(byPath))
	for p, a := range byPath {
		if set := refs[p]; len(set) > 0 {
			list := make([]string, 0, len(set))
			for note := range set {
				list = append(list, note)
			}
			sort.Strings(list)
			a.RefCount = len(list)
			a.ReferencedBy = list
		}
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func cleanAttachmentTarget(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Markdown link optional title: (path "title")
	if strings.HasPrefix(s, "<") {
		if end := strings.Index(s, ">"); end > 1 {
			s = s[1:end]
		}
	} else if idx := strings.IndexAny(s, " \t"); idx > 0 {
		// Only split on whitespace if it looks like a title quote follows.
		rest := strings.TrimSpace(s[idx:])
		if strings.HasPrefix(rest, `"`) || strings.HasPrefix(rest, `'`) {
			s = s[:idx]
		}
	}
	if i := strings.Index(s, "|"); i != -1 {
		s = s[:i]
	}
	if i := strings.Index(s, "#"); i != -1 {
		s = s[:i]
	}
	if i := strings.Index(s, "?"); i != -1 {
		s = s[:i]
	}
	if decoded, err := url.PathUnescape(s); err == nil {
		s = decoded
	}
	s = filepath.ToSlash(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "./")
	return s
}

func walkFrontmatterStrings(v any, fn func(string)) {
	switch tv := v.(type) {
	case string:
		fn(tv)
	case []any:
		for _, item := range tv {
			walkFrontmatterStrings(item, fn)
		}
	case []string:
		for _, item := range tv {
			fn(item)
		}
	case map[string]any:
		for _, item := range tv {
			walkFrontmatterStrings(item, fn)
		}
	}
}
