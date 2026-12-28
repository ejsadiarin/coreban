# Reminders are sent at most once

The dispatcher claims an occurrence (advances the reminder past it and commits) before it sends, one occurrence per transaction. If coreban dies between the commit and the send, that occurrence is lost; it is never sent twice, whether the process restarts mid-dispatch or two dispatchers run at once (`FOR UPDATE SKIP LOCKED`). A send ntfy refuses (such as a 403) is recorded on the reminder and not retried. A send that may get through later (ntfy unreachable or answering 5xx/429 after three quick tries, as when coreban comes back from a reboot before ntfy does) is put back and retried every 30 seconds, so a missed one-off still arrives once, late. A recurring reminder's occurrence is not put back: like any occurrence it misses, it is skipped and the reminder carries on from its next one. Recurring reminders work out their next occurrence starting after their last send, so moving the owner to another timezone never repeats one.

We rejected send-then-record (at-least-once): a crash after the send re-sends on restart, and a phone buzzing twice for one reminder is what the spec rules out. ntfy offers no idempotency key to deduplicate on its side.

**Consequences**: the loss window is one occurrence, for the length of one HTTP call. Putting back a send that ntfy answered with a 5xx can, rarely, repeat one that ntfy did publish before failing; we accept that for not losing reminders across a homelab reboot. A failure is visible in the reminder list (`last_delivery.error`) rather than silent, and the owner re-arms it by rescheduling.

## Amendment (2026-12-07): several targets

An owner may have several notification targets: their ntfy topic and each device subscribed to Web Push (coreban#56). The occurrence is still claimed once, then sent to every target in turn. If any target took it, it counts as sent and is recorded without an error; a target that failed is logged and not retried, since putting the occurrence back would send it a second time to the ones that took it. Only when no target took it, and one may later (ntfy or a push service unreachable or answering 5xx/429), is a one-off put back as before. When every target refused, `last_delivery.error` names each one's reason.

We rejected tracking delivery per target (a row per occurrence and target, retrying only the ones that failed): it needs a table of pending sends for what is, on a homelab, a rare partial outage, and a reminder that already reached one of the owner's targets has done its job. A partial failure is not written to `last_delivery.error`: the web reads any error there as the reminder not sent.

## Amendment (2026-12-28): nothing is lost without saying so

Still at most once, but three gaps are closed (coregateway#273, #277, #283):

- **The claim says so.** The transaction that claims an occurrence also keeps its message and sets `last_delivery.error` to "it may not have been sent: Core stopped while sending it". Recording the send replaces it. A dispatcher that dies in between leaves it behind, so a lost reminder no longer reads as finished.
- **A recurring occurrence is put back too**, while it is less than an hour late, when no target could take it: none took it, so trying again can't repeat it. A one-off is tried for a day, then given up. Each failed try is recorded, so the list says why.
- **One owner's unreachable target holds nobody else up.** The rest of that owner's due reminders are put back without a try, and the dispatcher carries on with other owners'.

The dispatcher also looks at the database at least every 30 seconds, not every hour: a reminder saved through another pod that then dies is still on time. The hour was for a database billed by compute time (coregateway ADR-0007), which ended with its ADR-0010.
