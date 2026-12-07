# coreban

Kanban boards and reminders (pushed by ntfy and Web Push), served as a downstream service behind
[coregateway](https://github.com/ejsadiarin/coregateway). Vocabulary:
`CONTEXT.md`; decisions: `docs/adr/`. The dashboard's **Kanban** section
(`web/` in coregateway) is its UI.

## Quick start

**The easy way: run it with everything else.** From a coregateway checkout,
its `local-up` target builds and starts coreban, the gateway, the other services
and the dashboard, with their own Postgres and an S3 server for
attachments. See coregateway's
[Quick start](https://github.com/ejsadiarin/coregateway/blob/main/README.md#quick-start-the-whole-stack-locally). Reminders
are sent there only by Web Push, since the local stack has no ntfy.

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
| The `coreban` schema and `coreban_role` in Neon's `coredb` | Everything | [Running](#running) below, or coregateway's [Setting up Neon](https://github.com/ejsadiarin/coregateway/blob/main/README.md#setting-up-neon) for the whole stack |
| The gateway, reachable at `JWT_JWKS_URL` | Everything: coreban refuses to start without its keys | [coregateway](https://github.com/ejsadiarin/coregateway/blob/main/README.md) |
| A `.env` from `.env.example` | Everything | `DATABASE_URL`, `MIGRATION_URL` and `JWT_JWKS_URL` are required |
| An ntfy server, and a write token limited to `coreban-*` topics | Sending reminders to ntfy (optional: without `NTFY_URL` they go by Web Push only) | [ntfy server](#ntfy-server) below |
| A Cloudflare R2 bucket, an API token and a CORS rule | Images and videos in the Feed (optional: without `S3_ENDPOINT` uploads answer 503) | coregateway's [R2 runbook](https://github.com/ejsadiarin/coregateway/blob/main/docs/deploy/coreban-attachments.md); short version in [Attachments bucket](#attachments-bucket) |

One image, `Dockerfile.coreban-api`. Run `make migrate-up` (or
`./coreban-api migrate` in the image) before deploying a new image; nothing
migrates at start.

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
  owner's timezone. It reads back as whichever was set.
- **Archive** hides a card without losing it (listable, restorable to the
  bottom of its column); **delete** is permanent and takes the card's
  labels and reminders with it.

**Labels**
- Defined per board (names unique on it, ignoring case), applied to that
  board's cards; deleting a label takes it off its cards.

**Reminders** (pushed through ntfy and Web Push)
- One-off at a moment, or recurring: daily, on chosen weekdays, or every N
  days — at a time of day in the owner's timezone, across daylight saving.
- Optionally about a card, with a one-click "remind me at due". A card's
  reminders stay quiet while it is Done or archived and carry on after.
- Missed one-offs arrive once, marked late; missed recurring occurrences
  are skipped, never replayed. Nothing is ever sent twice (ADR-0002).
- A per-owner cap (`REMINDER_CAP`) keeps one account from flooding ntfy
  and the push services.

**Feed** (notes to yourself, like a chat with yourself)
- Post plain notes, up to 4000 characters, read back newest last and
  paged back in time by a cursor that never skips or repeats a note.
- Edit a note's text; **archive** collapses it in place (restorable);
  **permanently delete** is the only way to remove one. Notes are kept
  forever otherwise.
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
  Archiving such a note archives only the note: the web deletes the record
  first.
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
- A plain note can carry up to 10 images or videos, with or without text
  (its caption). Images arrive as WebP (compressed on the phone, at most
  5 MB) or an animated GIF; videos as MP4, WebM or MOV, at most 25 MB,
  with an optional poster frame. They are fixed once posted; a caption
  can be edited or cleared.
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
  it was made; ADR-0002 still holds). An edit never sends late. A card_id
  that isn't one of the caller's cards (gone, or someone else's) is 404.

## Running

| | |
|---|---|
| Port | `6972` |
| Liveness | `GET /health` — no token |
| API | `/api/coreban/*` — gateway internal token only (audience `coreban`), else 401 |
| Verified health | `GET /api/coreban/health` — `{"status":"ok","owner":…}` once token + database work |
| Boards | `GET/POST /api/coreban/boards`, `GET/PATCH/DELETE /api/coreban/boards/{id}` — see `coreban-api.http` |
| Columns | `POST /api/coreban/boards/{id}/columns`, `PATCH/DELETE …/columns/{columnID}`, `POST …/columns/{columnID}/move` — see `coreban-api.http` |
| Cards | `GET/POST /api/coreban/boards/{id}/cards` (`?archived=true` lists archived), `GET/PATCH/DELETE …/cards/{cardID}`, `POST …/cards/{cardID}/move` — see `coreban-api.http` |
| Labels | `GET/POST /api/coreban/boards/{id}/labels`, `PATCH/DELETE …/labels/{labelID}`; on a card `PUT/DELETE …/cards/{cardID}/labels/{labelID}` |
| Settings | `GET/PUT /api/coreban/settings` — ntfy notification target (`ntfy_topic`), and `push_devices`, how many devices take Web Push; `saved` is false until the owner saves their own. A `timezone` a client still sends is ignored |
| Web Push | `GET /api/coreban/push` — coreban's VAPID public key (`public_key`); `PUT /api/coreban/push/devices` registers a device (its `PushSubscription` JSON), `DELETE …/push/devices?endpoint=` removes one — see `coreban-api.http` |
| Reminders | `GET/POST /api/coreban/reminders`, `GET/PATCH/DELETE …/reminders/{id}` — see `coreban-api.http` |
| Notes | `GET/POST /api/coreban/notes` (`?before=&limit=` pages back), `PATCH/DELETE …/notes/{id}` — see `coreban-api.http`; `GET …/notes/days?from=&to=` lists the dates (owner's zone, at most 62 days) with a note that isn't archived; `POST …/notes/search` finds notes |
| Attachments | `POST /api/coreban/attachments` — a signed upload link for one image or video; post the note with `"attachments": [ids]` |

coreban refuses to start if it cannot fetch the gateway's JWKS
(`JWT_JWKS_URL`). Copy `.env.example` to `.env`, then, once per
environment, create the schema and `coreban_role`. Neon refuses weak
passwords, so generate one as `bootstrap.sql` runs:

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

---

## Notes: Kanban + Reminder tool

Kanban: pushed via ntfy server
Reminders: pushed via ntfy server and Web Push

# Reminder tool for various topics (for spaced repetition)

## Topics

- `ps` tool with `awk` practice

```bash
ps -eo pid,ppid,stat,cmd | awk '$4 == "sleep" {print $2}' | xargs -I {} kill -9 {}
ps aux --sort=%mem | tail -n 6
```

- CKA exam questions (see DumbITGuy playlist, killerkoda, etc.)

- daily quests as todos (workout, programming)
- anime/manga/manhwa/manhua updates
- tech/dev daily news
- backlog clearing/old reads to revisit
- "Core reminds me to..." (philosophical, grounded mental)
- self learn, have strong fundamentals (language-agnostic)
- job hop for growth potential
- the work you do needs to be broadly communicated for visibility in order to be considered for high ratings and compensation increases.
- programming is just moving data around and managing state.
- academic/organization work
- job application/openings (opt, since i have linkedin, etc.)
