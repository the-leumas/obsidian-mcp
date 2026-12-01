# Common Obsidian Vault Workflows

Concrete tool sequences for the most common vault tasks. Adapt to the user's actual folder names and conventions.

## Capture & Daily Notes
- **Quick log / task for today:** Call `daily_append` (pass `heading` if the daily note uses sections like `## Log` or `## Tasks`, and `template` if creating a fresh daily note from the vault's daily template).
- **Unfiled thought or draft:** If the vault has an `Inbox/` or `Capture/` folder, place tentative notes there with `create_note` rather than inventing a new top-level folder.

## Project & Property Tracking (PARA / Metadata Vaults)
- **Find active projects or due items:**
  `query_properties(where=[{key: "status", op: "eq", value: "active"}], sort_by="property:priority")`
- **Bulk status transition:**
  `batch_update_properties(paths=[...], set={"status": "archived"})`
- **Archive a note without breaking backlinks:**
  `move_note(from="Projects/X.md", to="Archive/X.md", update_links=true)`

## Connecting Knowledge (Flat + MOC / Zettelkasten)
- **Build or update a Map of Content (MOC):**
  1. `vault_context(topic="...")` or `query_properties(...)` to gather candidate notes.
  2. `find_related_notes(path="...", exclude_linked=true)` to catch unlinked neighbors.
  3. Patch the MOC with `patch_note(mode="append_heading", heading="...", expected_hash="...")`.

## Safe Multi-Note Refactor
1. `search_vault` or `query_properties` to identify exact targets.
2. `batch_read_notes` to capture current `content_hash` values and verify exact wording.
3. `batch_patch_notes` with `expected_hash` on each edit so any concurrently modified note fails safely without blocking the rest.

## Vault Cleanup & Attachment Audit
1. `audit_vault(detail=false)` for a quick health snapshot (broken links, orphans, unused attachments).
2. `list_attachments(status="unused", sort_by="size")` to spot heavy orphaned images/PDFs.
3. `list_attachments(query="diagram.png", include_refs=true)` before moving or removing a specific file.
4. `list_notes(modified_before="YYYY-MM-DD", sort_by="oldest")` to surface stale notes for review.
