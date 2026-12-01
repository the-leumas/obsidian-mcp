package vault

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
)

// GraphNeighborsWithDepth returns 1-hop neighbors (outgoing, backlinks,
// unresolved) and, when depth == 2, also includes sorted 2-hop neighbors
// forming the local graph cluster around the note.
func (v *Vault) GraphNeighborsWithDepth(relPath string, depth int) (GraphNeighborsResult, error) {
	if depth <= 0 {
		depth = 1
	}
	if depth > 2 {
		return GraphNeighborsResult{}, fmt.Errorf("depth must be 1 or 2 (got %d)", depth)
	}
	res, err := v.GraphNeighbors(relPath)
	if err != nil {
		return GraphNeighborsResult{}, err
	}
	res.Depth = depth
	if depth == 1 {
		return res, nil
	}

	adj, err := v.buildUndirectedGraph()
	if err != nil {
		return GraphNeighborsResult{}, err
	}

	seen := map[string]struct{}{res.Path: {}}
	hop1 := make([]string, 0, len(res.OutgoingLinks)+len(res.Backlinks))
	for _, n := range res.OutgoingLinks {
		if _, ok := seen[n]; !ok {
			seen[n] = struct{}{}
			hop1 = append(hop1, n)
		}
	}
	for _, n := range res.Backlinks {
		if _, ok := seen[n]; !ok {
			seen[n] = struct{}{}
			hop1 = append(hop1, n)
		}
	}

	hop2Set := map[string]struct{}{}
	for _, n1 := range hop1 {
		for n2 := range adj[n1] {
			if _, already := seen[n2]; !already {
				hop2Set[n2] = struct{}{}
			}
		}
	}
	hop2 := make([]string, 0, len(hop2Set))
	for n2 := range hop2Set {
		hop2 = append(hop2, n2)
	}
	sort.Strings(hop2)
	if len(hop2) > 200 {
		hop2 = hop2[:200]
	}
	res.SecondHopNeighbors = hop2
	return res, nil
}

// TraceLinkPathParams configures shortest-path search between two notes.
type TraceLinkPathParams struct {
	From     string `json:"from"`
	To       string `json:"to"`
	MaxDepth int    `json:"max_depth,omitempty"` // 1..10, default 6
	Directed bool   `json:"directed,omitempty"`  // false (default: follow outgoing + backlinks) | true (outgoing only)
}

// TraceLinkPathResult reports the shortest link path connecting two notes.
type TraceLinkPathResult struct {
	From     string   `json:"from"`
	To       string   `json:"to"`
	Found    bool     `json:"found"`
	Hops     int      `json:"hops"`
	Path     []string `json:"path,omitempty"`
	Directed bool     `json:"directed"`
}

// TraceLinkPath finds the shortest wikilink path between two notes using BFS.
func (v *Vault) TraceLinkPath(p TraceLinkPathParams) (TraceLinkPathResult, error) {
	if p.MaxDepth <= 0 || p.MaxDepth > 10 {
		p.MaxDepth = 6
	}
	fromAbs, fromRel, err := v.guard.ResolveNote(p.From, true, readExts)
	if err != nil {
		return TraceLinkPathResult{}, fmt.Errorf("from: %w", err)
	}
	if _, err := os.Stat(fromAbs); err != nil {
		return TraceLinkPathResult{}, fmt.Errorf("from: %w", err)
	}
	toAbs, toRel, err := v.guard.ResolveNote(p.To, true, readExts)
	if err != nil {
		return TraceLinkPathResult{}, fmt.Errorf("to: %w", err)
	}
	if _, err := os.Stat(toAbs); err != nil {
		return TraceLinkPathResult{}, fmt.Errorf("to: %w", err)
	}

	if fromRel == toRel {
		return TraceLinkPathResult{
			From:     fromRel,
			To:       toRel,
			Found:    true,
			Hops:     0,
			Path:     []string{fromRel},
			Directed: p.Directed,
		}, nil
	}

	var adj map[string]map[string]struct{}
	if p.Directed {
		adj, err = v.buildDirectedGraph()
	} else {
		adj, err = v.buildUndirectedGraph()
	}
	if err != nil {
		return TraceLinkPathResult{}, err
	}

	type node struct {
		path  string
		depth int
	}
	parent := map[string]string{fromRel: ""}
	queue := []node{{path: fromRel, depth: 0}}

	found := false
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.depth >= p.MaxDepth {
			continue
		}
		// Sort neighbors for deterministic shortest-path tie-breaking.
		neighbors := make([]string, 0, len(adj[cur.path]))
		for nb := range adj[cur.path] {
			neighbors = append(neighbors, nb)
		}
		sort.Strings(neighbors)
		for _, nb := range neighbors {
			if _, visited := parent[nb]; visited {
				continue
			}
			parent[nb] = cur.path
			if nb == toRel {
				found = true
				queue = nil
				break
			}
			queue = append(queue, node{path: nb, depth: cur.depth + 1})
		}
	}

	if !found {
		return TraceLinkPathResult{
			From:     fromRel,
			To:       toRel,
			Found:    false,
			Hops:     0,
			Directed: p.Directed,
		}, nil
	}

	// Reconstruct path from toRel back to fromRel.
	chain := []string{}
	for cur := toRel; cur != ""; cur = parent[cur] {
		chain = append(chain, cur)
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}

	return TraceLinkPathResult{
		From:     fromRel,
		To:       toRel,
		Found:    true,
		Hops:     len(chain) - 1,
		Path:     chain,
		Directed: p.Directed,
	}, nil
}

func (v *Vault) buildDirectedGraph() (map[string]map[string]struct{}, error) {
	idx := v.indexMarkdownNotes()
	adj := map[string]map[string]struct{}{}
	err := v.walkMarkdown(v.guard.Root(), func(absPath, relSlash string, _ fs.DirEntry) error {
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		_, body, _ := SplitFrontmatter(string(rawBytes))
		if adj[relSlash] == nil {
			adj[relSlash] = map[string]struct{}{}
		}
		for _, link := range ExtractWikiLinks(body) {
			if target, ok := idx.resolveTarget(link); ok && target != relSlash {
				adj[relSlash][target] = struct{}{}
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return nil, err
	}
	return adj, nil
}

func (v *Vault) buildUndirectedGraph() (map[string]map[string]struct{}, error) {
	directed, err := v.buildDirectedGraph()
	if err != nil {
		return nil, err
	}
	adj := map[string]map[string]struct{}{}
	for from, targets := range directed {
		if adj[from] == nil {
			adj[from] = map[string]struct{}{}
		}
		for to := range targets {
			adj[from][to] = struct{}{}
			if adj[to] == nil {
				adj[to] = map[string]struct{}{}
			}
			adj[to][from] = struct{}{}
		}
	}
	return adj, nil
}

// Keep unused strings import out if not needed.
var _ = strings.TrimSpace
