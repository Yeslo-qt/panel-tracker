# AGENTS.md

Windows-only Wails v2 desktop app (Go + PostgreSQL + Vite/Tailwind) for tracking engineering drawing panels. PostgreSQL is the single source of truth; files on disk follow it. UI strings and `README.md`/`docs/*.md` are Russian; Go code comments are English.

Read `docs/ARCHITECTURE.md` (state machine, outbox) and `docs/WORKFLOW.md` (send-to-client, drop folders) before touching core behavior.

## Commands

Run from the repo root (`main.go` embeds `frontend/dist`):

```powershell
docker compose -f deploy/docker-compose.yml up -d   # local PG on 127.0.0.1:5433 (throwaway creds: see compose file)
Copy-Item .env.example .env                          # .env is git-ignored
go run ./cmd/seed                                    # demo drawings in PT_ROOT folders
wails dev                                            # app + Vite HMR
wails build                                          # -> build\bin\panel-tracker.exe
```

- `wails dev` / `wails build` also generate `frontend/wailsjs/` (git-ignored). Frontend source imports `../wailsjs/go/app/App`; those files do not exist on a fresh clone, so `npm run build` alone fails until Wails has generated them.
- `go vet ./...` and `go build` fail with `pattern all:frontend/dist: no matching files found` until `frontend/dist` is non-empty (tracked `frontend/dist/.gitkeep` satisfies this).
- The Wails layer (`main.go`, `internal/app`) needs the platform webview (WebView2 on Windows). CI therefore vets/tests only the non-Wails packages on Linux — mirror that split off Windows.

Tests:

```powershell
go test ./internal/core/... ./internal/config/... ./internal/intake/... ./internal/mail/... ./internal/compare/... ./internal/hooks/... ./internal/watcher/...
go test ./internal/core -run TestMachineStrictRules     # single test
node --test frontend/tests/diffcore.test.mjs            # frontend (CI/root; or: cd frontend; npm test)
```

- `internal/storage/postgres` tests are skipped unless `PT_TEST_DATABASE_URL` is set. They TRUNCATE tables — use a throwaway DB (`paneltracker_test`), never the dev database.
- CI (`.github/workflows/ci.yml`) runs `go vet`, `go test -race -count=1`, the JS tests, then `wails build` on Windows. `go mod tidy` is part of CI, so keep `go.sum` and `frontend/package-lock.json` in sync.

## Architecture that matters

- `main.go` is the only composition root; all dependencies are constructed there. Do not wire services elsewhere.
- `internal/core` holds business rules and must stay stdlib-only (no pgx, no Wails imports). DB, filesystem, mail, Tekla access go through interfaces in `core/ports.go`.
- DB side effects are enforced by PostgreSQL triggers in `internal/storage/postgres/migrations`: `history`, `outbox` rows, `version` bump, `pg_notify('panel_events')`. Migration `0001` also seeds `status_effects` (status -> job kind), so "what happens on a status change" lives in SQL, not Go.
- Migrations are embedded (`//go:embed migrations/*.sql`) and applied automatically on `postgres.Open`. Add a new `NNNN_name.sql`; never edit an applied migration.
- Side effects (file moves, e-mail, webhook, intake adopt/trash) run as outbox `jobs` claimed with lease + `FOR UPDATE SKIP LOCKED`. To add one: enqueue an outbox row in the same transaction (SQL/service) and register a `Handler` for the `JobKind` in `internal/core/automation.go`. Handlers must be idempotent and call `CompleteJob`.
- Filesystem operations are async and reversible-by-policy (`PT_FS_FAILURE_POLICY`); e-mail is "send first, commit after" (`dispatch.send`). Do not perform either synchronously from a UI/IPC call.
- `internal/app` is the Wails IPC layer only: exported methods of `App` become JS-callable. `Runtime` is deliberately not bound. UI-facing state changes arrive via `panel:event` / `resync` from `LISTEN panel_events`.
- Two unrelated "compare" layers: `internal/compare` (Go: directory trees, path safety, size limits) and `frontend/src/diffcore.js` (pure text diff, no DOM, unit-tested).
- Secrets (`internal/secrets`): Windows Credential Manager via `wincred`, entries `PanelTracker/PT_*`. `main.go` resolves mail secrets with priority env/`.env` > store > empty and logs only name+source. Non-Windows builds use a stub (`ErrUnsupported`) so CI stays portable; Wails bindings expose only presence/origin, never values, and saved secrets apply after restart.
- Observability (`internal/logging`): one `slog` logger writes text/JSON to stderr and JSON to `<PT_ROOT>/logs/panel-tracker.log` with lumberjack rotation (`PT_LOG_LEVEL`, `PT_LOG_FORMAT`, `PT_LOG_MAX_MB`, `PT_LOG_BACKUPS`, `PT_LOG_MAX_AGE_DAYS`). A handler-level redactor strips passwords, tokens, keys and connection-string credentials; never pass a secret value to a log call. Use `panel_number`, `status_from`, `status_to`, `worker` and `op` attributes in new logs. The only log bindings are `OpenLogsFolder` and `GetRecentLogs` (fixed path, capped, redacted).
- `frontend/wailsjs/` and `frontend/dist/*` are generated; never hand-edit or commit them (except `dist/.gitkeep`).

## Frontend conventions

- Vanilla ES modules + Vite + Tailwind, no framework. Modules: `grid`, `overlay`, `compare`, `mail`, `dialogs`, `toast`, `status`, `settings`.
- `frontend/src/status.js` duplicates the status labels/colors from Go (`core/domain.go`). Adding a status touches: Go constants + folders (`core/domain.go`), the `panels.status` CHECK constraint and `status_effects` rows (new migration), and `frontend/src/status.js`.
- Tailwind classes must appear as full literal strings (the scanner does not see dynamically built names).
- Overlay composites red/green tinted bitmaps on a canvas (`frontend/src/overlay.js`); the default loader decodes only browser-supported raster/SVG. PDF needs an external decoder plugged in via `setDrawingLoader()`; DWG/DXF have no in-app decoder — they are opened externally.

## Repo-specific rules

- Never commit `.env`, `*.dwg`/`*.dxf`/`*.pdf`/`*.ifc`, executables, or personal paths. Run `node scripts/check-leaks.mjs` (add `--history` before publishing) before pushing: it scans exactly what git would publish, including secrets and drawing files.
- Config is `PT_*` env vars, optionally from `.env` in the working directory or next to the exe; real environment variables win. Defaults are documented in the `README.md` env table.
- The `panel/panel` credentials in `deploy/docker-compose.yml` and `.env.example` are for the local throwaway database only.
