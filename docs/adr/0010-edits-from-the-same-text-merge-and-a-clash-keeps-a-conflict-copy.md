# Edits of a note's text made from the same text merge, and a clash keeps a conflict copy

A note's text used to change whole: the edit made latest won (ADR-0007), and an older one arriving after it was dropped without a word. With the page vault (ADR-0009) that loses real work. A page edited in Core while the device's queue waits on a slow connection, then edited in Obsidian, keeps only one of the two edits, and nothing says the other existed. Two phones editing one note offline lose work the same way.

So an edit of a note's text says what text it started from (its base). The web's queue sends the text the device showed when the edit was made. The vault worker sends the text its file was last in step with, which it keeps for each file (`vault_pages.base`).

- **Made from the text as it is now:** nothing came between, so the edit applies whatever its time. A slow clock no longer loses an edit.
- **Made from an older text:** it is merged with what changed since, line by line, as Git merges (diff3). Changes to different lines both stay. Changes to the same lines, or to lines next to each other, clash.
- **A clash:** the newer edit becomes the text, by edit time as before. The other is kept as a **conflict copy**: a new note of the same owner holding it, a page titled "Title (conflict copy, 8 Dec 2026 10:00 UTC)" if the note is a page. Nothing is dropped. The web shows the copy on the page it came from, and the copy points back to it. Archiving a copy is how it is dealt with.
- **Without a base** (an older client, or another caller), the newer text wins whole, as before.

A conflict copy Syncthing makes of a page's file (`Title.sync-conflict-….md`) becomes a conflict copy in Core the same way, and the worker removes the Syncthing file. A Syncthing copy that holds the page's own text, or nothing, is just removed.

We rejected a conflict copy for every edit made from an older text, with no merge. Most such edits touch different lines, and each would leave a copy to clean up. We rejected keeping the newest-wins rule and adding a revision history: a lost edit could be found, but only by someone who knew to look. We rejected live collaborative editing (operational transforms or CRDTs): the vault's files are edited offline by editors that know nothing of Core.

**Consequences**: each conflict copy is an ordinary note or page, tied to its note in `note_conflicts`. Deleting the note or the copy removes the tie. A copy isn't marked in an export: it travels as the plain note or page it is. Merging works on whole lines; a page whose two edits leave more than 4 million line pairs to compare clashes rather than spend the memory.
