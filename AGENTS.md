# coreban

Kanban, the Feed, pages, reminders, attachments, the page vault and the journal. It is a service of [coregateway](https://github.com/ejsadiarin/coregateway), usually checked out inside it as `services/coreban`.

**Read coregateway's [`AGENTS.md`](https://github.com/ejsadiarin/coregateway/blob/main/AGENTS.md) first** (`../../AGENTS.md` from that checkout). Its rules hold here too: how to work with the owner, where knowledge is written down, documentation in the same push, deploying, and who runs migrations. This file has only what is different or specific here.

## In this repository

- **Checks:** `make test-unit` (no Docker), `make test` (with Docker). After editing SQL in `internal/db/queries` or a migration, run `make sqlc` and commit what it generates.
- **The vault and the journal are the owner's real files.** Before touching that code, read "Homelab vault" in coregateway's `AGENTS.md`. Test against made-up entries only, and never print a journal file's name or `coreban-journal`'s log.
- **One image, three deployments:** the API, `coreban-journal` and `coreban-vault-worker` always run the same version.
- **Migrations:** `make migrate-create name=<name>` makes one in `internal/db/migrations`. Keep it backward compatible. `make migrate-up` works on the database in `.env`. **In production only the owner runs them**, on `orion`: `cd ../.. && make prod-migrate-up S=coreban`.
- **Shipping:** commit and push to `main` here, which builds the image. Then move coregateway's submodule to that commit, push that, and run `cd ../.. && make deploy S=coreban WHY="<why>"`. With a migration, wait for the owner first.
- **Public repository:** no secrets, and nothing personal about the owner.

## Agent skills

### Issue tracker

Issues live as GitHub issues in `ejsadiarin/coreban`; use the `gh` CLI. See `docs/agents/issue-tracker.md`, and `docs/agents/triage-labels.md` for the five triage labels.

### Domain docs

Single-context: `CONTEXT.md` + `docs/adr/` at the repo root. Contracts the gateway owns (internal token claims, proxy paths, key scopes) are referenced, not redefined here. See `docs/agents/domain.md`.
