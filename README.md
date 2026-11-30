# obsidian-mcp

Standalone, zero-runtime-dependency Go MCP server for interacting with an Obsidian vault over `stdio` JSON-RPC 2.0. Designed to plug cleanly into **Paragon MCP Gateway** (with `readOnlyHint` annotations mapped to Auto/Turbo permission modes) or any standard MCP client.

## Tools

> When added to Paragon under the alias `obsidian`, Paragon automatically exposes these as `obsidian__<tool_name>`.

### Read-Only (`readOnlyHint: true` — Auto-Allowed)

| Tool | Purpose |
| :--- | :--- |
| `list_vaults` | Configured or auto-discovered vaults: names, paths, and which is the default. |
| `search_vault` | Ranked substring/regex search across notes, scoped by folder or tag. Returns path, line, snippet, and the file's `content_hash`. |
| `read_note` | Citable read: line-numbered body, the exact `start_line`/`end_line` returned, `total_lines`, `content_hash`, and optional truncation. Accepts `heading`, `start_line`, `end_line`, `max_bytes`, and `outline_only`. |
| `list_notes` | Notes by folder or tag, sorted by modification time, age, or name. |
| `list_tags` | Tags in the vault or a subfolder, with note counts. |
| `list_folders` | Folders holding notes, with note counts. |
| `query_tasks` | Vault-wide checkbox tasks (`todo`, `done`, `all`) with exact `path` and 1-based `line`. |
| `graph_neighbors` | 1-hop neighbors: resolved outgoing links, backlinks, and unresolved links. |
| `batch_read_notes` | Up to 20 citable reads in one call, bounded per note. |
| `audit_vault` | One pass reporting note/folder/tag/link/broken-link/orphan counts; `detail=true` adds the lists. |
| `vault_context` | Compact scored context package for a topic: matching notes, snippets, graph links, folders, tags, unresolved links. |

### Mutating (`readOnlyHint: false` — `Ask first` in Auto, Instant in Turbo)

| Tool | Purpose |
| :--- | :--- |
| `create_note` | Creates a note with optional frontmatter (`overwrite: false` by default). |
| `patch_note` | Targeted edits: `append`, `prepend`, `append_heading`, `replace_heading`, `replace_text`. `replace_text` refuses an ambiguous match and names the lines; returns how many occurrences it changed. |
| `batch_patch_notes` | Up to 50 independent `patch_note` specs in one call. Each edit carries its own path, so one failure does not block the rest. |
| `update_properties` | Merges (`set`) or removes (`remove`) frontmatter keys without altering the body. |
| `batch_update_properties` | The same frontmatter merge across up to 50 notes. |
| `toggle_task` | Toggles or explicitly sets a checkbox at a verified `path` + 1-based `line`. |
| `daily_append` | Appends text or a task to a dated daily note, creating it if needed. |
| `move_note` | Renames/moves a note and rewrites incoming `[[wikilinks]]`. Marked destructive. |
| `trash_note` | Soft-deletes into `.trash/` — never permanently deletes. Marked destructive. |
| `rename_tag` | Renames a tag across frontmatter and inline `#tags`. |

## Two contracts worth knowing

**Readings are citable.** `read_note` and `search_vault` return a `content_hash`, and `read_note` numbers every line. An agent can quote `Notes/X.md lines 40-45` and a later reader can verify it, or detect that the note changed underneath it.

**Edits refuse to guess.** `replace_text` will not pick one of several matches: it returns the error with the matching line numbers so the caller widens `old_text` or passes `replace_all=true`. Every mutation reports how many occurrences it changed.

## Vault Guardrails
- **Vault root confinement:** All paths must be vault-relative; `..`, absolute paths, null bytes, and symlinks resolving outside the vault root are rejected.
- **Protected directories:** `.obsidian/`, `.git/`, and `.trash/` are hard-blocked from reads and writes.
- **Privacy exclusions:** Respects `.agentignore` and `.obsidianmcpignore` in the vault root across all reads, listings, searches, and writes.
- **Soft-delete only:** No permanent file deletion tool exists; `trash_note` moves files into `.trash/`.

## Build & Run

```bash
go build -o obsidian-mcp ./cmd/obsidian-mcp
./obsidian-mcp --vault /path/to/your/vault --daily-folder Daily
```

Or configure via environment variables:
- `OBSIDIAN_VAULT_PATH`
- `OBSIDIAN_DAILY_FOLDER` (optional)
- `OBSIDIAN_DAILY_FORMAT` (optional, Go time layout, default `2006-01-02`)
