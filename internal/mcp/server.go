package mcp

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"

	"github.com/the-leumas/obsidian-mcp/internal/vault"
)

const (
	ServerName      = "obsidian-mcp"
	ServerVersion   = "0.5.0"
	ProtocolVersion = "2025-11-25"
)

var supportedProtocolVersions = []string{
	"2024-11-05",
	"2025-03-26",
	"2025-06-18",
	"2025-11-25",
	"2026-07-28",
}

func negotiateProtocolVersion(requested string) string {
	req := strings.TrimSpace(requested)
	if req == "" {
		return ProtocolVersion
	}
	for _, v := range supportedProtocolVersions {
		if v == req {
			return v
		}
	}
	if len(req) == len("2006-01-02") && req[4] == '-' && req[7] == '-' {
		best := ""
		for _, v := range supportedProtocolVersions {
			if v <= req {
				best = v
			}
		}
		if best != "" {
			return best
		}
		return supportedProtocolVersions[0]
	}
	return ProtocolVersion
}

// Original geometric knowledge-vault SVG icon (document + connected graph nodes),
// avoiding third-party trademarked app logos.
const serverIconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none">` +
	`<rect x="2" y="2" width="20" height="20" rx="5" fill="#4338CA"/>` +
	`<path d="M7 7.5C7 6.67 7.67 6 8.5 6H13L17 10V16.5C17 17.33 16.33 18 15.5 18H8.5C7.67 18 7 17.33 7 16.5V7.5Z" stroke="#E0E7FF" stroke-width="1.5" stroke-linejoin="round"/>` +
	`<path d="M13 6V10H17" stroke="#E0E7FF" stroke-width="1.5" stroke-linejoin="round"/>` +
	`<circle cx="10" cy="13.5" r="1.2" fill="#A5B4FC"/>` +
	`<circle cx="14" cy="12" r="1.2" fill="#A5B4FC"/>` +
	`<circle cx="13.5" cy="15.5" r="1.2" fill="#A5B4FC"/>` +
	`<path d="M11 13.1L13 12.4M11 14L12.5 15M13.8 13.1L13.6 14.4" stroke="#E0E7FF" stroke-width="1.1" stroke-linecap="round"/>` +
	`</svg>`

func serverIconDataURI() string {
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(serverIconSVG))
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    bool   `json:"readOnlyHint"`
	DestructiveHint bool   `json:"destructiveHint"`
	IdempotentHint  bool   `json:"idempotentHint"`
	OpenWorldHint   bool   `json:"openWorldHint"`
}

type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
	Annotations ToolAnnotations `json:"annotations"`
}

// VaultEntry represents a named Obsidian vault registered with the server.
type VaultEntry struct {
	Name    string       `json:"name"`
	Path    string       `json:"path"`
	Default bool         `json:"default"`
	Vault   *vault.Vault `json:"-"`
}

// Server serves one or more Obsidian vaults over MCP stdio JSON-RPC 2.0.
type Server struct {
	vaults         []VaultEntry
	vaultRefresher func() []VaultEntry
	vaultMu        sync.RWMutex
	out            io.Writer
	mu             sync.Mutex
}

// NewServer creates a Server backed by a single Obsidian vault.
func NewServer(v *vault.Vault, out io.Writer) *Server {
	root := v.Guard().Root()
	name := filepath.Base(root)
	if name == "" || name == "." || name == "/" {
		name = "default"
	}
	return NewMultiServer([]VaultEntry{{
		Name:    name,
		Path:    root,
		Default: true,
		Vault:   v,
	}}, out)
}

func normalizeVaultEntries(vaults []VaultEntry) []VaultEntry {
	copied := make([]VaultEntry, len(vaults))
	copy(copied, vaults)
	hasDefault := false
	for _, entry := range copied {
		if entry.Default {
			hasDefault = true
			break
		}
	}
	if !hasDefault && len(copied) > 0 {
		copied[0].Default = true
	}
	return copied
}

// NewMultiServer creates a Server backed by one or more named Obsidian vaults.
func NewMultiServer(vaults []VaultEntry, out io.Writer) *Server {
	return &Server{vaults: normalizeVaultEntries(vaults), out: out}
}

// SetVaultRefresher registers a callback invoked to refresh the live vault list
// on list_vaults calls and whenever vault lookup misses (e.g. after a vault is
// created, renamed, or opened in Obsidian).
func (s *Server) SetVaultRefresher(fn func() []VaultEntry) {
	s.vaultMu.Lock()
	defer s.vaultMu.Unlock()
	s.vaultRefresher = fn
}

func (s *Server) refreshVaults() []VaultEntry {
	s.vaultMu.RLock()
	fn := s.vaultRefresher
	cur := s.vaults
	s.vaultMu.RUnlock()
	if fn == nil {
		return cur
	}
	fresh := normalizeVaultEntries(fn())
	s.vaultMu.Lock()
	s.vaults = fresh
	s.vaultMu.Unlock()
	return fresh
}

func (s *Server) currentVaults() []VaultEntry {
	s.vaultMu.RLock()
	defer s.vaultMu.RUnlock()
	return s.vaults
}

// Tools returns all MCP tool definitions with JSON Schemas and annotations.
func Tools() []ToolDef {
	tools := []ToolDef{
		{
			Name:        "list_vaults",
			Description: "List all configured or auto-discovered Obsidian vaults (names, paths, and which vault is the default).",
			Annotations: ToolAnnotations{
				Title:           "List vaults",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "search_vault",
			Description: "Search Markdown notes across the Obsidian vault by substring or regex, optionally filtered by folder or tag. Returns path, line number, and snippet.",
			Annotations: ToolAnnotations{
				Title:           "Search vault",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":          map[string]any{"type": "string", "description": "Text or regex pattern to search for."},
					"folder":         map[string]any{"type": "string", "description": "Optional vault-relative folder to scope the search."},
					"tag":            map[string]any{"type": "string", "description": "Optional tag filter (with or without leading #)."},
					"regex":          map[string]any{"type": "boolean", "description": "Treat query as a regular expression (default false)."},
					"case_sensitive": map[string]any{"type": "boolean", "description": "Match case sensitively (default false)."},
					"limit":          map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "description": "Maximum matching lines to return (default 50)."},
				},
				"required": []string{"query"},
			},
		},
		{
			Name:        "read_note",
			Description: "Read a note with line-numbered content, an explicit line range, and a content hash, plus parsed YAML frontmatter, tags, outgoing wikilinks, and optional backlinks. Line numbers are file-relative (line 1 is the first line of the file, including frontmatter), matching query_tasks, toggle_task, and the rendered body. Cite as 'path lines N-M'.",
			Annotations: ToolAnnotations{
				Title:           "Read note",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":              map[string]any{"type": "string", "description": "Vault-relative path to the note (e.g. 'Projects/Paragon.md' or 'Projects/Paragon')."},
					"heading":           map[string]any{"type": "string", "description": "Optional heading text to read only that section instead of the entire note."},
					"start_line":        map[string]any{"type": "integer", "minimum": 1, "description": "Optional 1-based first line to read. Narrows within a heading section."},
					"end_line":          map[string]any{"type": "integer", "minimum": 1, "description": "Optional 1-based last line to read."},
					"max_bytes":         map[string]any{"type": "integer", "minimum": 256, "maximum": 131072, "description": "Byte budget before truncation, applied at a line boundary (default 32768)."},
					"outline_only":      map[string]any{"type": "boolean", "description": "Return only the heading lines, with their line numbers."},
					"include_backlinks": map[string]any{"type": "boolean", "description": "Include incoming backlinks from other notes (default true)."},
				},
				"required": []string{"path"},
			},
		},
		{
			Name:        "list_notes",
			Description: "List Markdown notes in the vault or a subfolder, optionally filtered by tag and sorted by modification time or name.",
			Annotations: ToolAnnotations{
				Title:           "List notes",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"folder":          map[string]any{"type": "string", "description": "Optional vault-relative folder to list."},
					"tag":             map[string]any{"type": "string", "description": "Optional tag filter."},
					"sort_by":         map[string]any{"type": "string", "enum": []string{"modified", "oldest", "name"}, "description": "Sort order (default 'modified')."},
					"modified_before": map[string]any{"type": "string", "description": "Optional RFC3339 or YYYY-MM-DD cutoff to find stale notes modified before this time."},
					"limit":           map[string]any{"type": "integer", "minimum": 1, "maximum": 500, "description": "Maximum notes to return (default 100)."},
				},
			},
		},
		{
			Name:        "list_tags",
			Description: "List all tags used in the vault or a subfolder with note counts.",
			Annotations: ToolAnnotations{
				Title:           "List tags",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"folder": map[string]any{"type": "string", "description": "Optional vault-relative folder to scope tag counting."},
				},
			},
		},
		{
			Name:        "list_folders",
			Description: "List folders containing Markdown notes in the vault or a subfolder with note counts.",
			Annotations: ToolAnnotations{
				Title:           "List folders",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"folder": map[string]any{"type": "string", "description": "Optional vault-relative folder to scope folder listing."},
				},
			},
		},
		{
			Name:        "query_tasks",
			Description: "Find Markdown checkbox tasks across the vault with exact path and 1-based line numbers for toggling.",
			Annotations: ToolAnnotations{
				Title:           "Query tasks",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"status": map[string]any{"type": "string", "enum": []string{"todo", "done", "all"}, "description": "Filter by task status (default 'todo')."},
					"folder": map[string]any{"type": "string", "description": "Optional vault-relative folder."},
					"tag":    map[string]any{"type": "string", "description": "Optional note tag filter."},
					"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 500, "description": "Maximum tasks to return (default 100)."},
				},
			},
		},
		{
			Name:        "graph_neighbors",
			Description: "Return knowledge graph neighbors for a note: resolved outgoing wikilinks, incoming backlinks, unresolved links, and (with depth=2) 2-hop cluster neighbors.",
			Annotations: ToolAnnotations{
				Title:           "Graph neighbors",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":  map[string]any{"type": "string", "description": "Vault-relative path to the note."},
					"depth": map[string]any{"type": "integer", "minimum": 1, "maximum": 2, "description": "Hop depth: 1 (default) for direct neighbors, 2 to also include 2-hop cluster neighbors."},
				},
				"required": []string{"path"},
			},
		},
		{
			Name:        "trace_link_path",
			Description: "Find the shortest wikilink path connecting two notes in the vault.",
			Annotations: ToolAnnotations{
				Title:           "Trace link path",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"from":      map[string]any{"type": "string", "description": "Vault-relative path to the starting note."},
					"to":        map[string]any{"type": "string", "description": "Vault-relative path to the destination note."},
					"max_depth": map[string]any{"type": "integer", "minimum": 1, "maximum": 10, "description": "Maximum hops to search (default 6)."},
					"directed":  map[string]any{"type": "boolean", "description": "Follow outgoing links only when true; follow both outgoing links and backlinks when false (default false)."},
				},
				"required": []string{"from", "to"},
			},
		},
		{
			Name:        "find_duplicate_notes",
			Description: "Detect exact and near-duplicate Markdown notes across the vault or a folder using normalized body hashing and word-shingle similarity.",
			Annotations: ToolAnnotations{
				Title:           "Find duplicate notes",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"folder":    map[string]any{"type": "string", "description": "Optional vault-relative folder to scope duplicate detection."},
					"threshold": map[string]any{"type": "number", "minimum": 0.3, "maximum": 1.0, "description": "Minimum Jaccard similarity (0.3–1.0, default 0.75)."},
					"min_words": map[string]any{"type": "integer", "minimum": 1, "description": "Ignore short notes with fewer than this many words (default 15)."},
					"limit":     map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "description": "Maximum duplicate pairs to return (default 50)."},
				},
			},
		},
		{
			Name:        "batch_read_notes",
			Description: "Read up to 20 notes in one call with bounded body sizes per note.",
			Annotations: ToolAnnotations{
				Title:           "Batch read notes",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"paths":              map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": 20, "description": "Vault-relative paths to read."},
					"include_backlinks":  map[string]any{"type": "boolean", "description": "Include incoming backlinks per note (default false)."},
					"max_bytes_per_note": map[string]any{"type": "integer", "minimum": 256, "maximum": 131072, "description": "Maximum body bytes per note before truncation (default 32768)."},
				},
				"required": []string{"paths"},
			},
		},
		{
			Name:        "batch_patch_notes",
			Description: "Apply up to 50 independent patches in one call. Each edit is a full patch_note spec with its own path, so one failure does not block the rest and every result reports its own outcome.",
			Annotations: ToolAnnotations{
				Title:           "Batch patch notes",
				ReadOnlyHint:    false,
				DestructiveHint: false,
				IdempotentHint:  false,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"edits": map[string]any{
						"type":     "array",
						"minItems": 1,
						"maxItems": 50,
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"path":        map[string]any{"type": "string", "description": "Vault-relative path to the note."},
								"mode":        map[string]any{"type": "string", "enum": []string{"append", "prepend", "append_heading", "replace_heading", "replace_text"}, "description": "Patch strategy."},
								"content":     map[string]any{"type": "string", "description": "Text to insert or replace with."},
								"heading":     map[string]any{"type": "string", "description": "Target heading text (required for append_heading and replace_heading)."},
								"old_text":      map[string]any{"type": "string", "description": "Exact existing text to replace (required for replace_text)."},
								"replace_all":   map[string]any{"type": "boolean", "description": "Replace all occurrences in replace_text mode (default false)."},
								"expected_hash": map[string]any{"type": "string", "description": "Optional content_hash from read_note or search_vault. Rejects the write if the note changed since it was read."},
							},
							"required": []string{"path", "mode", "content"},
						},
					},
				},
				"required": []string{"edits"},
			},
		},
		{
			Name:        "audit_vault",
			Description: "Audit the vault in one pass: note, folder, tag, link, broken-link, orphan, attachment, and unused-attachment counts. With detail=true, also return the broken links, orphan notes, and unused attachments (bounded by limit).",
			Annotations: ToolAnnotations{
				Title:           "Audit vault",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"folder": map[string]any{"type": "string", "description": "Optional vault-relative folder to scope the audit."},
					"detail": map[string]any{"type": "boolean", "description": "Include the broken-link, orphan, and unused-attachment lists, not just their counts (default false)."},
					"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 500, "description": "Maximum broken links, orphan notes, and unused attachments to return when detail=true (default 100)."},
				},
			},
		},
		{
			Name:        "vault_context",
			Description: "Gather a compact, scored context package for a topic: top matching notes, snippets, graph links, related folders, shared tags, and unresolved links.",
			Annotations: ToolAnnotations{
				Title:           "Vault context",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"topic":            map[string]any{"type": "string", "description": "Topic, project, or keyword to gather context for."},
					"folder":           map[string]any{"type": "string", "description": "Optional vault-relative folder to scope the search."},
					"limit":            map[string]any{"type": "integer", "minimum": 1, "maximum": 20, "description": "Maximum matching notes to return (default 8)."},
					"include_snippets": map[string]any{"type": "boolean", "description": "Include matching line snippets per note (default true)."},
				},
				"required": []string{"topic"},
			},
		},
		{
			Name:        "query_properties",
			Description: "Query Markdown notes by YAML frontmatter properties (eq, neq, contains, gt, gte, lt, lte, exists, missing), optionally scoped by folder or tag.",
			Annotations: ToolAnnotations{
				Title:           "Query note properties",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"where": map[string]any{
						"type":        "array",
						"description": "Filter predicates (all must match). Omit to list all notes with frontmatter.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"key":   map[string]any{"type": "string", "description": "Frontmatter property key."},
								"op":    map[string]any{"type": "string", "enum": []string{"eq", "neq", "contains", "gt", "gte", "lt", "lte", "exists", "missing"}, "description": "Comparison operator (default 'eq')."},
								"value": map[string]any{"description": "Comparison value (string, number, boolean). Omitted for 'exists' and 'missing'."},
							},
							"required": []string{"key"},
						},
					},
					"folder":  map[string]any{"type": "string", "description": "Optional vault-relative folder."},
					"tag":     map[string]any{"type": "string", "description": "Optional tag filter (with or without leading #)."},
					"select":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of frontmatter keys to include in each result (defaults to all keys)."},
					"sort_by": map[string]any{"type": "string", "description": "Sort order: 'modified' (default), 'oldest', 'name', or 'property:<key>'."},
					"limit":   map[string]any{"type": "integer", "minimum": 1, "maximum": 500, "description": "Maximum notes to return (default 100)."},
				},
			},
		},
		{
			Name:        "find_related_notes",
			Description: "Find notes related to a given note via shared outgoing links, shared backlinks, rare shared tags, folder proximity, and title/heading keywords, with explainable match reasons.",
			Annotations: ToolAnnotations{
				Title:           "Find related notes",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":           map[string]any{"type": "string", "description": "Vault-relative path of the source note."},
					"folder":         map[string]any{"type": "string", "description": "Optional vault-relative folder to restrict candidates."},
					"exclude_linked": map[string]any{"type": "boolean", "description": "Exclude notes already directly linked (1-hop outgoing or backlink). Useful for discovering missing links (default false)."},
					"limit":          map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "Maximum related notes to return (default 10)."},
				},
				"required": []string{"path"},
			},
		},
		{
			Name:        "list_attachments",
			Description: "List non-Markdown attachment files (images, PDFs, media, etc.) in the vault with reference counts. Filter by status ('all', 'unused', 'used') and optionally include the notes referencing each attachment.",
			Annotations: ToolAnnotations{
				Title:           "List attachments",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"status":       map[string]any{"type": "string", "enum": []string{"all", "unused", "used"}, "description": "Filter by reference status: 'all' (default), 'unused' (0 references), or 'used' (1+ references)."},
					"include_refs": map[string]any{"type": "boolean", "description": "Include the list of notes that embed or link to each attachment (default false)."},
					"query":        map[string]any{"type": "string", "description": "Optional case-insensitive substring filter on attachment path or filename."},
					"folder":       map[string]any{"type": "string", "description": "Optional vault-relative folder to scope the scan."},
					"ext":          map[string]any{"type": "string", "description": "Optional file extension filter (e.g. 'png', 'pdf'; leading dot optional)."},
					"sort_by":      map[string]any{"type": "string", "enum": []string{"path", "size", "modified", "refs"}, "description": "Sort order (default 'path')."},
					"limit":        map[string]any{"type": "integer", "minimum": 1, "maximum": 500, "description": "Maximum attachments to return (default 100)."},
				},
			},
		},
		{
			Name:        "list_templates",
			Description: "List Markdown templates in the vault's templates folder along with any {{variable}} placeholders they contain.",
			Annotations: ToolAnnotations{
				Title:           "List templates",
				ReadOnlyHint:    true,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"folder": map[string]any{"type": "string", "description": "Optional vault-relative template folder (defaults to configured templates folder, or 'Templates')."},
				},
			},
		},
		{
			Name:        "create_folder",
			Description: "Create one or more empty folders (and any missing parent folders) inside the vault, useful for scaffolding a folder layout without dummy notes.",
			Annotations: ToolAnnotations{
				Title:           "Create folder",
				ReadOnlyHint:    false,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":  map[string]any{"type": "string", "description": "Single vault-relative folder path to create (e.g. 'Projects/Novel/Characters')."},
					"paths": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": 50, "description": "Multiple vault-relative folder paths to create in one call."},
				},
			},
		},
		{
			Name:        "create_note",
			Description: "Create a new Markdown note in the vault with optional YAML frontmatter and optional template rendering. Refuses to overwrite existing notes unless overwrite=true.",
			Annotations: ToolAnnotations{
				Title:           "Create note",
				ReadOnlyHint:    false,
				DestructiveHint: false,
				IdempotentHint:  false,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":          map[string]any{"type": "string", "description": "Vault-relative path for the new note."},
					"content":       map[string]any{"type": "string", "description": "Markdown body content (appended below template body if template is set)."},
					"frontmatter":   map[string]any{"type": "object", "description": "Optional YAML frontmatter key/value map (merges over template frontmatter if template is set)."},
					"template":      map[string]any{"type": "string", "description": "Optional template name (from list_templates) or vault-relative path."},
					"template_vars": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Optional {{key}} substitutions for the template (built-ins: title, date, time)."},
					"overwrite":     map[string]any{"type": "boolean", "description": "Allow replacing an existing note (default false)."},
				},
				"required": []string{"path"},
			},
		},
		{
			Name:        "patch_note",
			Description: "Apply targeted edits to an existing note without rewriting the entire file: append, prepend, append under a heading, replace a heading section, or replace exact text.",
			Annotations: ToolAnnotations{
				Title:           "Patch note",
				ReadOnlyHint:    false,
				DestructiveHint: false,
				IdempotentHint:  false,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":          map[string]any{"type": "string", "description": "Vault-relative path to the note."},
					"mode":          map[string]any{"type": "string", "enum": []string{"append", "prepend", "append_heading", "replace_heading", "replace_text"}, "description": "Patch strategy."},
					"content":       map[string]any{"type": "string", "description": "Text to insert or replace with."},
					"heading":       map[string]any{"type": "string", "description": "Target heading text (required for append_heading and replace_heading)."},
					"old_text":      map[string]any{"type": "string", "description": "Exact existing text to replace (required for replace_text)."},
					"replace_all":   map[string]any{"type": "boolean", "description": "Replace all occurrences in replace_text mode (default false)."},
					"expected_hash": map[string]any{"type": "string", "description": "Optional content_hash from read_note or search_vault. Rejects the write if the note changed since it was read."},
				},
				"required": []string{"path", "mode", "content"},
			},
		},
		{
			Name:        "update_properties",
			Description: "Merge or remove YAML frontmatter properties on a note without modifying its Markdown body.",
			Annotations: ToolAnnotations{
				Title:           "Update note properties",
				ReadOnlyHint:    false,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":          map[string]any{"type": "string", "description": "Vault-relative path to the note."},
					"set":           map[string]any{"type": "object", "description": "Frontmatter keys and values to set or overwrite."},
					"remove":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Frontmatter keys to delete."},
					"expected_hash": map[string]any{"type": "string", "description": "Optional content_hash from read_note or search_vault. Rejects the write if the note changed since it was read."},
				},
				"required": []string{"path"},
			},
		},
		{
			Name:        "toggle_task",
			Description: "Toggle or explicitly set a Markdown checkbox task at a specific 1-based line number.",
			Annotations: ToolAnnotations{
				Title:           "Toggle task",
				ReadOnlyHint:    false,
				DestructiveHint: false,
				IdempotentHint:  false,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":          map[string]any{"type": "string", "description": "Vault-relative path to the note."},
					"line":          map[string]any{"type": "integer", "minimum": 1, "description": "1-based line number of the task."},
					"checked":       map[string]any{"type": "boolean", "description": "Optional explicit target state; omit to toggle."},
					"expected_hash": map[string]any{"type": "string", "description": "Optional content_hash from read_note or search_vault. Rejects the write if the note changed since it was read."},
				},
				"required": []string{"path", "line"},
			},
		},
		{
			Name:        "daily_append",
			Description: "Append text or a task to today's (or a specified date's) daily note, creating the note (optionally from a template) or heading if needed.",
			Annotations: ToolAnnotations{
				Title:           "Append to daily note",
				ReadOnlyHint:    false,
				DestructiveHint: false,
				IdempotentHint:  false,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"content":  map[string]any{"type": "string", "description": "Markdown line or block to append."},
					"date":     map[string]any{"type": "string", "description": "Optional date in YYYY-MM-DD format (defaults to today)."},
					"heading":  map[string]any{"type": "string", "description": "Optional heading under which to append."},
					"template": map[string]any{"type": "string", "description": "Optional template name or path to use only when creating a new daily note."},
				},
				"required": []string{"content"},
			},
		},
		{
			Name:        "move_note",
			Description: "Move or rename a note inside the vault and optionally rewrite incoming [[wikilinks]] across all other notes.",
			Annotations: ToolAnnotations{
				Title:           "Move note",
				ReadOnlyHint:    false,
				DestructiveHint: true,
				IdempotentHint:  false,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"from":         map[string]any{"type": "string", "description": "Current vault-relative path of the note."},
					"to":           map[string]any{"type": "string", "description": "New vault-relative path of the note."},
					"update_links": map[string]any{"type": "boolean", "description": "Rewrite incoming [[wikilinks]] across the vault (default true)."},
				},
				"required": []string{"from", "to"},
			},
		},
		{
			Name:        "trash_note",
			Description: "Soft-delete a note by moving it into the vault's .trash/ folder (never permanently deletes).",
			Annotations: ToolAnnotations{
				Title:           "Trash note",
				ReadOnlyHint:    false,
				DestructiveHint: true,
				IdempotentHint:  false,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string", "description": "Vault-relative path of the note to move to .trash/."},
				},
				"required": []string{"path"},
			},
		},
		{
			Name:        "rename_tag",
			Description: "Rename a tag across YAML frontmatter and inline #tags in the vault or a subfolder.",
			Annotations: ToolAnnotations{
				Title:           "Rename tag",
				ReadOnlyHint:    false,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"old_tag": map[string]any{"type": "string", "description": "Existing tag name (with or without leading #)."},
					"new_tag": map[string]any{"type": "string", "description": "Replacement tag name (with or without leading #)."},
					"folder":  map[string]any{"type": "string", "description": "Optional vault-relative folder to scope the rename."},
				},
				"required": []string{"old_tag", "new_tag"},
			},
		},
		{
			Name:        "batch_update_properties",
			Description: "Merge or remove YAML frontmatter properties across up to 50 notes in one call.",
			Annotations: ToolAnnotations{
				Title:           "Batch update properties",
				ReadOnlyHint:    false,
				DestructiveHint: false,
				IdempotentHint:  true,
				OpenWorldHint:   false,
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"paths":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": 50, "description": "Vault-relative paths to update."},
					"set":    map[string]any{"type": "object", "description": "Frontmatter keys and values to set or overwrite."},
					"remove": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Frontmatter keys to delete."},
				},
				"required": []string{"paths"},
			},
		},
	}
	for i := range tools {
		if tools[i].Name == "list_vaults" {
			continue
		}
		props, _ := tools[i].InputSchema["properties"].(map[string]any)
		if props == nil {
			props = map[string]any{}
			tools[i].InputSchema["properties"] = props
		}
		props["vault"] = map[string]any{
			"type":        "string",
			"description": "Optional vault name or path (from list_vaults) when multiple vaults are configured. Defaults to the primary vault.",
		}
	}
	return tools
}

// Serve reads newline-delimited JSON-RPC 2.0 requests from in and writes
// responses to out until EOF.
func (s *Server) Serve(in io.Reader) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			s.writeResp(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error"},
			})
			continue
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			// Notification (no response expected).
			continue
		}
		resp := s.handle(req)
		s.writeResp(resp)
	}
	return sc.Err()
}

func (s *Server) handle(req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		var initParams struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &initParams)
		negotiated := negotiateProtocolVersion(initParams.ProtocolVersion)
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": negotiated,
				"capabilities": map[string]any{
					"tools":     map[string]any{"listChanged": false},
					"resources": map[string]any{"subscribe": false, "listChanged": false},
				},
				"instructions": ServerInstructions(),
				"serverInfo": map[string]any{
					"name":    ServerName,
					"version": ServerVersion,
					"icons": []map[string]any{
						{
							"src":      serverIconDataURI(),
							"mimeType": "image/svg+xml",
							"sizes":    []string{"any"},
						},
					},
				},
			},
		}
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "resources/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"resources": Resources()},
		}
	case "resources/templates/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"resourceTemplates": []any{}},
		}
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.URI) == "" {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid resources/read params: uri is required"},
			}
		}
		content, err := ReadResource(p.URI)
		if err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32002, Message: err.Error()},
			}
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"contents": []ResourceContent{content}},
		}
	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": Tools()},
		}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid tools/call params"},
			}
		}
		res, isErr := s.callTool(p.Name, p.Arguments)
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": res}},
				"isError": isErr,
			},
		}
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
		}
	}
}

func (s *Server) resolveVault(rawArgs json.RawMessage) (*vault.Vault, error) {
	var target struct {
		Vault string `json:"vault"`
	}
	_ = json.Unmarshal(rawArgs, &target)
	q := strings.TrimSpace(target.Vault)

	vaults := s.currentVaults()
	if len(vaults) == 0 {
		vaults = s.refreshVaults()
	}
	if v, err, found := lookupVault(vaults, q); found || err != nil {
		if err == nil {
			return v, nil
		}
		// Ambiguous or unknown: refresh once in case vaults were renamed/removed.
		fresh := s.refreshVaults()
		if v2, err2, found2 := lookupVault(fresh, q); found2 || err2 != nil {
			return v2, err2
		}
		return nil, err
	}
	// Not found in cached list: refresh once in case a new vault was added or renamed.
	fresh := s.refreshVaults()
	if v2, err2, found2 := lookupVault(fresh, q); found2 || err2 != nil {
		return v2, err2
	}
	if len(fresh) == 0 {
		return nil, fmt.Errorf("no vaults configured or discovered; pass --vault, --vaults, --default-vault, or --discover-root (or set OBSIDIAN_VAULT_PATH / OBSIDIAN_DEFAULT_VAULT)")
	}
	names := make([]string, len(fresh))
	for i, entry := range fresh {
		names[i] = entry.Name
	}
	return nil, fmt.Errorf("unknown vault %q (available: %s)", q, strings.Join(names, ", "))
}

func lookupVault(vaults []VaultEntry, q string) (*vault.Vault, error, bool) {
	if len(vaults) == 0 {
		return nil, nil, false
	}
	if q == "" {
		for _, entry := range vaults {
			if entry.Default {
				return entry.Vault, nil, true
			}
		}
		return vaults[0].Vault, nil, true
	}
	// An exact path is the unambiguous key: names are labels, and two vaults can
	// share one. It always wins, so a caller that knows where it is going never
	// has to disambiguate.
	for _, entry := range vaults {
		if entry.Path == q {
			return entry.Vault, nil, true
		}
	}

	// Otherwise resolve the label. More than one match is an error, never a
	// guess: first-match-wins would write to whichever vault happened to
	// register first, which for two same-named vaults is arbitrary.
	var matches []VaultEntry
	for _, entry := range vaults {
		if strings.EqualFold(entry.Name, q) {
			matches = append(matches, entry)
		}
	}
	if len(matches) == 1 {
		return matches[0].Vault, nil, true
	}
	if len(matches) > 1 {
		qualified := make([]string, len(matches))
		for i, entry := range matches {
			qualified[i] = fmt.Sprintf("%s (%s)", entry.Name, entry.Path)
		}
		return nil, fmt.Errorf(
			"vault name %q is ambiguous: %d vaults share it (%s); target one by its full path, or ask the user which vault they mean",
			q, len(matches), strings.Join(qualified, ", "),
		), true
	}
	return nil, nil, false
}

// ambiguousNameNote reports every label shared by more than one vault (in
// first-seen order). It is computed from the live vault list so it can never
// drift out of sync.
func ambiguousNameNote(vaults []VaultEntry) (string, bool) {
	counts := make(map[string]int, len(vaults))
	for _, entry := range vaults {
		counts[strings.ToLower(entry.Name)]++
	}
	seen := make(map[string]bool, len(counts))
	var parts []string
	for _, entry := range vaults {
		key := strings.ToLower(entry.Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		if n := counts[key]; n > 1 {
			parts = append(parts, fmt.Sprintf(`%d vaults use the same name: %q`, n, entry.Name))
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, "; ") +
		". Names are ambiguous, so target one by its full path or ask the user which vault they mean, especially if you are not working from within a dedicated vault environment.", true
}

func (s *Server) callTool(name string, rawArgs json.RawMessage) (string, bool) {
	if len(rawArgs) == 0 {
		rawArgs = json.RawMessage(`{}`)
	}
	encode := func(v any, err error) (string, bool) {
		if err != nil {
			return err.Error(), true
		}
		b, mErr := json.MarshalIndent(v, "", "  ")
		if mErr != nil {
			return mErr.Error(), true
		}
		return string(b), false
	}

	if name == "list_vaults" {
		vaults := s.refreshVaults()
		result := map[string]any{
			"count":  len(vaults),
			"vaults": vaults,
		}
		// Present only when two or more vaults share a label: the name alone cannot
		// say which one was meant, so the caller is told to use the path or ask.
		if note, ok := ambiguousNameNote(vaults); ok {
			result["note"] = note
		}
		return encode(result, nil)
	}

	v, vErr := s.resolveVault(rawArgs)
	if vErr != nil {
		return vErr.Error(), true
	}

	switch name {
	case "search_vault":
		var args vault.SearchParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.SearchVault(args))
	case "read_note":
		var args vault.ReadNoteParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.ReadNote(args))
	case "list_notes":
		var args vault.ListNotesParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.ListNotes(args))
	case "list_tags":
		var args struct {
			Folder string `json:"folder"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.ListTags(args.Folder))
	case "list_folders":
		var args struct {
			Folder string `json:"folder"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.ListFolders(args.Folder))
	case "query_tasks":
		var args vault.QueryTasksParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.QueryTasks(args))
	case "graph_neighbors":
		var args struct {
			Path  string `json:"path"`
			Depth int    `json:"depth"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.GraphNeighborsWithDepth(args.Path, args.Depth))
	case "trace_link_path":
		var args vault.TraceLinkPathParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.TraceLinkPath(args))
	case "find_duplicate_notes":
		var args vault.FindDuplicatesParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.FindDuplicateNotes(args))
	case "create_folder":
		var args vault.CreateFolderParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.CreateFolder(args))
	case "batch_read_notes":
		var args vault.BatchReadParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.BatchReadNotes(args))
	case "audit_vault":
		var args vault.AuditParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.AuditVault(args))
	case "vault_context":
		var args vault.VaultContextParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.VaultContext(args))
	case "query_properties":
		var args vault.QueryPropertiesParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.QueryProperties(args))
	case "find_related_notes":
		var args vault.FindRelatedParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.FindRelatedNotes(args))
	case "list_attachments":
		var args vault.ListAttachmentsParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.ListAttachments(args))
	case "list_templates":
		var args vault.ListTemplatesParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.ListTemplates(args))
	case "create_note":
		var args vault.CreateNoteParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		p, err := v.CreateNote(args)
		return encode(map[string]any{"created": p}, err)
	case "batch_patch_notes":
		var args vault.BatchPatchParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.BatchPatchNotes(args))
	case "patch_note":
		var args vault.PatchNoteParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.PatchNote(args))
	case "update_properties":
		var args vault.UpdatePropertiesParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.UpdatePropertiesWithHash(args))
	case "toggle_task":
		var args vault.ToggleTaskParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.ToggleTask(args))
	case "daily_append":
		var args vault.DailyAppendParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		p, err := v.DailyAppend(args)
		return encode(map[string]any{"path": p}, err)
	case "move_note":
		var args struct {
			From        string `json:"from"`
			To          string `json:"to"`
			UpdateLinks *bool  `json:"update_links"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		upd := true
		if args.UpdateLinks != nil {
			upd = *args.UpdateLinks
		}
		return encode(v.MoveNote(args.From, args.To, upd))
	case "trash_note":
		var args struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.TrashNote(args.Path))
	case "rename_tag":
		var args vault.RenameTagParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.RenameTag(args))
	case "batch_update_properties":
		var args vault.BatchUpdatePropertiesParams
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "invalid arguments: " + err.Error(), true
		}
		return encode(v.BatchUpdateProperties(args))
	default:
		return fmt.Sprintf("unknown tool: %s", name), true
	}
}

func (s *Server) writeResp(resp rpcResponse) {
	b, err := json.Marshal(resp)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.out.Write(append(b, '\n'))
}
