# Weeks are a time-box over one board; unfinished cards carry over

A board can run weekly (its cadence) instead of continuously. A week is not a board of its own. Cards still belong to the board and sit in its columns, so columns keep mapping onto a status (ADR-0001). Each card is either in the Backlog or planned into one week: the current week or a future one. A week's kanban is the board's own columns showing that week's cards. Weeks run Monday to Sunday in the owner's timezone and are named by their Monday, so no week is cut off at a month end.

When a week ends, every card in it that is still not completed and not archived moves into the next week by itself and counts as slipped in the week it left. A card remembers every week it was planned into (except one it left before that week ended, which was a change of plan, not a slip), and past weeks can't be planned into or out of, so each Week review stays an honest record without the owner doing anything.

We rejected two alternatives. One was a separate kanban per week (the snapshot model): it copies the columns every week and splits each card's history across boards. The other was a Jira-style ritual where weeks stay open until the owner closes them and decides where each unfinished card goes: in a personal tool, a ritual you have to remember leaves stale open weeks behind.

Carry-over runs whenever coreban next touches the owner's cards, before any read or write, not on a schedule. Only coreban changes cards, so nothing can happen to a card between its week ending and that moment, and the outcome is the same however late it runs (after downtime included). A write that reopens or restores a card left in an ended week brings it into the current week without slipping: it was finished when its week ended.

**Consequences**: switching a board to weekly plans its unfinished cards into the current week, so the board looks the same. Switching back to continuous keeps plans, goals and retro notes but hides them. Due stays independent of planning. Weekly nudges are ordinary recurring reminders, not a separate feature.
