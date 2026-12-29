# coreban

Kanban boards, reminders (pushed by ntfy and Web Push), the Feed with its
notes and pages, external calendars, and an Obsidian vault and journal, served
as a downstream service behind
[coregateway](https://github.com/ejsadiarin/coregateway). Vocabulary:
`CONTEXT.md`; decisions: `docs/adr/`. The dashboard (`web/` in coregateway) is
its UI, and AI agents can read the boards through [coremcp](https://github.com/ejsadiarin/coregateway/blob/main/docs/coremcp.md).

One image, run four ways:

| Command | What it is | Port |
|---|---|---|
| `./coreban-api` | The API, with the reminder dispatcher, calendar fetcher and attachment cleaner inside it | 6972 |
| `./coreban-api vault` | `coreban-vault-worker`: keeps one admin's pages as Markdown files ([Page vault](#page-vault-and-journal)) | none |
| `./coreban-api journal` | `coreban-journal`: serves one admin's Obsidian journal from its folder; the API forwards to it | 6973 on Compose and k3s |
| `./coreban-api migrate` | Applies pending migrations and exits | none |

Only the API is required.

## Quick start

**The easy way: run it with everything else.** From a coregateway checkout,
its `local-up` target builds and starts coreban, the gateway, the other services
and the dashboard, with their own Postgres and an S3 server for
attachments. See coregateway's
[Quick start](https://github.com/ejsadiarin/coregateway/blob/main/README.md#quick-start-the-whole-stack-locally). Reminders
are sent there only by Web Push, since the local stack has no ntfy, and it
runs neither the vault worker nor the journal service.

**Run this repo's code against that stack.** With coregateway's `local-up` target
running, a native coreban can use the same database and gateway. Put
this in `.env`:

```sh
DATABASE_URL=postgresql://coreban_role:cbpw@localhost:25432/coredb?sslmode=disable
MIGRATION_URL=postgresql://neondb_owner:owner@localhost:25432/coredb?sslmode=disable&options=-c%20search_path%3Dcoreban
JWT_ISSUER=https://gateway.internal
JWT_AUDIENCE=coreban
JWT_JWKS_URL=http://localhost:28080/.well-known/jwks.json
PORT=16972
```

```sh
make run
```

The stack's gateway keeps sending dashboard traffic to its own coreban
container, so use this to run code against real tables, not to replace the
container.

## Production prerequisites

| What | Needed for | How |
|---|---|---|
| Postgres 18 with the `coreban` schema and `coreban_role` | Everything | [Running](#running) below, or coregateway's [Setting up the database](https://github.com/ejsadiarin/coregateway/blob/main/README.md#setting-up-the-database) for the whole stack |
| The gateway, reachable at `JWT_JWKS_URL` | Everything: coreban refuses to start without its keys | [coregateway](https://github.com/ejsadiarin/coregateway/blob/main/README.md) |
| A `.env` from `.env.example` | Everything | `DATABASE_URL`, `MIGRATION_URL` and `JWT_JWKS_URL` are required |
| An ntfy server, and a write token limited to `coreban-*` topics | Sending reminders to ntfy (optional: without `NTFY_URL` they go by Web Push only) | [ntfy server](#ntfy-server) below |
| A Cloudflare R2 bucket, an API token and a CORS rule | Images, videos and files in the Feed (optional: without `S3_ENDPOINT` uploads answer 503) | coregateway's [R2 runbook](https://github.com/ejsadiarin/coregateway/blob/main/docs/deploy/coreban-attachments.md); short version in [Attachments bucket](#attachments-bucket) |
| Outbound internet | Web Push, calendar feeds, Reddit link previews | Nothing to set up |
| `~/vault/core`, owned by `1000:1000` | The page vault (optional) | coregateway's [vault runbook](https://github.com/ejsadiarin/coregateway/blob/main/docs/deploy/coreban-vault.md) |
| The journal's and its assets' folders, owned by `1000:1000` | The journal (optional) | The same runbook, section 9 |

One image, `Dockerfile.coreban-api`. Run `make migrate-up` (or
`./coreban-api migrate` in the image) before deploying a new image; nothing
migrates at start, and an image whose newest migration has not run exits and
says which. Production is on k3s: how to deploy a change there is in
[coregateway's runbook](https://github.com/ejsadiarin/coregateway/blob/main/docs/runbooks/core-on-k3s.md) (`scripts/deploy.sh "<why>" coreban`, from that repository).

The database is Postgres 18, in coregateway's own stack (`coredb`, port 5433;
on Neon until 2026-11-30, which is where the owner role's name,
`neondb_owner`, comes from). In `.env`:

```sh
DATABASE_URL=postgresql://coreban_role:<password>@coredb:5433/coredb?sslmode=disable
MIGRATION_URL=postgresql://neondb_owner:<password>@coredb:5433/coredb?options=-c%20search_path%3Dcoreban&sslmode=disable
```

`coredb` resolves inside the Compose network, and on the host with
`127.0.0.1 coredb` in `/etc/hosts`. On k3s, `DATABASE_URL` goes through the
pooler and `MIGRATION_URL` straight to the primary: [the k3s guide](https://github.com/ejsadiarin/core-infra/blob/main/docs/homelab-k3s.md) section 15.2.

## Features

**Boards and columns**
- Private boards per owner; a new board starts with Todo, Doing, and Done.
- Columns are owner-defined stages, each belonging to one status — Todo,
  In progress, or Done. A card's status always follows its column
  (ADR-0001), so "completed" means "in a Done column".
- Add, rename, reorder, and re-status columns. A board always keeps at
  least one column per status, and a column holding any card (archived
  ones included) can't be deleted. A column's position is a decimal: a
  move takes the midpoint between its new neighbours, like a card's, and
  equal positions order by id (ADR-0007).
- One board may be the **default board**, picked first for a card added from
  outside any board.

**Weekly boards** (ADR-0008)
- A board's **cadence** is continuous (one kanban, the default) or weekly.
- On a weekly board each card is in the **Backlog** or planned into one
  **week** (Monday to Sunday in the owner's timezone, named by its Monday),
  this week or a later one. The board shows one week at a time, under its
  own columns, and a card remembers every week it was planned into.
- Switching to weekly plans every unfinished card never planned into this
  week; switching back keeps the plans but hides them.
- Each week has an optional **week goal** and **retro note**, and a
  **Week review**: the goal, the cards completed, slipped, archived, and
  (in a week not yet ended) remaining, each listed once, and the retro.
  Past weeks keep their review after a switch back to continuous.
- **This week** (`GET /boards/this-week`): the current week of every
  weekly board, each under its own columns with its week goal, in one read.
- **Carry-over**: when a week ends, a card in it that isn't completed or
  archived moves into the next week and slips out of the one it left
  (`slipped` lists those weeks). It runs whenever coreban next touches the
  owner's cards, so the outcome is the same however late that is. A card
  reopened or restored after its week ended comes back into this week
  without slipping.

**Cards**
- A title and a markdown description, in a column; drag between and within
  columns (position is priority — no separate priority field).
- An optional **due**: a calendar date, or a date and time read in the
  owner's timezone. It reads back as whichever was set. A due may have a
  **start**, an earlier day, which makes the card a span; overdue, due
  reminders and weeks go by the due alone.
- **Subtasks**: a card can sit under another card of its board, its parent,
  at any depth but never in a cycle. A subtask is a full card, with its own
  column, due, labels and week. Deleting the parent makes its subtasks plain
  cards; archiving it leaves them as they are.
- **Blocked by**: a card can wait for other cards on its board
  (`PUT`/`DELETE …/cards/{cardID}/blockers/{blockerID}`), never in a circle.
  Every card carries `blocked_by` and `blocks`, each with its title, status
  and whether it is archived; a blocker that is done or archived is no longer
  in the way. Nothing stops a blocked card from moving. A deleted card takes
  its links with it.
- **Move to another board** (`POST …/cards/{cardID}/transfer`): the card and
  every card under it go, each to a column of its status (or the card to one
  you name). Labels the new board has by name stay, the rest drop, and
  so do blocks with cards left behind.
- **Templates**: named starting points per board, a title, a description and
  labels to prefill, and (coregateway#230) the column a card starts in
  (`column_id`, cleared when the column is deleted) and up to five
  `reminders` before its date: `{"minutes": 60}` before a timed due,
  `{"days": 1, "time": "09:00"}` before a day's, `{"start": "08:00"}` on a
  range's first day. A template has no dates of its own; the web turns its
  reminders into the card's once the card gets one. A card keeps no link to
  its template.
- **Archive** hides a card without losing it (listable, restorable to the
  bottom of its column); **delete** is permanent and takes the card's
  labels and reminders with it.

**Labels**
- Defined per board (names unique on it, ignoring case), applied to that
  board's cards; deleting a label takes it off its cards and templates.
- A colour is picked (a theme swatch, or a named hue such as teal) or left
  automatic.

**Reminders** (pushed through ntfy and Web Push)
- One-off at a moment, or recurring: daily, on chosen weekdays, or every N
  days — at a time of day in the owner's timezone, across daylight saving.
- Optionally about a card, with a one-click "remind me at due". A card's
  reminders stay quiet while it is Done or archived and carry on after.
- Missed one-offs arrive once, marked late; missed recurring occurrences
  are skipped, never replayed. Nothing is ever sent twice (ADR-0002).
- When no target can take one (ntfy down, say), it is tried every 30 seconds:
  a recurring one until it is an hour late, a one-off for a day. The list
  says why meanwhile, and says "may not have been sent" when coreban stopped
  while sending it.
- Sent at the owner's **alert level**, Emergency by default, with optional
  quiet hours ([Alert levels](#alert-levels)).
- A per-owner cap (`REMINDER_CAP`) keeps one account from flooding ntfy
  and the push services.

**Feed** (notes to yourself, like a chat with yourself)
- Post plain notes, up to 4000 characters (an admin's 12,000), read back newest last and
  paged back in time by a cursor that never skips or repeats a note.
- Edit a note's text; **archive** hides it from the Feed (ADR-0006), where
  `?archived=include` shows it again to restore; **permanently delete** is the
  only way to remove one. Notes are kept forever otherwise.
- **Pin** a note to find it again (`?pinned=only`).
- **Pages**: a note made a page is read and edited on its own screen and may
  hold 100,000 characters (`?page=only`).
- **Edits that cross** (ADR-0010): an edit may carry the text it started from.
  Edits of different lines merge; where both changed the same lines, the newer
  wins and the other is kept as a **conflict copy**, a note of its own
  (`GET /notes/conflicts`).
- **Link previews** (`GET /links/preview?url=`): a Reddit post's title,
  subreddit and author, read from Reddit when asked and kept nowhere. The web
  reads YouTube's itself.
- **Saved links** (`POST /links/save`, coregateway#287): makes a page of the
  post or article a link leads to, with its images as the page's attachments.
  See [Saving links](#saving-links).
- **Linked notes** (ADR-0003): a reminder or card created with
  `"note": "new"` gets a note in the same transaction, and `"note": "<note
  id>"` converts a plain note in place. The note keeps no text of its own:
  the feed shows the record as it is now. Whichever way the record is
  deleted (directly, with its card, or with its board), a trigger saves its
  last state on the note, shown as deleted. Archiving the note archives its
  card or deletes its reminder; restoring brings back a card archived with
  it.
- **Expense and income notes**: corefinance records link by kind and id,
  unchecked (coreban has no credential to call corefinance). The web
  creates the record in corefinance, then posts the note; it reads the
  record live from corefinance, and saves the content it last showed as
  the note's snapshot once it finds the record gone (first one wins).
  Every expense and income has a note, on its own date (or at its own time):
  the web sends the records it reads to `POST /notes/sync`, which creates the
  missing notes and moves those whose record moved. A note the sync made goes
  with its record; one posted from the Feed stays, showing the snapshot
  (ADR-0005).
- **Replies**: a plain note posted with `"reply_to": "<note id>"` answers
  one of the caller's notes that isn't archived; one the caller doesn't
  hold (it may have been permanently deleted while the reply waited to be
  sent) leaves it a plain note. Every note response
  carries `reply_to` on a reply: the quoted note as it is now (still
  quoted once archived), or `{"deleted": true, "note": null}` once it was
  permanently deleted. Converting a reply to a reminder or card keeps it a
  reply.

- **Search** (`POST /notes/search`): the caller's notes showing every word
  typed, case-insensitively, in their text, reminder, card, or a deleted
  record's snapshot, paged like the feed. Live expenses and incomes are
  matched by the web, which can read them, and named in the request
  (`records`, at most 1000): coreban keeps no copy of their text
  (ADR-0003).

**Attachments** (ADR-0004)
- A plain note can carry up to 10 images, videos or files, with or without text
  (its caption). Images arrive as WebP (compressed on the phone, at most
  5 MB) or an animated GIF; videos as MP4, WebM or MOV, at most 25 MB,
  with an optional poster frame; files as PDF, Office and OpenDocument, RTF,
  text, CSV, Markdown or ZIP, at most 25 MB, under the name they were picked
  as. An admin may attach up to 100 MB of any of them. They are fixed once posted; a caption can be edited or cleared. Only an
  admin's page takes more afterwards (`POST /notes/{id}/attachments`), as many
  as it needs.
- Bytes live in an S3-compatible bucket (R2 in production), never in
  Postgres. The web asks for a signed upload link per file, PUTs the file
  straight to the bucket (the signature pins its size and type), then
  posts the note naming the uploads; coreban checks each is there. The
  Feed shows each attachment with a read link signed afresh (an hour),
  and a filename for Download. An admin's targeted read lists another
  owner's attachments without links. A read link is reused while it has
  over half its hour left, so the phone's cache can serve the file. An
  upload link works for 15 minutes; within them the owner could replace
  their own file with another of the same size and type (accepted).
- Each owner may store `ATTACHMENT_QUOTA` (default 5GB), counting
  archived notes, unfinished uploads, and files waiting to be deleted;
  admins have no quota. Demo guests (the gateway's `guest` scope) can't
  upload. Without `S3_ENDPOINT` attachments are off and uploads answer
  503.
- The bucket follows the database. Permanently deleting a note queues its
  files (posters included) for deletion in the same transaction; an
  upload no note took within 24 hours is swept hourly, its files queued
  the same way. A cleaner inside coreban-api deletes queued files once
  their upload links have expired (15 minutes after the upload was
  reserved; sooner, the owner could upload a file again that nothing
  tracks), retrying a refused delete with backoff (30s doubling to an
  hour) until the bucket confirms. Several cleaners may run: each file is
  leased to one at a time. Archiving and restoring never touch files.

**Calendars**
- An owner adds up to 50 calendar feeds by their iCal address, such as a
  Google calendar's secret one, each with a name and colour. coreban fetches
  each every 15 minutes, and at once when it is added, re-addressed or synced
  by hand; a failed fetch keeps the last events and says why. Read-only:
  nothing is written back, and events never notify.
- Repeating events are expanded from a year back to two years ahead. An event
  keeps its link to join online.
- The address is a secret: never logged, shown only when the owner asks
  (`GET /calendars/{id}/address`), and exported only in an encrypted export.
  Only public addresses are fetched, never the homelab's network.

**Page vault and journal**
- Admins only, one account at a time each, turned on in Settings:
  [below](#page-vault-and-journal).

**Quests** (`/quests`, coregateway#209)
- A quest is something its owner means to do on set weekdays: a title, a note,
  an area of life (`body`, `voice`, `mind`, `craft`), and an amount. An amount
  of 1 is done or not; more counts up in steps, such as 20 min by 5. Its
  `kind` tells the web what opening it does: nothing (`plain`), a speaking
  game (`speak`) or a quiet timer (`reflect`). At most 100 per owner.
- A quest may instead have up to 6 `parts` (coregateway#223), each
  `{name, goal, unit, step}`, such as a walk to tick and 100 push-ups by 10.
  Its `goal` is then its number of parts, with no unit, and a day's progress
  is how many parts reached their own goal, so clearing, streaks, the summary
  and the quest messages work as for any quest. A part's count may pass its
  goal. Editing the parts carries today's counts over by part name.
- `PUT /quests/{id}/days/{date}` sets a day's progress as its total, for today
  or the 30 days before, so a resend changes nothing and the latest tap wins.
  A quest with parts takes `{"parts": [counts…]}` instead, one total per part
  (a plain `progress` is refused, since it can't say which part moved); the
  day keeps the counts. Dates are the owner's (the gateway's `tz`).
- A day with nothing written counts as not done; no job writes it down.
  Changing a quest's days or amount, or archiving it, first writes down the
  scheduled days before the change, so history never moves.
- `GET /quests/summary?days=30`: per day and per area, how many quests were
  scheduled and cleared, and each quest's streak of scheduled days. Today
  adds to a streak once cleared and never breaks it.
- Quests are in migration 00044, and parts in 00046 (additive: the binary
  before it runs on it). Until they have run, `/quests`, export and import
  answer 500; everything else works. Export and import carry the parts and
  each day's counts.

**Messages** (`/messages`, coregateway#212)
- What coreban told an owner, kept for 90 days whether or not it was pushed:
  the day's quests arriving (morning), quests still open (evening), all of the
  day's quests cleared, and each reminder that fired. `GET /messages?limit=`
  gives the newest and the unread count; `POST /messages/read` `{"ids": […]}`
  marks them read on every device.
- The morning and evening messages (07:00 and 20:00 until changed) name all
  the quests in one message, and the evening one only comes if something is
  open. Each date is decided once, in `quest_alerts`, before anything is
  sent, so each goes out at most once (ADR-0002) however many coreban-api run,
  and moving timezone neither repeats nor skips one. Missed while coreban was
  down, it comes late at Normal, until that day's next one takes over.
- The dispatcher that sends reminders also sleeps until the next of these; it
  never polls.
- The cleared message is made once a date, is never pushed, and stays if a
  quest is undone.
- Messages are in migration 00045. Until it has run, reminders go out as
  before, `/messages` answers 500, and no quest messages are made.
- `POST /messages/money` `{"key", "title", "body", "urgent"}` keeps a nudge
  about the owner's budget and pushes it (coregateway#242). corefinance works
  nudges out and never calls coreban, so the web passes them on when it sees
  one: a nudge comes when Core is open or a record is saved, not by itself.
  One `key` is kept and pushed once, however many devices send it. An urgent
  one goes at the reminders' level, any other at Normal; quiet hours and
  Silent hold. In migration 00048: until it has run this answers 503.

**Export and import**
- `GET /export` is the Kanban part of a coregateway export
  (`schemas/kanban.v1.json`): boards, cards, weeks, reminders, quests and
  notes.
  `POST /import` loads one, at most 25 MB; `?dry_run=true` only reports. Your
  own file keeps its ids, another account's is copied under ids derived for
  you. An imported reminder never sends for a time already past. The demo
  account can't import.

**Notification targets and timezone**
- Each owner sets their ntfy topic (always `coreban-…`, never a URL, one
  owner per topic), and turns on Web Push per device in the web app, which
  then shows reminders as CORE notifications. Every reminder goes to all
  of them. Without a topic or a device nothing is sent, and the reminder
  list says why.
- The owner's timezone is the gateway's (coregateway ADR-0005), not a
  coreban setting: requests read it from the internal token's `tz` claim.
  coreban records the zone it last saw for each owner, and uses it where
  there is no claim: a token from a gateway that doesn't send `tz` yet
  (UTC if none was ever seen), and the reminder dispatcher.

**Access**
- Only the gateway's internal token (audience `coreban`) is accepted;
  coreban fails closed if it can't fetch the gateway's signing keys.
- Every query is scoped to the owner. API keys scoped `coreban:read` /
  `coreban:write` work through the gateway; an admin's targeted read
  (`act_as`) sees another owner's data, but writes always bind to the
  caller.

**Offline writes** (ADR-0007; the web's Outbox queue, coregateway ADR-0009)
- Creates of notes and attachment reservations take an optional `"id"`,
  the UUID the web picked. Not a UUID, or the nil UUID, is 400; an id the
  caller already holds answers 200 with that record unchanged (a resend:
  an upload counts toward the quota once); an id another owner holds is a
  plain 409. Without `id` coreban picks one.
- A note takes an optional `"posted_at"` (RFC 3339), when it was written,
  capped at now, so a note written offline sits where it was written.
- Edits take an optional `"edited_at"` (RFC 3339), when the device made
  them, capped at now; absent is now. Each record keeps an edit time per
  field (`field_edited_at`), and a write changes a field only when its
  time is no older than that field's (an equal time goes to the write), so
  two devices' edits to different fields both stay and the later edit of
  one field wins. Archived is a field: an archive and an older text edit
  both apply. An edit to a record that is gone is 404.
- A note's `front` is its properties (coreban#78): front matter's text,
  without the `---` lines, `""` when it has none. `PATCH` takes it whole, the
  later edit winning; it holds any keys, at most 10,000 characters, never the
  vault's own `core_id` and `created`. Its text is never changed by it. A new
  `date` in it (`YYYY-MM-DD`, or with `THH:mm`, in the owner's zone) moves the
  note there in the Feed, never past now: `posted_at` follows.
- Boards, columns and cards take `id` and `edited_at` the same way; a
  create's `edited_at` is the edit time of the fields it sets. A board's
  name, a column's name, status and position, and a card's title,
  description, due, archived and place (its column and position, which a
  move changes together) each keep an edit time, so the later move wins.
  A card moved before it was archived still moves when the move arrives
  later. A card created with an `id` for a column the owner no longer
  holds (deleted while the card waited) lands in the board's first column with
  `"column_gone": true`; one for a board that is gone is 404. A move with
  `edited_at` to such a column lands the same way, at the bottom, unless it loses to a
  later move (then nothing changes); a column on another of the owner's
  boards stays 400.
- Labels take `id` and `edited_at` the same way, and keep an edit time
  for their name. A label created with an `id` whose name the board
  already has answers 200 with that label and `"matched": true`, so a
  label made offline on two devices under the same name becomes one (the
  web re-points its queued card-label writes from the id it picked to the
  one returned); without an `id` a taken name is 409 as before. Each label on a card
  keeps its own edit time (`label:<id>` in the card's `field_edited_at`):
  applying or removing one takes an optional `{"edited_at": …}` body and
  answers 200 with the card and whether it applied, so a label added on
  one device and a title changed on another both stay. A card's
  old whole-set `labels` time is the default for labels without their
  own. A change to a label or card that is gone is 404.
- Reminders take `id` and `edited_at` too; message, schedule and card
  each keep an edit time. A schedule must have been in the future when
  the reminder was made (`edited_at`). One made offline whose time passed
  before it synced is sent once, late, on the dispatcher's next pass if
  that time passed less than 24 hours ago, and otherwise saved without
  sending for that time (for a recurring reminder, its first time after
  it was made; ADR-0002 still holds). An edit that moves a one-off does the
  same; one that changes a recurring reminder goes on from its next time. A card_id
  that isn't one of the caller's cards (gone, or someone else's) is 404.
- Quests take `id` and `edited_at` the same way, with an edit time per field
  (the amount, its unit and its step are one field) and one per day's
  progress.

## Saving links

`POST /api/coreban/links/save` with `url`, and optionally `id` (the page's,
picked by the web, so a resend makes one page) and `text` (pasted by the owner,
kept instead of what the site gives). It answers 201 with `note`,
`missing_images` (images left as links to the original), `missing_videos` (videos
left as a still and a link) and `no_text` (the page
has only the title and link). A site that can't be read is 422 with why; the web
then asks for the text. Demo accounts are refused.

| Link | Read from | Kept |
| --- | --- | --- |
| X post | FxTwitter's public API (`api.fxtwitter.com`), a third party that learns the post's id; when it is down, X's oEmbed, which gives the start of the text and no images | the post and the rest of its author's thread, long articles with their headings and links, photos, videos, the quoted post |
| YouTube video | its oEmbed and page | title, channel, picture, description; no transcript |
| Reddit post | its oEmbed | title, subreddit, author. Reddit refuses everything else to a server, so the text has to be pasted |
| Any other page | the page itself, once, without running its scripts | the article as a reader view shows it (go-readability), as Markdown |

It asks as `coreban-link-saver/1` and never pretends to be a browser. Only
public addresses are reached, checked on the address dialled
(`internal/publicnet`, shared with calendar feeds). Limits: 5 MB a page, 10 MB an
image, 10 images (40 for an admin), PNG, JPEG, GIF or WebP, 50 seconds in all
(the way to CORE gives up at 60), two saves at a time. A
video on X (coregateway#289) is kept as its best MP4 of at most 60 MB (25 MB for
anyone but an admin), streamed to the bucket with its still as the poster; if
that fails or runs out of time, a smaller file, and then the still and a link. Images and videos count
toward the owner's quota. No migration or setting is needed.

## Running

| | |
|---|---|
| Port | `6972` |
| Liveness | `GET /health` — no token |
| API | `/api/coreban/*` — gateway internal token only (audience `coreban`), else 401 |
| Verified health | `GET /api/coreban/health` — `{"status":"ok","owner":…}` once token + database work |
| Boards | `GET/POST /api/coreban/boards`, `GET/PATCH/DELETE /api/coreban/boards/{id}` — see `coreban-api.http` |
| Columns | `POST /api/coreban/boards/{id}/columns`, `PATCH/DELETE …/columns/{columnID}`, `POST …/columns/{columnID}/move` — see `coreban-api.http` |
| Cards | `GET/POST /api/coreban/boards/{id}/cards` (`?archived=true` lists archived), `GET/PATCH/DELETE …/cards/{cardID}`, `POST …/cards/{cardID}/move`, `POST …/cards/{cardID}/transfer` (to another board) — see `coreban-api.http` |
| Templates | `GET/POST /api/coreban/boards/{id}/templates`, `PATCH/DELETE …/templates/{templateID}` |
| Weeks | `GET /api/coreban/boards/this-week`; `GET/PATCH /api/coreban/boards/{id}/weeks/{week}` (goal and retro), `GET …/weeks/{week}/review` |
| Labels | `GET/POST /api/coreban/boards/{id}/labels`, `PATCH/DELETE …/labels/{labelID}`; on a card `PUT/DELETE …/cards/{cardID}/labels/{labelID}` |
| Settings | `GET/PUT /api/coreban/settings` — ntfy notification target (`ntfy_topic`), and `push_devices`, how many devices take Web Push; `saved` is false until the owner saves their own. A `timezone` a client still sends is ignored |
| Alerts | `GET/PUT /api/coreban/alerts` — `reminders` (`normal`, `high`, `emergency`), `quiet_hours` (`on`, `start`, `end` as `HH:MM`), and `core_url`, kept when left out; `POST /api/coreban/reminders/test` with a `level` sends one now |
| Web Push | `GET /api/coreban/push` — coreban's VAPID public key (`public_key`); `PUT /api/coreban/push/devices` registers a device (its `PushSubscription` JSON), `DELETE …/push/devices?endpoint=` removes one — see `coreban-api.http` |
| Reminders | `GET/POST /api/coreban/reminders`, `GET/PATCH/DELETE …/reminders/{id}` — see `coreban-api.http` |
| Notes | `GET/POST /api/coreban/notes` (`?before=&limit=` pages back), `GET/PATCH/DELETE …/notes/{id}` — see `coreban-api.http`; `GET …/notes/conflicts`; `POST …/notes/sync` (budget records' notes); `GET …/notes/days?from=&to=` lists the dates (owner's zone, at most 62 days) with a note that isn't archived; `POST …/notes/search` finds notes |
| Attachments | `POST /api/coreban/attachments` — a signed upload link for one image, video or file; post the note with `"attachments": [ids]`. `POST …/notes/{id}/attachments` adds to an admin's page |
| Calendars | `GET/POST /api/coreban/calendars`, `PATCH/DELETE …/calendars/{id}`, `POST …/calendars/{id}/sync`, `GET …/calendars/{id}/address`, `GET …/calendars/events?from=&to=` (at most 400 days) |
| Links | `GET /api/coreban/links/preview?url=` — a Reddit post's preview; `POST …/links/save` — makes a page of a link |
| Vault | `GET/PUT /api/coreban/vault` — its status and setting; `GET …/vault/free-name?name=` |
| Journal | `GET/PUT /api/coreban/journal` — its status and setting; `GET …/journal/entries` (`?q=` searches), `GET/PUT/DELETE …/journal/entries/{name}`, `PUT …/journal/entries/{name}/name`, `GET …/journal/assets/{file}`, `POST …/journal/assets` |
| Export | `GET /api/coreban/export`, `GET …/export/missing` (attachments whose file isn't in storage, which a full export leaves out), `GET …/export/media/{id}`, `POST /api/coreban/import` |
| Deleted users | `DELETE /api/coreban/owner` deletes everything of the token's user, their files in the bucket too: only the gateway can call it, for a user whose deletion is due, and it is safe to repeat (coregateway ADR-0011). A new table with a user column joins the list in `internal/erase/erase.go` |

coreban refuses to start if it cannot fetch the gateway's JWKS
(`JWT_JWKS_URL`). Copy `.env.example` to `.env`, then, once per
environment, create the schema and `coreban_role`, generating its password
as `bootstrap.sql` runs:

```sh
MIGRATION_URL=$(grep -m1 '^MIGRATION_URL=' .env | cut -d= -f2-)
PW=$(openssl rand -base64 24 | tr -d '/+=')
sed "s/REPLACE_ME/$PW/" internal/db/bootstrap.sql | psql "$MIGRATION_URL" -v ON_ERROR_STOP=1
echo "$PW"   # coreban_role's password, for DATABASE_URL
```

Then:

```sh
make migrate-up      # or, in the image: ./coreban-api migrate
make run
```

### Environment variables

| Variable | Default | What |
|---|---|---|
| `DATABASE_URL` | (required) | Runtime connection, as `coreban_role`. The vault worker holds a session lock, so its own must not go through a transaction-mode pooler |
| `MIGRATION_URL` | (required to migrate) | Migrations only, as the owner, never through such a pooler |
| `PORT` | `6972` | |
| `JWT_JWKS_URL` | `https://gateway.internal/.well-known/jwks.json` | The gateway's signing keys; on Compose `http://coregateway-api:8080/.well-known/jwks.json` |
| `JWT_ISSUER`, `JWT_AUDIENCE` | `https://gateway.internal`, `coreban` | Must match the gateway's; the audience is `coreban` alone |
| `NTFY_URL`, `NTFY_TOKEN` | off | [ntfy server](#ntfy-server); the token is required with the URL |
| `REMINDER_CAP` | `100` | Most reminders one owner may have |
| `S3_ENDPOINT`, `S3_BUCKET`, `S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY` | off | [Attachments bucket](#attachments-bucket) |
| `S3_REGION` | `auto` | |
| `S3_PUBLIC_ENDPOINT` | `S3_ENDPOINT` | The bucket's address as phones reach it, when it differs |
| `ATTACHMENT_QUOTA` | `5GB` | Most one owner may store; admins have no limit |
| `VAULT_DIR` | `/vault` | The vault worker's folder |
| `JOURNAL_DIR`, `JOURNAL_ASSETS_DIR` | `/journal`, `/assets` | The journal service's folders |
| `JOURNAL_URL` | unset | The journal service's address. Unset, the API reads the folders itself |

## Page vault and journal

Both put files on the homelab's disk behind the dashboard, for Obsidian or
any editor. Each belongs to one admin at a time, who turns it on in Settings.

- **The page vault** (ADR-0009) keeps that admin's pages as Markdown files in
  `VAULT_DIR`, both ways, every 5 seconds: an edited file edits its page, a new
  file becomes a page, a deleted one archives its page. Run one
  `coreban-vault-worker`, as the folder's owner.
- **The journal** (ADR-0011) is the admin's own Obsidian journal, read and
  written in place: nothing is synced or copied to the database or the bucket.
  Deleting an entry moves it to the folder's `.trash`. An attachment (an image,
  video or PDF) may be up to 100 MB, streamed to the disk as it arrives.

Setup on Compose and k3s, how the vault syncs, and troubleshooting: coregateway's
[vault runbook](https://github.com/ejsadiarin/coregateway/blob/main/docs/deploy/coreban-vault.md).

## ntfy server

Reminders go to `NTFY_URL` with `NTFY_TOKEN`. Each owner's notification
target is only a topic name on that server: never a URL, always prefixed
`coreban-` (enforced by the API and the database), and claimed by one owner
at a time. The prefix only protects anything if the server enforces it too:

```yaml
# server.yml: nobody reads or writes without an account
auth-file: /var/lib/ntfy/user.db
auth-default-access: deny-all
```

```sh
ntfy user add coreban                          # coreban's own account: role user, never admin (admins bypass ACLs)
ntfy access coreban 'coreban-*' write-only     # write to coreban-* and nothing else
ntfy token add coreban                         # → NTFY_TOKEN

ntfy access <you> coreban-<name> read-only     # each owner subscribes with their own account
```

With anonymous access denied, a topic name is not a secret anyone can
subscribe to, and a leaked `NTFY_TOKEN` cannot reach topics outside
`coreban-*`.

## Alert levels

How hard reminders and the daily quest messages get their owner's attention,
each with its own level, set in the web app's Settings → Reminders
(`/api/coreban/alerts`; a field left out of a `PUT` stays as it is):

| Level | ntfy priority | Web Push urgency |
|---|---|---|
| `silent` | not pushed: kept in the message list only | not pushed |
| `normal` | `default` (3) | normal |
| `high` | `high` (4) | high |
| `emergency` (the default for both) | `max` (5): the phone's longest vibration | high, and the notification stays until dismissed where the browser allows it |

- **Quiet hours** (off by default, 23:00 to 07:00 when turned on) are read on
  the owner's clock and lower High and Emergency to Normal. Nothing is
  delayed or dropped.
- Anything sent late is at most Normal, so a catch-up after downtime doesn't
  buzz once per missed reminder.
- **Send a test** (`POST /api/coreban/reminders/test`) sends one notification
  at the level asked for, even in quiet hours, and stores nothing.
- Tapping an ntfy notification opens CORE at the reminder's card. The web app
  saves its own address with these settings (`core_url`), so there is nothing
  to configure; until then, a tap opens the ntfy app. The address is updated
  whenever an alert setting is changed, and by **Send a test** when the app
  runs at a different address than the stored one. From `localhost`, the
  stored one stays.

On an Android phone:

1. In the ntfy app, subscribe to the owner's `coreban-…` topic.
2. To be reached during Do Not Disturb, open Android's notification settings
   for ntfy and allow its max-priority channel to override it.
3. Turn off **Notify this device** for CORE on that phone, or every reminder
   is listed twice. Web Push can't give the long vibration: Android uses the
   browser's own.

If both are on, the browser's copy is shown silently on Android once ntfy has
taken the notification (`alerted` in the push). Android stops a vibration when
another notification vibrates, and the ntfy app's `high` pattern is the first
third of its `max` one, so a second buzz made Emergency feel like High. An
Android device without the ntfy app therefore shows these without a sound.

If Emergency still feels like High with nothing else arriving, open Android's
notification settings for ntfy and check its max-priority channel: Android
keeps whatever vibration was set there by hand.

On an iPhone, `max` breaks through silent mode only if the ntfy app's
critical alerts are allowed. That isn't tested here.

The settings live in `alert_settings` (migration 00043). Until that has run,
reminders go out at the defaults and saving these settings fails.

## Web Push

A device the owner turns notifications on for (the web app's Settings,
**Notify this device**) registers its push subscription with coreban, and
each reminder goes to it through the browser's own push service: FCM for
Chrome, Mozilla's for Firefox, Apple's for Safari (iOS 16.4+, CORE added to
the Home Screen). The web app's service worker shows it as a CORE
notification, and a tap opens the reminder's card. The phone needn't reach
the homelab, but coreban must reach those services over the internet.

Where the browser shows notification buttons (Chrome and Firefox on
Android; not iOS), each reminder has **Snooze 10m**, which creates a
one-off reminder of the same message (and card) ten minutes on, and, for a
reminder on a card, **Done**, which moves the card to its board's first
Done column. The service worker queues them in the web app's Outbox with
that device's session, as any write (coregateway ADR-0009), so each push
carries what they need: the owner, the message, and the Done column.

Nothing to configure: coreban makes its VAPID key pair (which signs each
push) the first time it needs one and keeps it in the database. Changing
it would orphan every device, so it is never rotated. coreban only sends
to the browser push services' hosts (`*.googleapis.com`, `*.mozilla.com`,
`*.push.apple.com`, `*.notify.windows.com`), and refuses to register any
other endpoint. A push the service answers 404 or 410 for means the device
unsubscribed or was cleared: coreban forgets it. Pushes live 12 hours at
the push service for a device that is off.

## Reminders

The dispatcher runs inside `coreban-api`. It sleeps
until the next reminder's moment (or a create, reschedule, settings
save, device registered, or a request showing the owner in a new zone,
wakes it), so an idle coreban leaves the database alone. Each occurrence
goes out at most once (ADR-0002), to every target the owner has: their ntfy
topic (when `NTFY_URL` is set) and each of their devices.

The dispatcher has no token, so it reads each owner's timezone as the
zone coreban last saw for them. A zone the owner changes at the gateway
reaches it with their next request to coreban, which re-anchors their
recurring reminders to the new zone.

- **On time**: sent at its moment.
- **Missed** (coreban was down, or the owner had no notification target):
  a one-off is sent once when it can be, titled "Late reminder" with when
  it was set for. A recurring reminder skips what it missed and carries on
  from its next occurrence; nothing is replayed.
- **Sent to some targets**: if any target (the ntfy topic or a device)
  took it, it counts as sent, and the targets that failed are logged, not
  retried, so the others never get it twice.
- **No target reachable yet** (ntfy down or answering 5xx after three
  quick tries, a push service unreachable or answering 5xx/429, and no
  other target took it): put back and retried every 30 seconds.
- **Refused** (every target refused: ntfy answered 4xx, such as 403 for a
  topic coreban's token can't write, or a push service did): not retried;
  the reminder's `last_delivery.error` says why, per target, and
  rescheduling it re-arms it.

A schedule is a one-off (`{"kind": "once", "at": …}`, an RFC 3339 instant
or a wall-clock time with no offset read in the owner's timezone) or a
recurring preset at a time of day in the owner's timezone: `daily`,
`weekly` on `weekdays` (`MO` … `SU`), or `every` N `days` counting `from` a
date. Recurring schedules are stored as an iCalendar RRULE with a floating
DTSTART, so they follow the owner when they change timezone; daylight
saving keeps them at their local time. Responses render times in the
owner's zone. An owner may have at most `REMINDER_CAP` reminders.

A reminder can be about a card (`card_id`; its message defaults to the
card's title, and `GET …/reminders?card_id=` lists a card's). `{"kind":
"due"}` reminds once at the card's due: its moment, or **09:00 in the
owner's timezone** on a date-only due; it does not follow later changes to
the due. While the card is completed (in a Done column) or archived, its
reminders are skipped when they come due (a one-off's moment is used up,
a recurring one carries on from its next occurrence) and listed as
`paused`; nothing is deleted. Deleting the card deletes them.

## Attachments bucket

Any S3-compatible bucket works (`S3_*` in `.env.example`). For R2: create
a private bucket, an API token with object read and write on it alone,
and a CORS rule allowing `PUT` and `GET` (header `content-type`) from the
dashboard's origins, since phones upload and read directly. Tests and the
e2e stack use versitygw locally (`internal/testharness/bucket.go`,
`internal/tools/s3setup`).

## Queries

SQL lives in `internal/db/queries/`; `make sqlc` regenerates the typed Go in
`internal/db/sqlc/` (sqlc v1.31.1) from those queries and the migrations.
Never edit the generated files; `make sqlc-check` fails when they're stale.

## Tests

```sh
make test        # unit + integration (needs Docker)
make test-unit   # no Docker
```

Integration tests use `internal/testharness`: `Postgres(t)` gives a shared
disposable Postgres scoped to the `coreban` schema with migrations applied,
and `Router(t, Identity{Owner: …})` drives the production router with that
identity injected in place of a gateway token. Create a fresh owner per test.
