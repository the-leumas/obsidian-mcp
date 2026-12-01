package vault

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"sort"
	"strings"
	"unicode"
)

// FindDuplicatesParams configures exact and near-duplicate note detection.
type FindDuplicatesParams struct {
	Folder    string  `json:"folder,omitempty"`
	Threshold float64 `json:"threshold,omitempty"` // 0.3..1.0, default 0.75
	MinWords  int     `json:"min_words,omitempty"` // default 15
	Limit     int     `json:"limit,omitempty"`     // 1..200, default 50
}

// DuplicatePair describes two notes with identical or near-identical content.
type DuplicatePair struct {
	PathA      string  `json:"path_a"`
	PathB      string  `json:"path_b"`
	Similarity float64 `json:"similarity"`
	Kind       string  `json:"kind"` // "exact" | "near"
}

// FindDuplicatesResult is returned by FindDuplicateNotes.
type FindDuplicatesResult struct {
	Count      int             `json:"count"`
	TotalPairs int             `json:"total_pairs"`
	Truncated  bool            `json:"truncated"`
	Pairs      []DuplicatePair `json:"pairs"`
}

// FindDuplicateNotes scans Markdown notes for exact body duplicates and
// near-duplicates using 3-word shingle Jaccard similarity (pure Go, zero deps).
func (v *Vault) FindDuplicateNotes(p FindDuplicatesParams) (FindDuplicatesResult, error) {
	if p.Threshold == 0 {
		p.Threshold = 0.75
	}
	if p.Threshold < 0.3 || p.Threshold > 1.0 {
		return FindDuplicatesResult{}, fmt.Errorf("threshold must be between 0.3 and 1.0 (got %.2f)", p.Threshold)
	}
	if p.MinWords <= 0 {
		p.MinWords = 15
	}
	if p.Limit <= 0 || p.Limit > 200 {
		p.Limit = 50
	}

	startDir, _, err := v.guard.ResolveFolder(p.Folder)
	if err != nil {
		return FindDuplicatesResult{}, err
	}

	type docSig struct {
		path      string
		exactHash string
		shingles  map[string]struct{}
	}

	docs := []docSig{}
	err = v.walkMarkdown(startDir, func(absPath, relSlash string, _ fs.DirEntry) error {
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		_, body, _ := SplitFrontmatter(string(rawBytes))
		words := tokenizeBodyWords(body)
		if len(words) < p.MinWords {
			return nil
		}
		joined := strings.Join(words, " ")
		sum := sha256.Sum256([]byte(joined))
		docs = append(docs, docSig{
			path:      relSlash,
			exactHash: hex.EncodeToString(sum[:16]),
			shingles:  buildWordShingles(words, 3),
		})
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return FindDuplicatesResult{}, err
	}

	sort.Slice(docs, func(i, j int) bool { return docs[i].path < docs[j].path })

	pairs := []DuplicatePair{}
	for i := 0; i < len(docs); i++ {
		for j := i + 1; j < len(docs); j++ {
			a, b := docs[i], docs[j]
			if a.exactHash == b.exactHash {
				pairs = append(pairs, DuplicatePair{
					PathA:      a.path,
					PathB:      b.path,
					Similarity: 1.0,
					Kind:       "exact",
				})
				continue
			}
			// Quick size-ratio upper bound: Jaccard(A,B) <= min(|A|,|B|)/max(|A|,|B|).
			la, lb := len(a.shingles), len(b.shingles)
			if la == 0 || lb == 0 {
				continue
			}
			minL, maxL := la, lb
			if minL > maxL {
				minL, maxL = maxL, minL
			}
			if float64(minL)/float64(maxL) < p.Threshold {
				continue
			}
			sim := jaccardSimilarity(a.shingles, b.shingles)
			if sim >= p.Threshold {
				pairs = append(pairs, DuplicatePair{
					PathA:      a.path,
					PathB:      b.path,
					Similarity: math.Round(sim*1000) / 1000,
					Kind:       "near",
				})
			}
		}
	}

	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].Similarity != pairs[j].Similarity {
			return pairs[i].Similarity > pairs[j].Similarity
		}
		if pairs[i].PathA != pairs[j].PathA {
			return pairs[i].PathA < pairs[j].PathA
		}
		return pairs[i].PathB < pairs[j].PathB
	})

	total := len(pairs)
	truncated := total > p.Limit
	if truncated {
		pairs = pairs[:p.Limit]
	}

	return FindDuplicatesResult{
		Count:      len(pairs),
		TotalPairs: total,
		Truncated:  truncated,
		Pairs:      pairs,
	}, nil
}

func tokenizeBodyWords(body string) []string {
	stripped := codeFenceRe.ReplaceAllString(body, " ")
	return strings.FieldsFunc(strings.ToLower(stripped), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func buildWordShingles(words []string, k int) map[string]struct{} {
	out := map[string]struct{}{}
	if len(words) < k {
		out[strings.Join(words, " ")] = struct{}{}
		return out
	}
	for i := 0; i <= len(words)-k; i++ {
		out[strings.Join(words[i:i+k], " ")] = struct{}{}
	}
	return out
}

func jaccardSimilarity(a, b map[string]struct{}) float64 {
	if len(a) > len(b) {
		a, b = b, a
	}
	inter := 0
	for k := range a {
		if _, ok := b[k]; ok {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}
