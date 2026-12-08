# An admin's pages mirror both ways to a vault of Markdown files on the homelab

An admin can keep their pages as plain Markdown files in a folder on the homelab's disk (the page vault), so they are never locked into Core: Obsidian or any editor opens them, and Syncthing, already set up on that folder, carries them to other devices. Edits go both ways. A page changed in Core is written to its file, and a file changed, added, moved or deleted in the vault changes its page. One admin account holds the vault at a time, and the setting is kept on the server.

We rejected linking attachments from the files to the bucket. A private bucket only hands out signed links, which expire within days, and a public bucket would show the owner's photos to anyone with a link, for good. So the vault keeps a copy of each attachment beside the pages, and the files link those copies by relative path, which every Markdown viewer reads.

We rejected writing to the bucket and the disk in the same request (a dual write). Sooner or later one of the two fails and they disagree. The database and the bucket stay the source of truth, and the vault is kept apart from requests by its own process, the `coreban-vault-worker` (`coreban-api vault`). Every few seconds it reads what changed on disk into Core, then writes what changed in Core to disk. Only one worker runs at a time (a Postgres advisory lock), on the machine whose disk holds the folder, as the folder's owner.

How the two sides stay apart:

- Each file carries its page's id in its front matter (`core_id`), so a file renamed or moved in the vault keeps its page. Core renames a file only when the page's title, its first line, changes.
- The worker remembers each file's hash as it last wrote or read it, so its own writes and Syncthing's never come back as edits.
- A file's change applies by the file's time, through the edit times every write uses (ADR-0007). We accept that the latest edit of the whole text wins, with no merge: the owner edits one side at a time.
- A new file becomes a page, and the worker writes its id into it. A deleted file archives its page; it doesn't delete it. A page archived, deleted or made a plain note in Core loses its file, and its attachments' files go with it.
- If most of the files go missing at once, the worker writes them again instead of archiving their pages: an unmounted or wiped folder looks like that, and tidying up rarely does.
- A file naming another account's page is left alone.

An admin's page may take attachments after it is posted, as many as it needs: an image saved into the vault and linked from a page becomes one of its attachments, under the name it had there, so the page's text embeds it the same way in the vault and in Core. Images from the vault may be PNG or JPEG as saved. Everyone else's notes keep the rule of ten attachments, fixed once posted (ADR-0004).

**Consequences**: the vault's folder is a deploy concern. In compose it is a bind mount that must already exist; on k3s, a `hostPath` on one node, with the worker pinned there, one replica and the `Recreate` strategy. Removing an attachment's embed in the vault doesn't remove the attachment: Core writes the file back, and its embed goes in a part of the file below the text that Core keeps itself. The vault isn't part of an export: it is files on one machine, not account data.
