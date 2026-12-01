package vault

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
	"sort"
	"strings"
	"unicode"
)

// FindRelatedParams configures structural + lexical related-note discovery.
type FindRelatedParams struct {
	Path          string `json:"path"`
	Folder        string `json:"folder,omitempty"`
	ExcludeLinked bool   `json:"exclude_linked,omitempty"`
	Limit         int    `json:"limit,omitempty"`
}

// RelatedNote represents one candidate note related to the source note, along
// with explainable reasons for the match.
type RelatedNote struct {
	Path          string   `json:"path"`
	Score         float64  `json:"score"`
	AlreadyLinked bool     `json:"already_linked"`
	Reasons       []string `json:"reasons"`
	SharedLinks   []string `json:"shared_links,omitempty"`
	SharedTags    []string `json:"shared_tags,omitempty"`
}

// FindRelatedResult is returned by FindRelatedNotes.
type FindRelatedResult struct {
	Path    string        `json:"path"`
	Count   int           `json:"count"`
	Related []RelatedNote `json:"related"`
}

// FindRelatedNotes discovers notes related to the target note via 2-hop graph
// overlap (shared outgoing links and co-citations), IDF-weighted shared tags,
// shared folder, and title/heading token overlap. Zero external dependencies.
func (v *Vault) FindRelatedNotes(p FindRelatedParams) (FindRelatedResult, error) {
	if p.Limit <= 0 || p.Limit > 50 {
		p.Limit = 10
	}
	absPath, sourceRel, err := v.guard.ResolveNote(p.Path, true, readExts)
	if err != nil {
		return FindRelatedResult{}, err
	}
	if _, err := os.Stat(absPath); err != nil {
		return FindRelatedResult{}, err
	}
	var folderPrefix string
	if strings.TrimSpace(p.Folder) != "" {
		_, normFolder, err := v.guard.ResolveFolder(p.Folder)
		if err != nil {
			return FindRelatedResult{}, err
		}
		if normFolder != "" {
			folderPrefix = normFolder + "/"
		}
	}

	idx := v.indexMarkdownNotes()

	type noteMeta struct {
		path     string
		folder   string
		outgoing map[string]struct{}
		incoming map[string]struct{}
		tags     map[string]struct{}
		tokens   map[string]struct{}
	}

	notes := map[string]*noteMeta{}
	tagDocFreq := map[string]int{}

	err = v.walkMarkdown(v.guard.Root(), func(pAbs, relSlash string, _ fs.DirEntry) error {
		rawBytes, rErr := os.ReadFile(pAbs)
		if rErr != nil {
			return nil
		}
		props, body, _ := SplitFrontmatter(string(rawBytes))
		m := &noteMeta{
			path:     relSlash,
			folder:   path.Dir(relSlash),
			outgoing: map[string]struct{}{},
			incoming: map[string]struct{}{},
			tags:     map[string]struct{}{},
			tokens:   extractTitleAndHeadingTokens(relSlash, body),
		}
		for _, t := range ExtractTags(props, body) {
			tl := strings.ToLower(t)
			m.tags[tl] = struct{}{}
			tagDocFreq[tl]++
		}
		for _, link := range ExtractWikiLinks(body) {
			if target, ok := idx.resolveTarget(link); ok && target != relSlash {
				m.outgoing[target] = struct{}{}
			}
		}
		notes[relSlash] = m
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return FindRelatedResult{}, err
	}

	src, ok := notes[sourceRel]
	if !ok {
		return FindRelatedResult{}, fmt.Errorf("note not found in index: %s", sourceRel)
	}

	// Build incoming edges.
	for fromPath, m := range notes {
		for toPath := range m.outgoing {
			if dest, exists := notes[toPath]; exists {
				dest.incoming[fromPath] = struct{}{}
			}
		}
	}

	totalDocs := float64(len(notes))
	if totalDocs < 1 {
		totalDocs = 1
	}

	related := []RelatedNote{}
	for candPath, cand := range notes {
		if candPath == sourceRel {
			continue
		}
		if folderPrefix != "" && !strings.HasPrefix(candPath, folderPrefix) {
			continue
		}

		_, outLinked := src.outgoing[candPath]
		_, inLinked := src.incoming[candPath]
		alreadyLinked := outLinked || inLinked
		if p.ExcludeLinked && alreadyLinked {
			continue
		}

		score := 0.0
		reasons := []string{}
		sharedLinksSet := map[string]struct{}{}

		// 1. Shared outgoing links (bibliographic coupling).
		sharedOut := 0
		for target := range src.outgoing {
			if _, ok := cand.outgoing[target]; ok {
				sharedOut++
				sharedLinksSet[target] = struct{}{}
			}
		}
		if sharedOut > 0 {
			score += float64(sharedOut) * 2.5
			if sharedOut == 1 {
				reasons = append(reasons, "1 shared outgoing link")
			} else {
				reasons = append(reasons, fmt.Sprintf("%d shared outgoing links", sharedOut))
			}
		}

		// 2. Shared backlinks (co-citation).
		sharedIn := 0
		for referrer := range src.incoming {
			if _, ok := cand.incoming[referrer]; ok {
				sharedIn++
				sharedLinksSet[referrer] = struct{}{}
			}
		}
		if sharedIn > 0 {
			score += float64(sharedIn) * 2.5
			if sharedIn == 1 {
				reasons = append(reasons, "1 shared backlink")
			} else {
				reasons = append(reasons, fmt.Sprintf("%d shared backlinks", sharedIn))
			}
		}

		// 3. Shared tags weighted by rarity (IDF).
		sharedTags := []string{}
		for tag := range src.tags {
			if _, ok := cand.tags[tag]; ok {
				sharedTags = append(sharedTags, tag)
				df := float64(tagDocFreq[tag])
				if df < 1 {
					df = 1
				}
				idf := 1.0 + math.Log((totalDocs+1.0)/(df+1.0))
				score += idf
			}
		}
		sort.Strings(sharedTags)
		if len(sharedTags) > 0 {
			if len(sharedTags) == 1 {
				reasons = append(reasons, "shared tag #"+sharedTags[0])
			} else {
				reasons = append(reasons, fmt.Sprintf("%d shared tags", len(sharedTags)))
			}
		}

		// 4. Title & heading token overlap.
		sharedTokens := 0
		for tok := range src.tokens {
			if _, ok := cand.tokens[tok]; ok {
				sharedTokens++
			}
		}
		if sharedTokens > 0 {
			capTok := sharedTokens
			if capTok > 5 {
				capTok = 5
			}
			score += float64(capTok) * 0.75
			if sharedTokens == 1 {
				reasons = append(reasons, "shared title/heading keyword")
			} else {
				reasons = append(reasons, fmt.Sprintf("%d shared title/heading keywords", sharedTokens))
			}
		}

		// 5. Same folder (lightweight tie-breaker / proximity signal, only if
		// non-root or alongside another signal).
		if src.folder == cand.folder && src.folder != "." {
			score += 0.75
			reasons = append(reasons, "same folder")
		}

		if score <= 0 {
			continue
		}

		sharedLinks := make([]string, 0, len(sharedLinksSet))
		for l := range sharedLinksSet {
			sharedLinks = append(sharedLinks, l)
		}
		sort.Strings(sharedLinks)

		related = append(related, RelatedNote{
			Path:          candPath,
			Score:         math.Round(score*100) / 100,
			AlreadyLinked: alreadyLinked,
			Reasons:       reasons,
			SharedLinks:   sharedLinks,
			SharedTags:    sharedTags,
		})
	}

	sort.Slice(related, func(i, j int) bool {
		if related[i].Score != related[j].Score {
			return related[i].Score > related[j].Score
		}
		return related[i].Path < related[j].Path
	})
	if len(related) > p.Limit {
		related = related[:p.Limit]
	}

	return FindRelatedResult{
		Path:    sourceRel,
		Count:   len(related),
		Related: related,
	}, nil
}

var relatedStopWords = map[string]struct{}{
	"the": {}, "and": {}, "for": {}, "with": {}, "from": {}, "that": {}, "this": {},
	"into": {}, "about": {}, "notes": {}, "note": {}, "overview": {}, "summary": {},
	"todo": {}, "tasks": {}, "index": {}, "readme": {}, "untitled": {},
}

func extractTitleAndHeadingTokens(relPath, body string) map[string]struct{} {
	tokens := map[string]struct{}{}
	addText := func(s string) {
		fields := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})
		for _, tok := range fields {
			if len(tok) < 3 {
				continue
			}
			if _, stop := relatedStopWords[tok]; stop {
				continue
			}
			tokens[tok] = struct{}{}
		}
	}

	base := strings.TrimSuffix(path.Base(relPath), path.Ext(relPath))
	addText(base)

	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if m := headingRe.FindStringSubmatch(line); len(m) == 3 {
			addText(m[2])
		}
	}
	return tokens
}
