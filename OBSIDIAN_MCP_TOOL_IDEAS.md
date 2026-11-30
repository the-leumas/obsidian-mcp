# Obsidian MCP: Suggested Tool Improvements

This document collects proposed additions to the Obsidian MCP server, grouped by capability. These are suggestions, not implemented features.

## 1. High-value additions

| Tool | Purpose | Why it is useful | Status |
|---|---|---|---|
| `get_vault_stats` | Return note count, folders, tags, links, and orphan counts. | Gives the agent a quick overview of the vault. | **DONE** |
| `get_note_outline` | Return headings and document structure for a note. | Helps navigate long notes without reading everything. | **DONE** |
| `get_backlinks` | Retrieve incoming links with surrounding context. | Makes relationship discovery more useful. | **DONE** |
| `batch_read_notes` | Read multiple notes in one call. | Reduces tool-call overhead. | **DONE** |
| `batch_patch_notes` | Apply controlled edits to multiple notes. | Supports coordinated project updates. | **DONE** |
| `find_orphan_notes` | Find notes with no incoming links. | Identifies disconnected knowledge. | **DONE** |
| `find_broken_links` | Find unresolved wikilinks across the vault. | Helps maintain vault integrity. | **DONE** |

## 2. Advanced capabilities

### Knowledge graph exploration

- `find_related_notes` — Find notes related through shared links, tags, or folder context.  — **NOT DONE**
- `trace_link_path` — Find a connection between two notes.  — **NOT DONE**
- `get_graph_cluster` — Retrieve a connected group of related notes.  — **NOT DONE**
- `suggest_links` — Identify potentially relevant notes that are not linked yet.  — **NOT DONE**

### Vault intelligence

- `find_duplicate_notes` — Detect duplicate or near-duplicate content.  — **NOT DONE**
- `find_stale_notes` — Find notes that have not been updated within a configurable period.  — **PARTLY — `list_notes` has `modified_before`, which finds stale notes by cutoff**
- `summarize_folder` — Generate a structural summary of a folder.  — **NOT DONE**
- `audit_vault` — Report broken links, empty notes, missing metadata, and other inconsistencies.  — **DONE — merged get_vault_stats + find_broken_links + find_orphan_notes**

## 3. Editing and workflow improvements

- `append_to_block` — Insert content under a specific heading or block.  — **DONE — `patch_note` mode `append_heading`**
- `replace_block` — Replace a particular section safely.  — **DONE — `patch_note` mode `replace_heading`**
- `create_folder` — Create a folder.  — **NOT DONE**
- `rename_tag` — Rename a tag across the vault.  — **DONE**
- `batch_update_properties` — Update frontmatter across multiple notes.  — **DONE**
- `archive_note` — Move a note into an archive folder while preserving links.  — **NOT DONE**

## 4. Architectural suggestion: `vault_context`

Consider a higher-level tool that gathers a compact context package for a topic, rather than requiring the agent to make several separate calls just to understand it.

Example: `vault_context({ topic: "Paragon" })`

Possible response contents:

- Relevant notes, with paths, excerpts, and relevance scores.
- Related projects and folders.
- Backlinks and outgoing references.
- Unresolved links.
- Shared tags and other useful relationship signals.

The tool should return concise, structured results and ideally support limits so the agent can control context size.

## Suggested implementation order

1. `get_note_outline`
2. `get_vault_stats`
3. `batch_read_notes`
4. `find_broken_links`
5. `find_related_notes`
6. `vault_context`

## Design guidance

Avoid creating a large collection of overlapping tools. Prefer a smaller set of composable, predictable operations with clear input schemas, bounded output sizes, and safe mutation semantics.

The broader goal is to evolve the integration from basic file management into a knowledge interface: the agent should be able to understand how the vault fits together, not merely manipulate individual notes.

## Shipped in this pass

Beyond the list above, these landed and are tested:

- **Citable reads.** `read_note` numbers every line, reports the exact `start_line`/`end_line` and `total_lines` it returned, and carries a `content_hash` so a citation can be verified or detected as stale.
- **Line-aligned truncation.** `max_bytes` cuts at a line boundary, so a truncated read never reports a partial line with a real number attached to it.
- **Ambiguity is refused, not guessed.** `replace_text` no longer silently replaces the first of several matches; it names the matching lines.
- **Mutations report their effect.** `patch_note` returns `replaced`, so a `replace_all` that hit three sites is distinguishable from one that hit one.
- **Relevance-ranked search.** `search_vault` ranks before applying the limit, so a relevant note in a late-sorting folder is not silently dropped.

## Remaining, in the order that pays

1. `find_related_notes` — shared links, shared tags, folder context. Highest value, and it composes with `graph_neighbors`.
2. `find_stale_notes` as a first-class tool rather than a `list_notes` flag.
3. `find_duplicate_notes` — near-duplicate content detection.
