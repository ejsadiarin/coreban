# coreban

A personal kanban and reminder service behind coregateway: users organise work on boards and get nudged about it through push notifications.

## Language

### Ownership

**Owner**:
The user a board, reminder, or notification target belongs to, known to coreban only as the identity the gateway asserts. coreban keeps no other user data: the owner's timezone, which schedules and dues are read in, is the gateway's too (the internal token's `tz` claim, coregateway ADR-0005). coreban remembers only the zone it last saw on a token, for work done without one (the reminder dispatcher) and for tokens that don't carry `tz`.
_Avoid_: account, member, principal

### Kanban

**Board**:
An owner's named, ongoing body of work with its own columns and labels, private to that owner. Run either continuously or week by week (its cadence).
_Avoid_: project, workspace, list

**Default board**:
The one board an owner marks to be picked first when they add a card from outside any board, such as from the Feed. At most one; none until chosen.
_Avoid_: main board, primary board, favourite

**Cadence**:
How a board's work is time-boxed: *continuous*, one kanban of all its cards (the default), or *weekly*, cards planned into weeks with the rest in the backlog.
_Avoid_: mode, methodology, template

**Week**:
On a weekly board, one Monday-to-Sunday span in the owner's timezone, named by its Monday. A card planned into it shows on that week's kanban, under the board's own columns.
_Avoid_: sprint, iteration, cycle

**Backlog**:
A weekly board's cards that are not planned into any week.
_Avoid_: inbox, icebox, unplanned list

**Plan**:
To put a card into a week: the current week or a future one, never a past one. A card remembers every week it was planned into, except one it left before that week ended: a change of plan, not a slip. A plan sent late from the Outbox for a week that has since ended lands in the current week.
_Avoid_: schedule, assign, commit

**Carry-over**:
What happens to a card still not completed or archived when its week ends: it moves into the next week by itself and counts as slipped in the week it left. A card completed or archived in its week stays there; reopened or restored after that week ended, it comes into the current week without slipping. Weeks a board spends continuous are never slips: a card left unfinished in a week that ended while its board was continuous slips out of that week only, and comes into the current week when the board is weekly again.
_Avoid_: rollover, spillover, move

**Week goal**:
An optional line of what a board's week is for, set at its start.
_Avoid_: sprint goal, objective

**This week**:
The current week of every one of an owner's weekly boards, read together: each board's cards planned into it, under that board's own columns, with its week goal.
_Avoid_: dashboard, sprint view, agenda

**Week review**:
A week of one board as it stands: its goal, the cards completed, slipped or archived in it, and the owner's optional retro note. A week not yet ended also has the cards it still holds unfinished (remaining), so its review reads as it stands so far.
_Avoid_: retrospective, report, summary

**Status**:
Where a card stands in its lifecycle: one of a fixed set, Todo, In progress, or Done, shared by every board.
_Avoid_: state, stage, column

**Column**:
An ordered stage on one board that belongs to exactly one status; each board defines and orders its own. A card's column determines its status.
_Avoid_: lane, stage, list

**Card**:
A single piece of work on a board, sitting in exactly one column. It can move to another of the owner's boards, its subtasks with it: each lands in a column of its status, keeps the labels the new board has by name, and on a weekly board goes into the current week (coreban#74).
_Avoid_: task, todo, item, ticket, issue

**Subtask**:
A card that is one part of another card on the same board, its **parent**: a card in its own right, with its own column, due, labels, reminders and week, that its parent lists with where it stands. Subtasks nest: a subtask can have subtasks of its own, at any depth, but a card never sits under itself or one of its own subtasks (coreban#73). A new subtask on a weekly board goes into its parent's week. Archiving the parent leaves its subtasks as they are; deleting it makes them plain cards (coreban#72).
_Avoid_: child, sub-card, checklist item, sub-issue

**Blocked by**:
A card is blocked by another card on its board when it waits for it to be done; the other **blocks** it. Links go one way and never form a circle, and a card can have several each way. A blocker that is Done or archived is out of the way, and the link stays as a record. It is separate from subtasks, and it only informs: a blocked card can still be moved (coreban#77).
_Avoid_: dependency (except as the name for both kinds together), prerequisite, depends on

**Due**:
When a card is expected to be finished: a calendar date, or a date and time, optionally with a **start**, an earlier day the card runs from, making it a span. A card has no due, a due, or a start and a due; never a start alone. Independent of any reminder on the card.
_Avoid_: deadline, due date, end

**Label**:
A named tag defined on one board and applied to that board's cards, with a colour picked (a theme swatch or a named hue) or left automatic.
_Avoid_: tag, category

**Template**:
A named starting point for new cards on one board: a title and description to prefill and that board's labels to apply. Picked on purpose in New card, never by applying a label; it is not a card, and a card keeps no link to the template it came from.
_Avoid_: preset, blueprint, card type

**Archived**:
A card hidden from its board but kept; its reminders never fire. A note collapsed in its feed but kept, its last content still viewable. Distinct from deleted, which is permanent.
_Avoid_: hidden, closed, soft-deleted

**Completed**:
A card whose status is Done.
_Avoid_: done flag, closed, resolved, finished

### Reminders

**Reminder**:
A message the owner wants pushed to them on a schedule, optionally attached to a card.
_Avoid_: notification, alert, nudge, alarm

**Schedule**:
When a reminder fires: once at a moment, or recurring.
_Avoid_: trigger, cron, timer

**Occurrence**:
One moment a reminder's schedule fires: a once reminder has one, a recurring reminder has one per matching day. Only the next is stored (`next_fire_at`) and the last sent (`last_delivery`); the rest are worked out from the schedule.
_Avoid_: instance, event, firing

**Snooze**:
Putting a reminder off from its notification: a new one-off reminder of the same message, on the same card, ten minutes on. The reminder snoozed, recurring or not, keeps its own schedule.
_Avoid_: delay, postpone, remind later

**Notification target**:
Where an owner's reminders are delivered: their own ntfy topic, and each device (browser) they turned Web Push on for, where a reminder shows as a CORE notification. Every reminder goes to all of them; one taken by any target counts as sent (ADR-0002).
_Avoid_: channel, subscription, topic

**Alert level**:
How hard reminders, or the daily quest messages, get their owner's attention: Silent, Normal, High or Emergency (the default). Silent is kept as a message and never pushed. coreban names the level (ntfy's priority, Web Push's urgency); the phone decides what it sounds and feels like. One sent late is at most Normal.
_Avoid_: priority, severity, importance

**Quiet hours**:
A daily window, in the owner's timezone, in which High and Emergency arrive as Normal. Off until the owner turns it on. Nothing is delayed, dropped or silenced.
_Avoid_: do not disturb, mute, snooze

### Quests

**Quest**:
Something its owner means to do on set weekdays, in one area of life (Body, Voice, Mind or Craft): done or not, or counted up to an amount. Its days count from the date it was made.
_Avoid_: habit, task, routine, goal

**Quest day**:
One date a quest was scheduled on, with how far its owner got and the amount it asked for then. Cleared once the progress reaches that amount. A change to the quest never changes a past one.
_Avoid_: check-in, entry, log

**Streak**:
How many scheduled days in a row a quest was cleared. Days it isn't scheduled on don't break it, and neither does today until it is over.
_Avoid_: chain, run, combo

### Messages

**Message**:
Something Core told its owner, kept for 90 days: the day's quests arriving, quests still open in the evening, all of the day's quests cleared, a reminder that fired, or a nudge about their money. Read on one device is read on all. Being kept doesn't depend on being pushed.
_Avoid_: notification (that is the push), alert, event

### Calendars

**Calendar feed**:
An external calendar the owner reads into Core by its iCal address, such as a Google calendar's secret address; any number, from any accounts, each with a name and colour and shown or hidden. The address is a secret: anyone holding it can read that calendar, so coreban never logs it and names it only by its host (and a Google calendar's id). It is sent back only when the owner asks to see it, and in an export the gateway encrypts. Fetched every 15 minutes, and at once when added, given a new address, or synced by hand; a failed fetch keeps the last good events and says why. Only public addresses are fetched, never the homelab's own network. Read-only: nothing is written back (coreban#59).
_Avoid_: subscription, sync, integration, linked calendar

**Calendar event**:
One occurrence read from a calendar feed: timed, or all-day over whole dates. It keeps its title, place and description, and the link to join it online when it has one: Google's conference link, its URL, or a meeting link found in its place or description (coreban#63). A repeating event is expanded into its occurrences, from a year back to two years ahead. Not a card or reminder, and it never sends a notification.
_Avoid_: appointment, meeting, entry

### Capture

**Note**:
An item in the owner's feed: either free text they posted (a thought, a todo, a link), or a window onto one linked record. It has no done state.
_Avoid_: message, post, entry, chat item

**Reply**:
A note that answers one earlier note of the owner's, the way a chat message answers another, and shows that note as a quote. The quote shows the earlier note as it is now: edited text, or its linked record's current state. An archived note is still quoted; a permanently deleted one leaves the reply quoting nothing. A reply is a note in its own right, in its own place in the Feed, and every kind of note can be replied to.
_Avoid_: thread, comment, quote

**Pinned**:
A note the owner marked to keep close at hand. It stays in its place in the Feed. The web lists pinned notes beside the Feed and can narrow the Feed to them. Any kind of note can be pinned. An archived note stays pinned, but leaves the pinned view with the rest of the Feed (ADR-0006). Pinning applies by edit time like any note edit.
_Avoid_: starred, favourite, bookmarked, saved

**Page**:
A note the owner made into a page, to read and edit on its own screen; by default a note is not one. It stays in its place in the Feed, which shows its first line as a title with a way to open it. Only a note with text of its own can be a page: not one showing a linked record, nor a photo or video with no caption. A page holds up to 100,000 characters, where a note holds 4,000 (an admin's 12,000), so a page too long for a note stays a page. The web lists every page on a page of its own. Making a note a page applies by edit time like any note edit.
_Avoid_: document, article, doc, post

**Properties**:
What the owner notes about a page beside its text: its date, its tags and any other key, as front matter. Never part of the text. A page without any is dated when it was posted; a new date moves it in the Feed.
_Avoid_: metadata, attributes

**Page vault**:
A folder of Markdown files on the homelab's disk where one admin's pages are kept both ways (ADR-0009): each live page as a file, its attachments beside it, and each file changed, added, moved or deleted there changing its page. Only one account holds the vault at a time, and the setting is kept on the server. The `coreban-vault-worker` keeps it; a deleted file archives its page rather than deleting it, and the vault's `archive/` folder holds archived pages, both ways.
_Avoid_: export, backup, sync folder

**Journal**:
An admin's Obsidian journal, shown in Pages (ADR-0011): a folder of Markdown files on the homelab's disk, one per entry, named `YYYYMMDD Title.md`, with its images in the vault's assets folder. coreban reads and writes the files in place; nothing is synced or copied. An entry's name is its identity; its title is the name after the day. Only one admin holds the journal at a time, and nobody else can read it.
_Avoid_: diary, journal page, page vault

**Conflict copy**:
A note holding an edit of another note's text that clashed with a second edit made from the same text, on the same lines, and didn't become the text (ADR-0010). Edits of different lines merge instead. A copy of a page is a page, titled as a conflict copy. The web shows a copy on the note it came from; archiving the copy is how it is dealt with. A Syncthing conflict file of a page in the page vault becomes one too.
_Avoid_: duplicate, fork, version

**Linked record**:
The one reminder, card, expense, or income a note shows. The note keeps no content of its own: it shows the record as it is now, and editing the note edits the record.
_Avoid_: reference, embed

**Attachment**:
An image, video or file (a PDF, Word, Excel or similar document) posted with a plain note and kept with it; a file keeps the name it was picked as: up to ten per note, fixed once posted, and gone only when the note is permanently deleted. An admin's page is the exception: it takes more after it is posted, as many as it needs, such as an image saved in the page vault, which keeps the name it had there (ADR-0009). Unlike a linked record, the note owns it.
_Avoid_: media, file, upload, linked record

**Link preview**:
What a YouTube or Reddit link in a note's text is about, shown under the note: a video's thumbnail and title, read by the web straight from YouTube, or a Reddit post's title, subreddit and author, which coreban reads from Reddit's oEmbed when asked (a browser can't). Nothing is kept on the server; the device keeps what it was shown, and a preview it can't read shows as words.
_Avoid_: unfurl, embed, link card

**Saved link**:
A page made from a link: the post or article it leads to, as text with its images kept as the page's own attachments, under a line saying who wrote it, where and when. A copy taken once, never updated from the original; from then on it is a page like any other. A site that doesn't let coreban read it gives the title at most, and the owner pastes the text.
_Avoid_: bookmark, clip, import, archive

**Budget record**:
An expense or income in corefinance that a note links. coreban keeps only its id; the web reads it from corefinance. Every budget record has a note: the web's sync creates the ones the Feed didn't (ADR-0005). A synced note goes when its record does; a note posted from the Feed keeps what it last showed as its snapshot.
_Avoid_: transaction, entry, finance item

**Timed record**:
A budget record with its own time of day (corefinance's occurred_at). Its note sits exactly at that time and follows it when the time changes; an untimed record's note moves only when its date does (ADR-0005 amendment).
_Avoid_: timestamped record, scheduled record

**Feed**:
An owner's notes in order of when they were posted (or, for a budget record's note, the record's date), newest last, like a chat with themselves. Every budget record has a note in it (ADR-0005).
_Avoid_: chat, inbox, timeline, stream

### Offline writes

**Edit time**:
When a field of a note, board, column, card, label, reminder, quest or quest day was last changed, by the device that changed it, capped at coreban's clock. A write applies only to the fields where it is newer, so the latest edit of each field wins; a permanent delete wins over any edit (ADR-0007). Creates may carry the web's own id, and a note when it was written, so the web's Outbox queue can resend safely (coregateway ADR-0009).
_Avoid_: updated at, version, revision

### Export

**Kanban part**:
The owner's coreban data as one part of a coregateway export: boards with their cadence, columns, labels and cards (each card's plan and the weeks it was in and slipped out of), and their week goals and retro notes; reminders with how far they have got, quests with their days, and Feed notes with their attachments' details; and, only in an export the gateway encrypts, calendar feeds with their secret addresses. The files travel beside the part, not in it: a full export fetches each from `GET /export/media/{id}`, and an import may send them after the part as multipart, under the ids in the file, streamed straight into storage as they arrive. An imported attachment keeps the file already in storage, or uploads the one sent, within the owner's quota; one with neither is left out. Importing it keeps every id, or, for another account's file, gives every row an id derived for the owner the same way corefinance does, so links between notes, cards, reminders and budget records survive; what the owner already has is skipped, an imported reminder never sends for a time already past, and an imported card planned into a week already ended carries over as it would have. A snapshot in it names no account: the owner's id is left out, and a copy derives the row ids it holds.
_Avoid_: backup, dump, board export
