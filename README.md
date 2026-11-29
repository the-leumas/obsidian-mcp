# obsidian-mcp

Standalone, zero-runtime-dependency Go MCP server for interacting with an Obsidian vault over `stdio` JSON-RPC 2.0. Designed to plug cleanly into **Paragon MCP Gateway** (with `readOnlyHint` annotations mapped to Auto/Turbo permission modes) or any standard MCP client.

## Tools

> When added to Paragon under the alias `obsidian`, Paragon automatically exposes these as `obsidian__<tool_name>`.

### Read-Only (`readOnlyHint: true` — Auto-Allowed)
| Tool | Purpose |
| :--- | :--- |
| `search_vault` | Substring or regex search across Markdown notes with optional folder and tag filters. |
| `read_note` | Reads parsed YAML frontmatter, tags, Markdown body, outgoing `[[wikilinks]]`, and backlinks. |
| `list_notes` | Lists notes by folder or tag, sorted by modification time or name. |
| `query_tasks` | Vault-wide checkbox task search (`todo`, `done`, `all`) with exact `path` and 1-based `line`. |
| `graph_neighbors` | 1-hop knowledge graph neighbors (resolved outgoing links, backlinks, unresolved links). |

### Mutating (`readOnlyHint: false` — `Ask first` in Auto, Instant in Turbo)
| Tool | Purpose |
| :--- | :--- |
| `create_note` | Creates a Markdown note with optional YAML frontmatter (`overwrite: false` by default). |
| `patch_note` | Targeted edits: `append`, `prepend`, `append_heading`, `replace_heading`, or `replace_text`. |
| `update_properties` | Merges (`set`) or removes (`remove`) YAML frontmatter keys without altering the body. |
| `toggle_task` | Toggles or explicitly sets a Markdown checkbox at a verified `path` + 1-based `line`. |
| `daily_append` | Appends text or a task to today's (or a given date's) daily note, creating it if needed. |
| `move_note` | Renames/moves a note and rewrites incoming `[[wikilinks]]` across the vault. |
| `trash_note` | Soft-deletes a note by moving it into `.trash/` (never permanently deletes). |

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
