# Obsidian MCP: Suggested Tool Improvements

This document collects proposed additions to the Obsidian MCP server, grouped by capability. These are suggestions, not implemented features.

## 1. High-value additions

| Tool | Purpose | Why it is useful |
|---|---|---|
| `get_vault_stats` | Return note count, folders, tags, links, and orphan counts. | Gives the agent a quick overview of the vault. |
| `get_note_outline` | Return headings and document structure for a note. | Helps navigate long notes without reading everything. |
| `get_backlinks` | Retrieve incoming links with surrounding context. | Makes relationship discovery more useful. |
| `batch_read_notes` | Read multiple notes in one call. | Reduces tool-call overhead. |
| `batch_patch_notes` | Apply controlled edits to multiple notes. | Supports coordinated project updates. |
| `find_orphan_notes` | Find notes with no incoming links. | Identifies disconnected knowledge. |
| `find_broken_links` | Find unresolved wikilinks across the vault. | Helps maintain vault integrity. |

## 2. Advanced capabilities

### Knowledge graph exploration

- `find_related_notes` — Find notes related through shared links, tags, or folder context.
- `trace_link_path` — Find a connection between two notes.
- `get_graph_cluster` — Retrieve a connected group of related notes.
- `suggest_links` — Identify potentially relevant notes that are not linked yet.

### Vault intelligence

- `find_duplicate_notes` — Detect duplicate or near-duplicate content.
- `find_stale_notes` — Find notes that have not been updated within a configurable period.
- `summarize_folder` — Generate a structural summary of a folder.
- `audit_vault` — Report broken links, empty notes, missing metadata, and other inconsistencies.

## 3. Editing and workflow improvements

- `append_to_block` — Insert content under a specific heading or block.
- `replace_block` — Replace a particular section safely.
- `create_folder` — Create a folder.
- `rename_tag` — Rename a tag across the vault.
- `batch_update_properties` — Update frontmatter across multiple notes.
- `archive_note` — Move a note into an archive folder while preserving links.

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
