---
name: replypen-cli
description: "Architecture & intent of the `rp` CLI — a scriptable Go client over ReplyPen's public JSON /api/v1. Read before changing code: adding or reshaping a command, the HTTP client, OAuth/token-store/config resolution, the scope contract, or the table/JSON render + output-spill layer. Command reference and usage live in README.md; AGENTS.md is the router."
---

# replypen-cli (`rp`) — architecture & intent

Command reference: **[README.md](README.md)** (inventory generated from Cobra + `docs/cli-help.txt`).
Code map + toolchain: **[AGENTS.md](AGENTS.md)**. This doc is the *why* and the recipes for changing code.

## Fat client, thin server

ReplyPen endpoints stay simple and return **raw, token-scoped rows**; `rp` may compute views on top
locally (digests, clustering, health roll-ups, diagnosis). Two constraints keep that honest:

- **`-o json` always reaches the raw rows** — our rendering is never the only way to the data.
- **No DB access, no CLI-invented endpoint or auth.** Data and writes both go through `/api/v1` +
  `/oauth/*`. (Hard rule; full scope guards in [AGENTS.md](AGENTS.md#scope-guards-push-back-if-asked-to-cross-them).)

Consequence for writes: the invariant is *not* a fixed list of write commands. A write command is just a
typed adapter over an existing `POST`/`PATCH`/`DELETE`, so the surface grows freely without changing the
architecture.

Nine offline roots (`status ask run project dev fleet admin auth self`), assembled with their help groups
in [`internal/cli/surface.go`](internal/cli/surface.go).

`rp admin project identity-failures <project>` reads the category-only failure ledger through
`GET /api/v1/admin/projects/{project}/identity-failures`. Requires an all-projects human global-admin
token. Project is positional; ambient `--project`/`--tenant` selectors are rejected. Live failures
by default, `--simulation` for rehearsals; 50 rows per page, `--cursor` continues, `-o json` preserves
the API response. No patient prose is returned.

## The ladder — index → one run → detail

Progressive disclosure over runs, one endpoint per rung, so an agent verifies against real runs before
authoring a skill:

| Rung | Command | Endpoint |
|---|---|---|
| conversations | `rp run sessions` | `GET /api/v1/sessions` (chat only: which conversations happened, with turn/feedback rollups) |
| feedback | `rp run feedback list` | `GET /api/v1/feedback` (rated/commented runs, windowed on rating time, not run creation) |
| index | `rp status` / `rp run list` | `GET /api/v1/runs` (`status` = fixed health-led page; `run list` = filterable) |
| one run | `rp run show <id>` | `GET /api/v1/runs/{id}` |
| detail | `rp run events <id>` | `GET /api/v1/runs/{id}/events` (NDJSON in `-o json`) |
| one turn, read | `rp run trace <id> --brief` | same `/trace`, minus the input context (prompt/grounding/tenant-settings) and the timeline |
| bundle | `rp run trace <id>` | `GET /api/v1/runs/{id}/trace` (JSONL in `-o json`) |
| decompose | `rp run debug <id>` | `/trace` → local jq-able JSONL + thin markdown index |

Phone calls, the review ladder (same developer endpoints as below): `rp run calls` (newest first: local time,
caller masked to its last 3 digits, length, caller turns, outcome; `--since 24h|7d|YYYY-MM-DD`, `--limit`, `--tenant`)
→ `rp run call <run|short id>` (the dialogue + outcome; `--steps` interleaves script calls; `-o json` = the raw run)
→ `rp run debug <run> --phone-lab`. Outcomes are digested client-side (`internal/digest/phone_call.go`) from the
brain phone scripts' own stdout JSON, keyed on the script verb (book/move/cancel/message/voicemail/waitlist) and a
done-status set; a preview (`confirm`), refusal or failed exit is never an outcome. The list fetches every listed
run's detail (6 in parallel); the detail route takes full ids only, so short ids resolve against the newest 100.
No audio: recordings stay at Twilio (`labs/phone/sip/pull_calls.py` in the host repo).

Phone-lab calls have a separate event store: `rp run list --phone-lab --project <project> --limit N`
reads `/api/v1/projects/{project}/phone-lab/runs` (`items`, newest first, default 20, max 100).
Only limit and tenant filtering apply; ordinary run filters are rejected. Requires project developer
access; tenant-pinned credentials are denied by the host. `rp run debug <id> --phone-lab --project <project>`
writes an anomaly-first index, transcript turns and complete timeline, original JSON, and event JSONL.
JSONL envelopes: `type=phone_run,run={header without events}`, then `type=event,index,event`.
Indices match the original event array even when timestamps are out of order. Unknown API fields survive;
model rounds carry only host-projected safe metadata. Configured model labels retain the lab exception;
routed provider, cost and token telemetry stay host-only. `internal/digest/phone_lab.go` owns heuristics;
transcript gaps are never audio-silence measurements.

`<id>` = full uuid or the 8-hex short id surfaces print (`96745381`, `#96745381`): the CLI strips `#`
(`normalizeRunID`), the host resolves the prefix in scope (404 none, 409 `AMBIGUOUS_RUN` + candidates never guessed).

`rp run sessions` sits ABOVE the index for chat: a conversation is N runs sharing one session id, so its
row hands you the id for `rp run thread <session_id> --transcript` (READ the conversation: every turn in
order, form answers folded under the turn they answer) and from there `rp run trace <run_id> --brief`
(one turn's bodies, without the prompt/grounding bulk). The two `--` flags exist because the default
views are DEBUGGING views: reading a conversation through them costs ~25× the bytes of its content.
`--raw-output` / `rp run debug` stay the forensic rung.

`rp run inspect <any pasted link>` is the entry for links: run and share links are credentials
(`internal/cli/share.go`), a dashboard chat (`…/chat?thread=<id>`) is read with the reader's login, scoped to
the link's project and tenant and only when the link's host is the login's (`internal/cli/inspect_chat.go`).

`rp run sessions search` pages the same index and narrows authorized rows locally by exact principal
kind + ID, session-created UTC window, and optional case-insensitive prose. Omitting `days` on the
index means all history; search stops at its lower creation bound, 20 pages of 100 rows, or its result
limit. `coverage.complete` and `next_before` distinguish exhausted results from a resumable scan.
Preview hits avoid body reads; remaining candidates use the existing project/tenant session transcript
endpoint, not per-run traces. Messages lack turn timestamps: creation windows do not imply turn windows.
Cards and attachment bodies are outside prose search. JSON retains original matching session rows and
adds matches/coverage; transcript read failures abort rather than inventing a clean empty result.
Implementation: `internal/cli/session_search.go`, `internal/digest/session_search.go`,
`internal/client/sessions.go`, `internal/render/session_search.go`.

`rp run attachments <session|run> | --resource kind:id` lists/downloads the session's files
([attachments.go](internal/cli/attachments.go); wire types isolated in `internal/client/attachments_types.go`):
streamed to a temp file, sha256-checked against list + `X-Content-SHA256`, renamed 0600; images default to
the as-uploaded original; expired files never fail the batch silently (non-zero exit). The transcript's
Files section reuses the same list call, best effort. Not to be confused with
`rp run session <share-link>`, the account-less dump below.

`run list` filters are **server-side** so cursor pagination stays correct — never re-implement one
client-side. Two lanes that must stay distinct: `--learning` (training signal, held-out threads excluded)
vs `--reviewed` (human audit, held-out threads included). Merging them leaks eval data into training.
`--from/--subject/--since/--until` match the channel thread's envelope (the forwarded-email entry point);
a triage-skipped mail has no run, so `rp run thread <address>` is the fallback (server resolves the
address to threads).

Fan-out commands (`rp fleet runs|patterns|health`, `rp fleet actions`, `rp run thread`,
`rp dev learning evidence`, `rp project knowledge content …`) call several raw endpoints and compute the
view in `internal/render`; the raw rows stay reachable through `-o json`.

## Scope model (fail-closed)

Four independent levers, resolved before any request; the contract is
[`internal/cli/scope.go`](internal/cli/scope.go), which stamps every executable node with the selectors it
accepts. **A new command rejects every selector until it is listed in `commandScope`** — this is the
security default, don't work around it by reading flags directly.

- **`--profile`** picks *which stored token* to use. Project/principal scope was baked in at consent time.
- **`--project`** is a *server-side* scope (`?project=`), not a token selector: it lets an all-projects
  token act on one project. A pinned token rejects a conflicting value rather than silently ignoring it,
  and a non-empty scope is validated against `GET /api/v1/projects` first (`env.validateProjectScope`).
- **`--tenant`** overrides the login tenant where an endpoint accepts it. Tenant-record commands take the
  slug **positionally** — never from ambient brain/login context.
- **`--scope project|tenant`** forces request *routing*, not authorization. Routing a tenant-pinned token
  at a project route still 403s server-side.

`--all` is the fat-client fan-out (`fanOutProjects` + `run{Fleet,Patterns,Health}All`): list projects, call
the per-project endpoint once each, merge. Against a scoped token it errors instead of quietly running one
project. Exception: `project token ls --all` reads one box-admin endpoint (`GET /api/v1/admin/tokens`) because
it needs the owner email, which per-project rows don't carry.

## Four thin layers, no logic

A command is `parse flags → client call(s) → render`. The split exists so each concern has exactly one
home and nothing leaks sideways — see [AGENTS.md](AGENTS.md#code-map-detail-in-skillmd) for the per-package
map. The rules that make the layering real:

- `internal/client` is the **one** HTTP wrapper — every request goes through the single send loop in
  `transport.go` (buffered `do`/`fetch` or streamed `openStream`, one credential source per call).
  Wire-contract field names must match the server verbatim (`<endpoint>_types.go` per endpoint family,
  shared primitives in `types.go`).
  The client is OAuth-oblivious — it takes a `TokenSource`, all refresh policy lives in
  `internal/cli/tokensource.go`. Wire decoding only: client-side analysis over those raw rows
  (triage ordering, drift/attention counts, selector heuristics) lives in `internal/digest`.
- Every endpoint method returns `(typed, json.RawMessage, error)` — the typed view AND the verbatim
  body from **one** request. A command fetches once and picks the shape by output mode
  (`if jsonMode { renderJSON(label, raw) } else { render.X(out, typed) }`); it never re-requests the
  same endpoint to get the other shape, and it never builds a path/verb/body of its own. Endpoints with
  no typed view (triage rules, dream evidence, the action-draft plane) still get a **named** method that
  returns raw, so the path stays in `internal/client`.
- `internal/render` holds no transport and no auth; renderers are pure functions of server rows, which is
  what makes them golden-testable. Every renderer is `func X(w io.Writer, typed …)` — no `*env`, no
  host lookups (PATH, `runtime.GOOS`, `time.Now`). When a view needs CLI-private state, `internal/cli`
  maps it onto a small exported render view struct (`render.DoctorReport`, `render.UpdateStatus`,
  `render.SettingsSchema`, `render.EnvDrift`, `render.HarvestDiagnostics`, `render.KB*View`) rather than
  the renderer reaching back into cli.
- Business logic never lives in `internal/cli` command bodies beyond flag validation + orchestration.

### Output: pipe-first, TTY-aware

`render.IsJSON` — `-o json`/`-o table` wins, else **JSON unless stdout is a terminal**, so
`rp … | jq` always works. The `-o json` contract has three rules:

- **(a) Passthrough commands** print the verbatim server body. A client-side row filter (a flag, or a
  documented default like `rp project token ls`'s active-only) may drop ROWS, never invent or drop fields
  (`replaceListItems`, [`token_ls.go`](internal/cli/token_ls.go)).
- **(b) Computed reports** (`project chat doctor`, `dev action doctor`, `project knowledge content
  search`, `dev console paths`, `dev brain publish`, `dev mirror publish`, an explicitly passed fleet
  `--format` digest — `rawRowsJSON`,
  [`observability.go`](internal/cli/observability.go)) own a documented CLI shape. When the report derives
  from server bodies it does not carry verbatim, `-o json` adds a top-level `raw` object
  `{"<source>": <verbatim body>}` — the `json.RawMessage` the client returned, never re-marshalled typed
  structs. Report keys stay where they are (no wrapper). A report over the CLI's OWN sandbox script
  output (console paths, KB search) needs no `raw`; the doctors' `--bundle` escalation artifact omits it.
- **(c) CLI annotations never go inside a server body**: they go to stderr and to spill-manifest
  `hints` (the truncated `bash run` download command, `renderJSONHinted`,
  [`console_download.go`](internal/cli/console_download.go)).

Console query output is its own streamed shape: normalized `columns` + positional `rows` as
`json|ndjson|csv|tsv`, with a terminal row-count frame so a cut-off stream fails instead of installing a
partial file.

Large payloads spill to `.replypen/output/` with a preview/manifest on stdout
([`internal/outputspill`](internal/outputspill/outputspill.go), wired in
[`outputspill.go`](internal/cli/outputspill.go)). Contract + knobs:
[docs/specs/progressive-output-disclosure.md](docs/specs/progressive-output-disclosure.md).

### Auth (OAuth only)

No API key, no access-token env var. [`auth.go`](internal/cli/auth.go) drives `internal/oauth` against the
static first-party client `rcocl_cli`: PKCE loopback by default, `--device` for headless/SSH. **Scope is
chosen on the browser consent screen, not by CLI flags.** The authorize URL is printed *before* the OS
opener runs and opener failure is non-fatal, so an agent can hand the URL to a human.

Tokens: `~/.config/replypen/tokens.json`, 0600, per profile ([`internal/token`](internal/token/store.go)).
A pre-rename `~/.config/rootcause` is moved there once and left as a symlink, never copied (two copies
would let old `rc` and new `rp` spend the same single-use refresh token) — [`migrate.go`](internal/token/migrate.go).
Its stored `base_url` is diagnostic metadata only and never overrides transport.
`liveSource` refreshes pre-emptively and once on a 401, persists the rotated pair, and turns a dead
refresh into a "run `rp auth login`" prompt. Check → refresh → persist runs inside `token.Update` (a
per-profile cross-process lock; only the file write takes the store lock), so parallel processes on one
profile spend the single-use refresh token once while other profiles refresh in parallel. The store lookup is the ONE seam `newClient` allows: tests
swap `env.tokenSource` (a `tokenSourceFactory`) for a `client.StaticToken` source, and everything after it
— machine-token check, tenant→project resolution, scope header, project validation, selector enforcement —
runs in the same order as in production.

**Headless machine token:** a committed brain marker may *name* (never contain) a secret env var via
`machine_token_env`. `rp` seeds that profile, then requires `/whoami` to match the marker project before
any command endpoint, and refuses to send the token to a non-production base URL
([`machine_token_env.go`](internal/cli/machine_token_env.go)). A cached machine credential whose
provenance no longer holds (marker dropped the declaration, or the variable is unset) is ignored, not
an error: locally the ladder falls through to the human login. Under `CLAUDE_CODE_REMOTE=true` a
declared-but-missing variable fails rather than falling back to a broader `default` token.

A marker may declare extra `[[also]]` bindings (project + its own `machine_token_env`), because tokens are
one-project-only: `--project`/`RC_PROJECT` naming such a project makes `config.LoadFor` re-point the
profile, the machine-token variable and the pin check to that binding — same provenance rules, no
all-projects token. `Resolved.BindingKind` (`primary`/`also`) is what `rp auth status` discloses. Every
other `--project` value stays a pure server-side scope.

### The share-token path (no profile, no token source)

A pasted run link (`/runs/<id>?t=…`) or chat share link (`/s/<token>`) is the ONE credential that does not
come from the token store. [`share.go`](internal/cli/share.go) parses the link, and `newShareClient`
builds a `client.New(origin, client.StaticToken(""))` — bypassing `newClient` entirely: no `config.Load`
requirement (it is best-effort, only to find a base URL when the id was passed bare), no token store, no
whoami/scope resolution. `config.Load` failing, a `--profile` that doesn't exist, or an empty `HOME` must
all still open a link. `sendOnce` omits the `Authorization` header for an empty token, so the `t=` query
parameter is the whole credential. The link's own origin wins over the configured base URL — the token is
only valid on the host that minted it.

Endpoints live in [`internal/client/share.go`](internal/client/share.go) and return the SAME shapes as
their authenticated twins (`FullResponse`, `ThreadTrace` + a `share_url` per run row), which is why
`rp run debug`/`rp run thread` produce byte-identical output on both paths and `internal/debugdump` never
learns the difference. `rp run session` is the only share-only view: two fetches (`/s/{token}/transcript`
+ the shared session runs) into one flat markdown file — deliberately not a second progressive-disclosure
format, since per-run depth stays behind the `rp run debug` command each table row prints.

### Config precedence

[`internal/config/profiles.go`](internal/config/profiles.go) `Load(profile)` resolves a **profile name**
(token-store key), a **base URL**, and an optional tenant override — never a secret. `--project` is not an
input here; it is a server-side scope threaded on by the command layer.

- explicit `--profile` (or `RC_PROFILE`, its env default) → that profile, no brain binding (the escape hatch);
- inside a brain (`.replypen.toml`, or the legacy `.rootcause.toml`; both present must be identical) → the marker's project as profile — or an `[[also]]` binding's
  project when `--project`/`RC_PROJECT` names it (`LoadFor`); without a project profile, fall
  back to `default` and carry the marker project as `?project=` (`autoProject` in `root.go`);
- otherwise → `default` — and if that has no token, `notLoggedIn` says so and lists the stored profiles,
  because outside a brain the profile was chosen silently.

Base URL (the **server**; the profile then picks the identity on it, `ResolveBaseURL`): hidden operator flag
`--env prod|staging` > `RP_ENV` > `RC_ENV` (the replypen operator scripts' variable, so one `export` moves
both) > `REPLYPEN_BASE_URL` (legacy `ROOTCAUSE_BASE_URL`; custom/local hosts) > built-in production.
Two selectors that disagree are an error, never a pick. Rationale: no persisted "current env" (the kubectl
footgun) and no stale `base_url` in a marker or token record can silently redirect traffic; a non-prod
target prints one `env: …` stderr line (`noteEnv`), so no line means prod.

**Tokens are per server** ([`envsel.go`](internal/cli/envsel.go)): the store key is `config.StoreKey(base,
profile)`, bare for prod (existing entries and older binaries unchanged), `<host[:port]>/<profile>` elsewhere
(`staging.replypen.com/default`). `liveSource` refuses a token whose recorded issuer is another server
(`checkIssuer`) before any request, so a token can never be sent to, or refreshed at, a server it was not
minted by. A pre-namespace bare entry minted elsewhere (an old `local` profile) is never adopted: log in
there again (a race-free move was not worth its locking). The env table twin for operator scripts is the host repo's
`.agents/skills/support/scripts/boxes.py`; keep the two URLs in sync. `.replypen/local.toml` (else legacy `.rootcause/local.toml`) overlays `tenant` only. Every
local artifact write goes under `.replypen/` and seeds its `*` .gitignore ([`internal/localstate`](internal/localstate/localstate.go)):
brains only gitignore the legacy `/.rootcause/`.

## Invariants worth knowing before you touch these commands

- **`rp ask`** ([ask.go](internal/cli/ask.go)) is the one *run* trigger (`POST /api/v1/runs`): submit,
  poll, render — all run logic is server-side. Its legacy-body retry is allowed only when no run-control
  field, principal, or attachment would be dropped: a dropped principal is a silent **under-scope**, so
  that guard is security, not compatibility. Test-run intent:
  [docs/specs/brain-test-runs.md](docs/specs/brain-test-runs.md).
- **Explicit outbound drafts** carry an optional `outbound_email` (`to`, `cc`, `bcc`, `subject`) on run
  detail and trace headers. It is absent for an ordinary reply. `ask`, `run show`, `run trace`, and the
  debug index surface it; the JSONL header preserves the object for machine consumers.
- **Redacted run detail** — the server serves run detail only to project admins, and a non-admin read
  still returns `200` with `detail_redacted: true`. The failure mode is a *false clean bill of health*, so
  every surface that can receive one prints "withheld" instead of an empty section
  ([`internal/render/redaction.go`](internal/render/redaction.go), `render.Patterns`, the `run debug`
  index). Absent field = older server = full detail.
- **Phone-lab URLs** (`/projects/{p}/phone-lab/runs/{id}`) route through `run debug`'s
  `phone_lab.go` adapter, using normal OAuth and the URL project. The configured API origin must
  match before any I/O; a URL never redirects a bearer. Bare IDs require `--phone-lab` plus project
  scope. `client.PhoneLabRunWithRaw` preserves full JSON, including future fields; `debugdump.PhoneLabIndex`
  supplies a thin timeline/signals index. Both use the existing debug directory / `--out-dir` and
  spill-manifest contract. Transcript latency/gaps are not audio timing. Ordinary run/share traces
  remain on the JSONL path.
- **`rp run debug`** ([`internal/debugdump`](internal/debugdump/dump.go)) writes files and deliberately
  does **not** summarize into stdout; the agent reads the index, then drills the JSONL. Its JSONL shape
  (header line + `disp`-keyed events) is a contract shared with ReplyPen's Python renderer — jq recipes
  in the field depend on it. Header = server run object + CLI overlay (`runHeader` in jsonl.go): a new
  server field needs no CLI change; keys the overlay owns keep the CLI shape, host-only keys drop, and
  event-key collisions become `run_<key>`. Historical `/trace` snapshots are authoritative; current state
  appears only as drift annotations.
- **`rp dev brain`** ([brain.go](internal/cli/brain.go)) is project-scoped by design: tenant overlays use
  main, have no channels, and a tenant-scoped principal is denied, never redirected. `preflight` is
  promote's dry run over the same server-side canary — it exits non-zero on a refusing verdict, but the
  server enforces the check on `promote` too, so preflight is for *seeing* the answer early, never what
  makes promotion safe. `consumers` (not `checked`) is the authoritative channel-use count.
  A brain without a GitHub repository (`remote_mode: none`) moves commits as git bundles
  ([brain_bundle.go](internal/cli/brain_bundle.go)): `clone` (origin = a bundle file in `.git`, refreshed by
  `pull`; `--temp` = throwaway checkout under the user cache dir), `push [name]` → `dev/<name>`, `publish`
  without `--sha` = push → `sync {"ref"}` (server fast-forwards main, boot-checked) → optional `--channel`
  promote + verify → refresh the checkout. On 409 `BRAIN_NOT_FAST_FORWARD` publish fetches, rebases only
  when upstream and local changed paths are disjoint (max 3 lands), else a typed refusal with the checkout
  untouched. push/publish refuse a dirty tree unless `-m` commits it; `publish --rm` deletes only a
  checkout whose origin is its own `.git` bundle, after the landed sha is in the refreshed origin/main and
  nothing is unpublished. The server is the only writer of `main`; `pull` never moves a local `main` that
  has commits the server lacks. All refuse a `github` brain (its flow is GitHub). Local git runs with hooks
  disabled.
- **`rp dev console` principal binding** (`--principal-kind`/`--principal-id` on `bash run`,
  `database query`, `database schema`) reuses `principalFromFlags` from [ask.go](internal/cli/ask.go): the
  pair is all-or-nothing, because half a principal is a silent under- or over-scope. It is **omitempty on
  the wire** — an unbound call must send the exact legacy body/query an older host accepts. When the server
  echoes a principal it also returns `hidden_tables`; both are rendered above the result, since an empty
  answer that is really "hidden from this identity" must never read as "no such data".
  `--chat-token` / `$RP_CHAT_TOKEN` (`consoleIdentityFlags.binding`) is the other binding: exclusive with the
  pair, the env var applies only when no pair is given, POST bodies carry `chat_token`, GET lanes the
  `X-ReplyPen-Chat-Token` header (never a URL), and hints never print the token.
- **`rp dev console database query --write --dry-run`** runs with **identical authorization** to a commit
  and rolls back — a safety net, not a lesser privilege. Rollback doesn't undo sequence bumps or volatile
  side effects, and rehearsal + commit are two executions, so re-check the row count.
- **`rp project env`** ([env.go](internal/cli/env.go)) is secret-shaped: `keys`/`diff` are names-only,
  `pull` writes values only into a 0600 `./.env`, `set` reads STDIN, `reveal` is the single deliberate
  print. `--plane action` targets the operator-only write plane that never enters normal runs. Operator
  playbook: [README](README.md#rp-project-env--self-serve-grounding-env-sync).
- **`rp self update`** ([upgrade.go](internal/cli/upgrade.go)) is the one command that reaches outside
  `/api/v1` (GitHub Releases or `RC_RELEASE_MIRROR`, sha256-verified, Homebrew on macOS). Keep it the only
  one. `--migrate` fails closed on binaries it cannot identify as ours. One narrow exception:
  `rp dev mirror refresh --accept-descendant`, `rp dev mirror publish` and the tenant `rp dev brain publish`
  shell out to the cwd checkout's own `git` (`fetch` from its origin, `merge-base --is-ancestor`) to prove
  ancestry (`gitIsAncestor`, [mirror.go](internal/cli/mirror.go)). None of them ever pushes. The
  bundle commands (`rp dev brain clone|pull|push`, `publish` without `--sha`) also run local `git`
  (clone/fetch from a bundle file, `bundle create`); their only network is the ReplyPen API.

## Adding a command

1. Wire struct in the endpoint's `internal/client/<endpoint>_types.go` — field names match the server JSON exactly. Grep each new tag in the server handler (`replypen/internal/api`) before adding it: a field the
   server never sends decodes silently to zero, and a fixture inventing it keeps the golden green (2026-10-16: phantom `debug`/`source_pr` hid every decline reason).
2. Client method in `internal/client` (one method per endpoint), returning `(typed, raw, error)`.
3. Render function + golden fixture/test in `internal/render`. JSON goes through `e.renderJSON(label, raw)`
   (spills large payloads); `e.renderJSONInline(raw)` only for a one-time secret or stdout a script parses
   (forbidigo rejects a bare `render.JSON` in `internal/cli`).
4. Cobra command in `surface.go`, plus a `commandScope` entry if it accepts any selector (without one it
   rejects all of them).
5. `go test ./internal/cli -update` to regenerate goldens, the README inventory and `docs/cli-help.txt`.

Simple rungs stay 1:1 with one endpoint; a higher-level command may fan out — but keep the endpoints thin
and `-o json` on the raw rows.

**Reuse the generic paths instead of adding per-resource code:**

- **Collection nouns** (`repo`/`connection`/`member`/`token`) ride one generic path —
  `collections.go` in [client](internal/client/collections.go) / [render](internal/render/collections.go) /
  [cli](internal/cli/collections.go), items as flat `map[string]json.RawMessage`. The CLI holds **no
  per-resource field knowledge**, so a new server field appears with no CLI change.
- **Settings coercion** ([config.go](internal/cli/config.go),
  [hierarchy_settings.go](internal/cli/hierarchy_settings.go)) fetches `/meta/schema` once and coerces
  `k=v` by the *declared* type (lists comma-split; `object`/`json` values ride through as raw JSON —
  `json` is opaque, so an ARRAY is as valid as an object). There is no hardcoded key list — a knob the
  server gains is settable without a CLI release, and the server stays the final validator.
- **Capability/format lists the server owns** (e.g. harvest-corpus format versions on `/meta/capabilities`)
  are read at runtime, never re-pinned in CLI source.

Errors: any non-2xx decodes into a typed `APIError` and is surfaced **verbatim**
([errors.go](internal/cli/errors.go)); a non-decodable body degrades to `error: HTTP <status>`, never a
panic. Exit codes are a scripting contract — the list lives in
[README](README.md#composable-console-primitives).
