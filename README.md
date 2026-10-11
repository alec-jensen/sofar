# sofar

A single-user, self-hosted budgeting app for one independent person. You spend last month's money: what you earned last month is what you plan with this month, and nothing becomes spendable until you decide where it goes.

Go backend, React installable PWA (offline first), Postgres. Bank data comes from SimpleFIN only. No households, no billing, no telemetry.

## How it behaves

- The plan for a month is the income of the month before it. Money that frees up lands in the pot ("uncategorized") until you allocate it.
- Everything is allowed and everything is recorded. The app warns and shows consequences; it never refuses because something is unwise. Only deleting data asks for confirmation.
- Every number is derived. Bank data is stored as it arrived, your decisions are an append-only event log, and the month's numbers come from one pure function you can replay. Every decision can be undone.
- Every transaction waits for you to review it. Suggestions are pre-selected; nothing confirms itself.

The full behaviour is in `docs/spec.md`; the technical structure is in `docs/architecture.md`.

## Install

Read `docs/self-hosting.md`. In short: Docker Compose, a domain, a TLS reverse proxy, and four secrets.

```sh
cp .env.example .env     # fill in the secrets (the file explains how to make each one)
docker compose up -d --build
```

Open your HTTPS address, create the owner login with the setup key, then connect your banks by pasting a SimpleFIN setup token in the app. No bank credential ever goes in `.env`.

## Develop

The owner develops on Windows with Git Bash and Docker Desktop. Go is at the repo root (`cmd/sofar`, `internal/*`); the web app is in `web/`.

```sh
go build ./... && go vet ./... && go test ./...
go test -tags integration ./... -count=1     # needs Postgres, or downloads an embedded one once
cd web && npm ci && npm test && npm run build
```

Run the API against a throwaway database and the dev server against it:

```sh
SOFAR_ENV=development SOFAR_ADDR=127.0.0.1:8081 go run ./cmd/sofar serve
cd web && SOFAR_DEV_API=http://127.0.0.1:8081 npm run dev
```

Set `SOFAR_TEST_DATABASE_URL` to use your own Postgres for the integration tests (each test creates and drops its own database). The ten-year performance check is `SOFAR_PERF=1 go test -tags integration ./internal/api -run TestA9_8`.

## Where things are

| | |
|---|---|
| `docs/spec.md` | the logic spec, the source of truth for behaviour |
| `docs/architecture.md` | modules, data model, jobs, API, tests |
| `docs/plan/` | the implementation plan and one file per milestone |
| `docs/progress.md` | what was built and what is left, newest last |
| `docs/config-defaults.md` | every default the spec left open, all changeable |
| `docs/spec-amendments.md` | the only way the spec's behaviour changes |
| `docs/review-guide.md` | what to look at and try, in order |
| `docs/self-hosting.md` | install, TLS, backup and restore, upgrade, rollback, recovery |
| `api/openapi.yaml` | the API contract; every response in the API tests is checked against it |
| `internal/budget` | all budget math, pure (no I/O) |

## Command line

```sh
sofar serve [--api=true] [--worker=true]
sofar migrate up|status
sofar recompute [--all | --from YYYY-MM]
sofar api GET /api/v1/glance        # with SOFAR_TOKEN or SOFAR_TOKEN_FILE
sofar demo                          # one simulated year, read-only, in a throwaway database
sofar vapid                         # a new pair of Web Push keys
```
