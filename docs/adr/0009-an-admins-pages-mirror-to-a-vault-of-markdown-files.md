# An admin's pages mirror both ways to a vault of Markdown files on the homelab

An admin can keep their pages as plain Markdown files in a folder on the homelab's disk (the page vault), so they are never locked into Core: Obsidian or any editor opens them, and Syncthing, already set up on that folder, carries them to other devices. Edits go both ways. A page changed in Core is written to its file, and a file changed, added, moved or deleted in the vault changes its page. One admin account holds the vault at a time, and the setting is kept on the server.

We rejected linking attachments from the files to the bucket. A private bucket only hands out signed links, which expire within days, and a public bucket would show the owner's photos to anyone with a link, for good. So the vault keeps a copy of each attachment beside the pages, and the files link those copies by relative path, which every Markdown viewer reads.

We rejected writing to the bucket and the disk in the same request (a dual write). Sooner or later one of the two fails and they disagree. The database and the bucket stay the source of truth, and the vault is kept apart from requests by its own process, the `coreban-vault-worker` (`coreban-api vault`). Every few seconds it reads what changed on disk into Core, then writes what changed in Core to disk. Only one worker runs at a time (a Postgres advisory lock), on the machine whose disk holds the folder, as the folder's owner.

How the two sides stay apart:

- Each file carries its page's id in its front matter (`core_id`), so a file renamed or moved in the vault keeps its page. Core renames a file only when the page's title, its first line, changes.
- The worker remembers each file's hash as it last wrote or read it, so its own writes and Syncthing's never come back as edits.
- A file's change applies by the file's time, through the edit times every write uses (ADR-0007). We accept that the latest edit of the whole text wins, with no merge: the owner edits one side at a time. (Superseded by ADR-0010: an edit made from an older text merges, and a clash keeps a conflict copy.)
- A new file becomes a page, and the worker writes its id into it. A deleted file archives its page; it doesn't delete it. A page archived, deleted or made a plain note in Core loses its file, and its attachments' files go with it.
- If most of the files go missing at once, the worker writes them again instead of archiving their pages: an unmounted or wiped folder looks like that, and tidying up rarely does.
- A file naming another account's page is left alone.

An admin's page may take attachments after it is posted, as many as it needs: an image saved into the vault and linked from a page becomes one of its attachments, under the name it had there, so the page's text embeds it the same way in the vault and in Core. Images from the vault may be PNG or JPEG as saved. Everyone else's notes keep the rule of ten attachments, fixed once posted (ADR-0004).

**Consequences**: the vault's folder is a deploy concern. In compose it is a bind mount that must already exist; on k3s, a `hostPath` on one node, with the worker pinned there, one replica and the `Recreate` strategy. Removing an attachment's embed in the vault doesn't remove the attachment: Core writes the file back, and its embed goes in a part of the file below the text that Core keeps itself. The vault isn't part of an export: it is files on one machine, not account data.

## Amendment (2026-12-08): the archive folder, limits, and leaving the admin role

- **The archive folder:** `archive/` at the top of the vault holds archived pages.
  - A page archived in Core moves its file there, and restoring it moves the file back.
  - Moving a file in archives its page, and moving it out restores the page.
  - A file deleted from there leaves its page archived in Core, and the vault stops keeping it. A file deleted anywhere else still archives its page.
- **Staying inside the folder:** every file operation goes through `os.Root`, so a symbolic link can't lead the worker out of the folder.
- **Upload limits:** a file is refused by its size before it is read. One pass uploads at most 256 MB. The vault stops uploading once the holder's attachments reach 10 GB, since every device the folder syncs to can add files.
- **Leaving the admin role:** before an admin is demoted or deleted, the gateway turns their vault off as them. Anyone may turn their own vault off. If the release fails, the role change is refused.
- **Bookkeeping stays in the database, not front matter:**
  - Noticing a deleted file needs a record of what was there.
  - A file can't carry the hash of itself.
  - Anything that decides ownership or permission can't live in a file that any synced device can edit.
  - Front matter keeps only the page's id, and `created` for people to read.
  - *Amended 2026-12-30 (coreban#78):* it also holds the page's properties (date, tags, any other key), under those two and kept both ways. Core stores them in `notes.front`, beside the text rather than in it: a page's first line is its title, and a saved post's text must stay as it came. As a whole they are one field, the later edit winning (ADR-0007), not merged. `vault_pages.base_front` is what the file was last in step with; a file from before Core kept them gives its keys to its page.
- **Idempotent passes:** a new file gets its id before its page exists, and a renamed file is moved before it is rewritten, so a pass cut short never makes a page twice.
