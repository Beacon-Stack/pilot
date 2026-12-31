# Pilot: notes for Claude Code

Human contributors: see `.github/CONTRIBUTING.md`. This file is the short
version of the same rules, plus the two areas where a careless change has
caused real bugs.

## Working here

- Work on a branch and merge through a pull request. Never commit to `main`.
- `gh` commands target `Beacon-Stack/pilot`.
- `make check` before pushing: lint, dead-code checks, type-check and
  frontend tests. `make test` runs the Go tests.
- One logical change per commit. Comments say what the code does and why,
  not how it got that way; history belongs in the commit message.
- `web/ui/src/shared/` is a copy of the `web-shared` repo. Change it
  there, not here.
- SQL lives in `internal/db/queries/sqlite/`; run `make generate` after
  changing it. Don't edit `internal/db/generated/`.
- The Docker image builds with the Go version in `docker/Dockerfile`.
  After `go get`, check the `go` line in `go.mod` didn't move past it.

## Release ranking and stalled downloads

Search results are ranked by quality, then revision, then seed count in
log buckets (so inflated seed counts can't win), then age. Releases
below an indexer's minimum seeders are tagged, not dropped. A grab that
never finds peers is blocklisted by the stall watcher and searched
again, up to three times per episode per day.

The tests in `internal/core/indexer`, `internal/core/stallwatcher` and
`internal/core/blocklist` pin this behaviour. If one fails, fix the
code, not the test. The shape of Haul's `/api/v1/stalls` response is
shared with Haul (`plugins/downloaders/haul/haul.go`); change both sides
together.

## Authentication

Requests are authenticated in one place: the shared `pkg/auth` in the
Pulse module, mounted in `internal/api/router.go`. Change the rules
there, for all four apps. By default the local network gets in without a
login and everyone else is refused; a login can be required from outside
or from everyone.

- `Sec-Fetch-Site` is a cross-site check, never a credential.
- New routes go on `protected` in `internal/api/router.go` (the huma API
  is mounted on it). The only open routes are `/health`, the three
  `/api/v1/auth/*` routes and the static UI.
- Add any new protected surface (binary endpoint, hook, stream) to
  `protectedEndpoints` in `internal/api/router_auth_test.go`.

## Metrics

`GET /metrics` serves Pilot's figures for Prometheus, behind the same
access rules as the API. The shared ones (`beacon_*`, `go_*`,
`process_*`) come from `pkg/metrics` in the Pulse module; Pilot's own are
named `pilot_*`.

- Figures counted from the database or read from a service at scrape time
  live in `internal/appmetrics`.
- Counters that go up as things happen live beside the code that does
  them, in that package's `metrics.go`, and are switched on by its
  `Instrument` method. Without `Instrument` the package works uncounted.
- A scheduled job calls `scheduler.Fail(ctx)` where it logs that its run
  failed; otherwise the run counts as good.
- A count of rows that can be deleted or pruned is a gauge, not a counter.
- The database has one connection: finish one query before starting the
  next, or the scrape hangs.
- Label values come from a small fixed set. Never use a title, path,
  release name, query, user or URL. Label by id where there are only a few
  (indexers, libraries, download clients), and name them in one `_info`
  metric. No secrets or addresses anywhere.

## Logging

The logger is `log/slog` through `pkg/log` in the Pulse module
(`beaconlog`). Every line is scrubbed on its way out by
`internal/redact`; that is a net, not a reason to log a secret.

- **ERROR**: a person has to do something. A folder that can't be read or
  written, an import that failed for good, refused credentials, a database
  error, a panic.
- **WARN**: something failed and Pilot carries on or tries again.
- **INFO**: the story. One line per thing that happened, verb, object and
  outcome: a change made through the API, a search and its result, a grab,
  a download, an import, an upgrade, a delete. Never in a per-item loop.
- **DEBUG**: why. Each release turned down and the reason, each file an
  import looked at, each outbound call, each quiet poll and task run.

Rules:

- Use the `...Context` forms and pass the ctx on. The ids travel on it:
  `beaconlog.With(ctx, ...)` adds fields, `grablog.With(ctx, grab)` adds a
  grab's, `beaconlog.Detach(ctx)` keeps them for work that outlives the
  request. All lines of one grab share `grab_id` from the moment its
  history row exists; in RSS that is just after the download client has it.
- Fields: `component`, `request_id`, `caller` (`api_key`, `session` or
  `local`), `task`, `run_id`, `search` (why it ran), `grab_id`,
  `series_id`, `episode_id` or `season`, `indexer`, `client`,
  `duration_ms`, `error`. `service`, `level`, `msg` and `time` belong to
  the log viewer.
- `component` is set in `cmd/pilot/main.go`: `app`, `api`, `activity`,
  `backup`, `blocklist`, `downloader`, `events`, `health`, `importer`,
  `importlist`, `indexer`, `library`, `mediaserver`, `metadata`,
  `notifications`, `pulse`, `queue`, `recyclebin`, `removal`,
  `scheduler`, `search`, `show`, `sonarrimport`, `stallwatcher`, `stats`,
  `subtitles`.
- Something polled goes through `internal/failing`: said when it starts
  failing and when it works again, DEBUG in between.
- A scheduled job calls `scheduler.Report(ctx, did, fields...)`; its
  "task finished" line is at INFO only when it did something or was slow.
- A handler that changes something calls `logChange` (`internal/api/v1`).
- HTTP clients use `httplog.Transport`, which logs host, status and time.
- Never in a log: keys, passwords, tokens, cookies, `Authorization`
  values, or an outbound URL with its path or query. Titles and file paths
  are fine. `TestLog_NoSecretsAtDebug` checks a whole grab for them.
