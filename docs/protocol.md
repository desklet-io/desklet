# Desklet host protocol

This document describes how `desklet host` talks to Desklet: the Host API and its routes, sync and the commands it
delivers, a run from its start to its report, the report and the review rules that decide which changes need a closer
look, the local gateway agents call on this computer, and how versions are checked.

## Host API v1

All routes live under `/api/host/v1` on the configured Desklet URL. Bodies and answers are JSON unless a route says
otherwise.

### Connecting and tokens

A computer connects through the OAuth device flow, started only by the computer:

1. `POST /oauth/device_authorization` with `client_id=desklet-cli` and `scope=host` answers a device code, an
   8-letter user code (`XXXX-XXXX`) and a link. The host opens the link; the signed-in person confirms "Connect this
   computer?". A computer that was connected before also sends `reconnect`, its stored secret.
2. The host polls `POST /oauth/token` with the device code until the person answers. Approval gives an access token
   and a refresh token with `scope: "host"`, and `reconnect`: a new secret the host stores with them. When the sent
   secret names a computer of the approving account, the tokens belong to that computer, with its name, folders and
   agents, and the answer has `reconnected: true`; otherwise a new computer is made. Without `reconnected` the host
   first takes back `allow-unprotected` and `allow-full-access`, then stores the new tokens.
3. The first `PUT /state` names the computer.

| Token | Lifetime | Use |
|---|---|---|
| access | 1 hour | `Authorization: Bearer` on every Host API request and on the gateway's calls |
| refresh | 30 days | `POST /oauth/token` with `grant_type=refresh_token` and `client_id=desklet-cli` |

- A refresh token is rotated on every use. A retry with the previous one while the new pair is still unused (a lost
  reply) gets a fresh pair. Presenting it after the new pair was used signs the computer out: every token ends, the
  agents stay, and `desklet host connect` on the computer brings it back with its secret.
- Host tokens work only for `desklet-cli`. Revoking the refresh token (`POST /oauth/revoke`) disconnects the computer.
- On a 401 the host refreshes once and repeats the request. A second 401 means the computer is no longer connected:
  the host stops every run, deletes their records, writes `connect_again` as the state in `status.json` and waits for
  a new `desklet host connect`, which then needs no `--force`.

### Headers

| Header | Direction | Value |
|---|---|---|
| `Authorization` | request | `Bearer <access token>` |
| `User-Agent` | request | `desklet/<version> (<goos>; <goarch>)`, for example `desklet/0.4.0 (darwin; arm64)` (see "Versioning") |
| `Accept` | request | `application/json` |
| `X-Desklet-Host-Session` | request | on every Host API and gateway request: `<start unix nanos, 19 digits>-<random>`, minted when the host process starts (see "One process per computer") |
| `Content-Type` | request | `application/json`; `text/x-diff` on `PUT /runs/{run}/patch`; `application/octet-stream` on `PUT /merges/{set}/files/{n}/{side}` |
| `Retry-After` | answer | on a 429, the seconds to wait |
| `X-Desklet-Min-Version` | answer | on a 426, the oldest version Desklet accepts |

The host does not follow redirects on the Host API.

### Rate limit and errors

Each computer may make 3000 requests a minute. Past that the answer is 429 with `Retry-After`, and the host waits that
long (at most a minute) before it tries again; on any other failure it backs off with jitter and retries.

An error answer is `{"message": "…", "code": <n>, "retry": "…"}`. `retry` says what to do: `later` (wait and try again),
`reauth` (refresh the token or connect again), `update` (install a newer `desklet`), `replaced` (another process
connected as this computer; stop) or `no` (the request will never succeed as sent). The host uses `retry` first and
falls back to the status only for an answer without it (a proxy's plain-text error). The codes a host meets:

| Status | Code | When |
|---|---|---|
| 400 | 1 (decode) | the body is not valid JSON or is over the route's cap |
| 400 | 4 (validation) | a field breaks a rule; the message names it |
| 401 | 9 (invalid token) | the token is missing, expired or revoked, or the computer was disconnected |
| 403 | 11 (limit reached) | a patch or a report would pass the account's storage |
| 404 | 3 (not found) | the run, the delivery or the conflict set is unknown or belongs to another computer |
| 409 | 25 (task state) | the run has ended, the post does not fit the run's state, or the delivery no longer waits for this step |
| 409 | 39 (replaced) | a newer process holds this computer's connection (see "One process per computer") |
| 426 | 30 (update required) | this version of `desklet` is too old (see "Versioning") |
| 429 | 6 (rate limited) | the rate limit above |
| 502 | 0 (internal) | file storage failed; the host retries |

### Routes

| Route | Body → answer |
|---|---|
| `PUT /state` | the computer's state (below) → `{host: {id, name}, folders: [{id, path}], server: {version, protocol, features}}` |
| `GET /sync` | `?cursor=<n>&wait=<seconds>` → `{commands: [{seq, kind, run, payload, created_at}], cursor, head}` |
| `POST /commands/ack` | `{acks: [{seq, result, reason?}]}` → 204 |
| `POST /runs/{run}/state` | `{state, error?, error_kind?, limit_reset_at?, runtime_session_id?, branch?, status_text?, usage?, answer?, resumed?}` → `{state}` |
| `POST /runs/{run}/events` | `{events: [{seq, kind, payload, at}]}` → `{stored, dropped, capped}` |
| `POST /runs/{run}/requests` | `{ref, kind, title, body: {tool, command?, paths?, text?, options}}` → `{id, state}` |
| `POST /runs/{run}/requests/{ref}/withdraw` | → `{id, state}` |
| `POST /runs/{run}/changes` | `{base_revision?, files, files_changed?, signals, git?}` → `{stored}` |
| `PUT /runs/{run}/patch` | a unified diff → 204 |
| `POST /runs/{run}/report` | the report ("Report schema v1") → `{report: "itm_…"}` |
| `POST /runs/{run}/copy` | `{state, files?, error?, staged?, unstaged?}` → `{state}` |
| `POST /deliveries/{delivery}/step` | `{step, state, commit_sha?, merge_sha?, fast_forward?, pr_url?, pr_number?, set?, error?, files?}` → `{state}` |
| `POST /deliveries/{delivery}/source-delete` | `{attempt, state, error?}` → `{state}` |
| `POST /deliveries/{delivery}/pr` | `{state, checks: {state, failed}, review, reviewer?, conflict, comments: [{author, body}], log?}` → 204 |
| `POST /merges` | `{owner, target_sha, source_sha, files: [{n, path, kind, mode?, eol?, bom, sizes}]}` → `{set}` |
| `PUT /merges/{set}/files/{n}/{side}` | one version's raw bytes (`side`: `base`, `target` or `source`) → 204 |
| `POST /merges/{set}/complete` | → 204 |
| `GET /merges/{set}/resolution` | → `{files: [{n, take}]}` |
| `GET /merges/{set}/files/{n}/result` | → the resolved file's raw bytes |

Every route is safe to repeat: the state is replaced as a whole, a command is acked by its `seq`, an event by its run
and `seq`, a request by its run and `ref`, and changes, the patch and the report keep the first write and answer a
repeat with what was stored. A repeated step answers the delivery's stored state, and a conflict set is created
again only when the earlier one was never completed.

**The state** (`PUT /state`), sent at start and whenever the folders, their branches, the runtimes or the settings
change:

| Field | Rule |
|---|---|
| `name` | the computer's name, 1–64 characters |
| `platform`, `os_version`, `app_version` | `macos`, `linux` or `windows`; the OS name and version; this `desklet`'s version |
| `protection` | `seatbelt`, `bwrap` or `none` |
| `network` | `model`, `registries` or `open` |
| `features` | what this host can do; `copy` means it applies and discards separate copies, `remove` that it removes a folder on Desklet's command, `stop_asking` that it honors `stop_asking` in an answer, `authors` that it checks `from` on answers and returns, `deliver` that it runs `deliver` and `delete_branch` ("Deliveries"), `agent_access` that it runs an agent by its own `access` option, `desk_only` that it honors `agent.desk_only` |
| `max_runs` | how many runs at once, 1–20 |
| `runtimes` | at most 20: `{id, name, version, signed_in, protection, models, default_efforts, default_model?, payments?, full_access?}`; `default_model` names the model the program's Default stands for on this computer, such as `Opus 5.5`; `payments` (a protected program with two ways to pay, today Codex) lists at most 2 `{kind, ready, models, default_efforts, default_model?}` with `kind` `chatgpt` (the person's ChatGPT plan sign-in) or `key` (a stored key), each once, in the order the host picks by default; a way's models are listed only when it is ready, `signed_in` means any way is ready, and the top-level models are the first ready way's; `full_access` (a protected program only) is `{allowed, signed_in, models, default_efforts, default_model?}` for agents with `access: computer`: `allowed` is the yes given on this computer with `desklet host allow-full-access`, `signed_in` the program's own sign-in, and its models are listed only with both |
| `folders` | at most 50: `{path, label, git, worktrees, own?, deliver, branches?}`; a path under the home directory is sent as `~/…`, and one holding a control or bidi character is refused; `own` marks the computer's own empty folder for agents that work only with the desks; `deliver` is the folder's delivery limit, `none`, `merge`, `push` or `pr`, each allowing the ones before it (the server lists `delivery_limit` in `features`); `branches` (`{names, head, default?}`, a folder with separate copies only) lists at most 200 local branches, most recent first, never a `desklet/` one, and `head` is the checked-out branch or empty |
| `git` | `{version}`: the computer's git version, for example `2.45.1`; agents in a git folder need 2.43 or newer |
| `gh` | `missing`, `signed_out` or `ready`: the GitHub CLI on this computer, checked at most every 10 minutes |

Desklet answers each folder's id (`fld_…`); commands name folders only by these ids. `server` names Desklet's
version, the Host API protocol (`1`) and the features it supports; the host logs once when the protocol differs or a
feature it knows is missing, and leaves off what needs that feature.

### Limits

| Limit | Value |
|---|---|
| `PUT /state` body | 26740516 bytes (about 25.5 MiB, enough for every folder's branch list and the models of two ways and of full access per runtime) |
| `GET /sync` `wait` | 45 seconds |
| commands per sync | 50 |
| `POST /commands/ack` body | 86400 bytes |
| acks per call | 100 |
| `POST /runs/{run}/state` body | 64 KiB |
| `POST /runs/{run}/events` body | 1 MiB |
| events per call | 200 |
| `POST /runs/{run}/requests` body | 32 KiB |
| `POST /runs/{run}/changes` body | 2 MiB |
| changed files | 5000 |
| `PUT /runs/{run}/patch` body | 8 MiB |
| `POST /runs/{run}/report` body | 256 KiB |
| `POST /runs/{run}/copy` body | 135168 bytes |
| `POST /deliveries/{delivery}/step` body | 128 KiB |
| `POST /deliveries/{delivery}/source-delete` body | 4 KiB |
| `POST /deliveries/{delivery}/pr` body | 128 KiB |
| `POST /merges` body | 256 KiB |
| files per conflict set | 50 |
| `PUT /merges/{set}/files/{n}/{side}` body | 1 MiB |
| `GET /merges/{set}/files/{n}/result` answer | 2 MiB |

## Sync and commands

The host holds one long poll open: `GET /sync?cursor=<n>&wait=45`. `wait` is 0–45 seconds. The answer comes as soon as
there are commands past the cursor, or empty when `wait` runs out, with at most 50 commands in `seq` order. While a
sync is open, or for 30 seconds after it ends, Desklet shows the computer online and may start runs on it.

```
host                                          Desklet
GET /sync?cursor=N&wait=45  ────────────────► waits for commands with seq > N that are not acked
◄──────────────── {commands: [{seq: N+1, …}, {seq: N+2, …}], cursor: N+2, head: N+2}
applies each command, saves cursor N+2 and the results to ack
POST /commands/ack {acks: [{seq: N+1, result: applied}, {seq: N+2, result: dropped, reason}]} ──► 204
GET /sync?cursor=N+2&wait=45 ───────────────► …
```

- Delivery is at least once: a command not acked comes back on the next sync. The host saves the cursor and the
  pending acks on disk before it acks, so a restart neither loses nor repeats a command's effect.
- The host applies each `seq` once. A repeated `start` or `ask` for a run it already knows, or has ended, is ignored,
  and a `remove` for a folder already gone changes nothing.
- Each ack says what the command did. `applied`: it took effect; a `cancel` for a run that is no longer active is
  `applied` too. `dropped`: it could not, as a `message` or an `answer` to a run that is not active, a message or
  answer from someone other than the owner to a run that started without protection, an answer while too many wait,
  or a command that failed on the computer. `unsupported`: a command of a kind this version does not know, skipped.
  `reason` is a short line for the logs. The first ack of a `seq` wins. Desklet shows a dropped message as not
  delivered, with Send again. The server lists `results` in `features`.
- When the computer is disconnected, an open sync answers 401 at once.
- `head` is the newest command `seq` Desklet has handed out for this computer. A `head` below the cursor the host sent
  means Desklet's database was restored and hands out those seqs again: the server answers at once, and the host
  starts its cursor over at 0 and drops its pending acks, so every unconfirmed command comes through. Otherwise the
  cursor only grows. The server lists `head` in `features`.

### One process per computer

Each host process mints a session when it starts and sends it as `X-Desklet-Host-Session` on every request, the
gateway's included. The session sorts by its start time; the host keeps the last start Desklet accepted and never starts
below it, so a restart after the clock was set back still sorts newer. Desklet keeps the newest it has seen for the
computer: a newer one replaces it (a restart, even one that posts run states before `PUT /state`), an equal one passes,
and an older one answers 409 with code 39 and `retry: replaced`. A missing or malformed session is a 400, and so is one
that starts more than 5 minutes ahead of the server's clock.

A host that gets `replaced` stops every run, writes `replaced` to its status and makes no more calls at all, so two
copies of the same credentials never take turns. It stays idle instead of exiting, so a service manager does not
restart it. Desklet marks the computer `replaced` in Settings once the older process calls again, so a plain restart
never shows. `desklet host reset-identity` on the copy that should not be this computer removes its connection; the
computer it replaced picks up again after a restart, which sends a newer session. The server lists `session` in
`features`.

| Kind | Payload | The host |
|---|---|---|
| `start` | `{run, attempt, task, queue, inputs, references, agent, resume, returned: {comment, from, remarks}, followUp: {text, from, attachments, remarks}, merge?, recovered?, pull_request?}` | starts a work run (below); `task.start_branch` starts the separate copy at that branch's tip; `merge: {delivery, set, target, target_sha, source_sha}` starts an attempt to resolve a conflict set in the existing copy; `pull_request: {delivery, number, target}` starts a new copy at the head of `target` fetched from its remote ("Deliveries") |
| `cancel` | `{run}` | stops the run |
| `message` | `{run, message: {id, text, from, attachments, remarks}}` | passes a person's message, with the remarks it carries, to the running agent |
| `answer` | `{run, request, ref, from, answer: {option?, text?, stop_asking?}}` | passes a person's answer to the agent's pending request; `stop_asking` with an allow option also switches a protected Claude Code run to `bypassPermissions` and allows its queued requests; an answer from anyone but the owner does not reach an unprotected run, and `stop_asking` from anyone but the owner is ignored |
| `ask` | `{run, task, about: {run, attempt}, resume, question, agent}` | asks the session of an earlier run one question; `task.start_branch` rebuilds a missing copy at that branch |
| `apply` | `{run, task, folder}` | applies a separate copy's reviewed changes to the folder |
| `discard` | `{run, task, folder}` | removes a separate copy |
| `deliver` | `{delivery, run, task, folder, action, commit, new_branch, source, source_sha, target, message, pr: {title, body, base}, done: {commit, merge, push, pr}, resolution: {set} \| {run}, end}` | delivers a separate copy's reviewed change ("Deliveries") |
| `delete_branch` | `{delivery, attempt, folder, branch, sha, target}` (`run` is `""`) | deletes a merged local branch on the owner's request ("Deliveries") |
| `remove` | `{folder}` (`run` is `""`) | removes the folder from its list by the `folder remove` rule and reports its state; a refusal (an agent works there, an unknown or gone folder) reports the unchanged list; the files stay |

The server sends text, never commands. No field is a path, a command line, an environment variable or a script:

- a folder is named by its `fld_…` id, and the host refuses an id it does not have;
- `agent.desk_only: true` on a `start` or an `ask` runs the agent in `~/Desklet/<task id>`, without looking `agent.folder`
  up. The host makes that folder, refuses the run when `~/Desklet` or the task's folder is a link, is not a folder or is
  inside a git repository, and removes the task's folder at the end only when it is empty;
- `agent.runtime` names a runtime the host knows, and only the option keys that runtime's entry knows are applied;
- `agent.mode` must be one of the runtime's modes;
- `agent.options.access` is absent or `computer`, and any other value is refused; `computer` starts the run without the
  sandbox, only after `desklet host allow-full-access` on this computer and only for the owner's work;
- the task's title and instruction, messages, answers and remarks reach the agent as text in its prompt;
- a task, follow-up, remark or returned comment by anyone but the owner never reaches an unprotected run.

## Runs and the work log

A work run goes through these steps; each is a Host API call on the run.

```
start command ─► checks: folder, runtime, signed in, protection, max_runs
                 a check fails       ─► POST /runs/{run}/state {state: failed, error}
POST /runs/{run}/state {state: running}            (within 60 s of the start, or the run is canceled)
POST /runs/{run}/events     the agent's activity, batched at most every 250 ms (workLog: full only)
POST /runs/{run}/requests   a permission or a question; the run waits until the answer command
POST /runs/{run}/changes    the changed files and the signals ("Review rules format v1")
PUT  /runs/{run}/patch      the redacted diff (workLog: full only)
POST /runs/{run}/report     the report ("Report schema v1")
POST /runs/{run}/state {state: finished, answer?}  or {state: failed, error}
```

- **States:** the host posts `running`, `finished` or `failed`. `failed` needs `error`, 1–2000 characters. Any post may
  carry `runtime_session_id` (up to 200), `branch` (up to 255), `status_text` (up to 200) and `usage` (an object up to
  4 KiB). An ended run never changes: a late post answers its stored state.
- **Silence:** when the computer makes no request for 2 minutes, its active runs are marked lost. The open sync keeps
  it seen.
- **Events:** 1–200 per batch, each `{seq, kind, payload, at}` with a growing `seq` and a JSON object payload. Stored
  kinds are `message`, `tool`, `plan`, `request`, `status`, `error` and `usage`; any other kind, reasoning included, is
  dropped and counted. A payload over 16 KiB is shortened. A run keeps at most 20 000 events and 50 MiB; past that the
  answer says `capped`.
- **Tool steps:** a `tool` payload carries `id`, `title`, `kind`, `status`, `command`, `locations`, `diffs` and the
  first text `output`. An `execute` step also carries `description`, up to 200 bytes: what the command is for, in the
  program's own words (Claude Code's `description` or `command_description`); Codex and Gemini CLI send none. The same
  text sent as the step's first content is not repeated as `output`.
- **Requests:** at most one pending per run. A permission request has 1–6 options of kind `allow_once`, `allow_always`,
  `reject_once` or `reject_always`; a question may have options or take free text. An allowed action still runs under
  the run's protection. The choices and their labels come from the agent program; Desklet shows them as sent.
- **Withdrawing:** when the agent stops asking (`$/cancel_request`, or the end of the turn that asked), the host
  answers it at once and posts `withdraw` for the request's `ref`. A pending request becomes `withdrawn`, the run goes
  back to `running`, and the host posts its next request. A request already answered stays `answered`; its `answer`
  command still comes and is dropped. The server lists `withdraw` in `features`.
- **Interrupted runs:** after a restart the host posts `failed` with `error_kind: interrupted` for a leftover run that
  was not waiting for the person, and without it for one that was. A run that goes silent is treated the same way.
  The task goes back to the queue, up to 3 times until a person writes, and the next `start` carries
  `recovered: restart` with `resume`: when the session reopens, the host sends a short "continue where you left off"
  prompt instead of the start text, since the follow-up already reached the agent. With `resume`, the `running` post
  carries `resumed: true` or `false`. A cancel of the old run comes before the new start, and the host waits for the
  old process to exit before it reopens the session. The server lists `resume` in `features`.
- **Usage limits:** when the program stops at its vendor's usage limit, the host posts `failed` with
  `error_kind: usage_limit` and, when known, `limit_reset_at` (RFC 3339). A protected run's limit comes from the
  model gateway: a 429 that is the run's latest model answer, with a reset header. Otherwise the program's error or a
  short last message names it, in each program's own words. The vendor's text stays out of `host.log`. The task waits
  in the queue until a minute after the reset (an hour when it is unknown), up to 3 times until a person writes, and
  the next `start` carries `recovered: usage` with `resume`. The server lists `usage_wait` in `features`.
- **A folder for a desk-only run:** the prompt of a run with `agent.desk_only` tells the agent to ask with
  `post_message`, `needs_folder: true`, when the task needs the person's project files; without `folder_question` in
  the server's `features` the agent asks in plain words. When the person picks a folder, the server ends the waiting
  run with a `cancel`, and the next `start` names that folder and carries `recovered: folder` with `resume`. A reopened
  session is told to continue there; a new one gets the task again and is told to read the messages with `get_task`.
- **A session in another folder:** the host keeps the folder each work session last ran in, and tells a session reopened
  in another one that its working folder changed.
- **The end:** changes, the patch and the report come before `finished`, in that order. Which of them are sent depends
  on the agent's work log setting ("What each work log setting sends"). A separate copy's changes wait for the owner's
  `apply` or `discard`; the host answers with `POST /runs/{run}/copy`
  `{state: applied | discarded | conflict | failed}`, with `files` on a conflict and `error` on a failure. An `applied`
  carries `staged: true` unless the folder's index was busy, and `unstaged` (at most 50, even when that is every file)
  names the agent's files it left unstaged because the person had their own edits there.
- **The `git` field:** the changes of a work run in a separate copy also carry
  `git: {branches, tips, head, base_branch?, remote: {name?, github}}`: the folder's local branches (as in the state),
  each one's commit (`tips`), the checked-out one, the branch the copy started from, and whether the head's remote is on
  GitHub. A run in the folder itself sends none.
- **Ask runs:** an `ask` resumes the asked run's session in a read-only mode and posts the reply as `answer` with
  `finished`. It sends no changes, patch or report.
- **Cancel and disconnect:** a `cancel` stops the agent and its processes. A disconnect stops every run.

## Deliveries

When the owner chooses what to do with a separate copy's reviewed change, Desklet sends `deliver`. The host runs git
and `gh` itself, outside any sandbox, as the person, with this computer's own sign-ins; the agent never holds a
credential and no git hook runs.

| Action | Steps | Ends with |
|---|---|---|
| `merge` | commit → merge | the target branch holds the commit (a fast-forward or a merge commit) |
| `merge_push` | commit → merge → push | the remote target holds it |
| `pr` | commit → merge → push → pr | an open pull request from the target into `pr.base` |

- **Commit:** one commit built from exactly the reviewed tree, its parent the commit the copy started from; the
  person's uncommitted files never reach it. Without `commit` (a merge the agent proposed with no changed files) the
  step is skipped and `source` merges as it is, only while it is still at `source_sha`.
- **Merge:** the target moves only from the commit the host read (compare-and-swap); `new_branch` creates it at the
  task commit instead. When the target is checked out, the folder's files are updated too, or the step fails with the
  files the person edited. A branch name matches only a branch git lists under exactly that name, and `new_branch`
  refuses a name that differs only in letter case from an existing branch.
- **Push:** never forced; a first push creates the remote branch and sets it as the upstream.
- **PR:** an open pull request from the target into `pr.base` is the result when one exists; otherwise one is opened.
- **Results:** each step posts `POST /deliveries/{delivery}/step` with `state: done` and its result (`commit_sha`,
  `merge_sha` and `fast_forward`, `pr_url` and `pr_number`), or `failed` with `error` (up to 500 characters) and
  `files` (up to 50). A step whose result is in `done` is skipped, so a resent command or a restart resumes where it
  stopped. `end: left` drops the delivery and removes the copy and its branch; `end: canceled` drops it and keeps the
  copy.
- **Conflicts:** a merge that conflicts changes no branch. The host posts the set (`POST /merges`): each file's
  `kind` is `text`, `binary`, `deleted` or `large` (over 1 MiB), with its mode, line ending (`lf`, `crlf` or `mixed`),
  byte order mark and the sizes of its `base`, `target` and `source` versions (`null` where a side has no file). It
  uploads every version of each `text` file, completes the set and posts the merge step as `conflict` with `set`.
- **Resolutions:** `resolution: {set}` resolves by hand: the host reads `GET /merges/{set}/resolution`, takes
  `target`, `source` or the person's `result` for each file, and merges only while both tips are unchanged.
  A `start` with `merge` writes the merge of `target_sha` and `source_sha`, conflict markers included, into the copy as
  files over its unmoved branch and removes what the merge does not hold; a commit of it is kept only in the host's own
  store, and that run's changes are measured from there, so they show only the agent's resolution. A set with a file
  that is not `text` fails the start, and so does a `source_sha` other than the commit this computer made for that
  delivery or, for a merge-only delivery, the tip of `source` it merged. Git reads `.gitattributes`, and the host
  `.desklet/review.toml` and `.desklet/copy.toml`, only from `target_sha`, never from the merge that holds the source's
  side. `resolution: {run}` takes the reviewed tree of that resolution attempt as the merge result. A moved tip posts
  the merge step as `failed` with `error: "stale"`, and Desklet works out the conflicts again. A later start, Apply or
  delivery that does not use the attempt first writes the copy back to its branch's tree.
  A step post Desklet refuses (`400`) is posted again as `failed`, so the delivery never stays `working`.
- **Deleting a branch:** `delete_branch` deletes the local branch only while it is still at `sha`, merged into
  `target` (another branch) and checked out nowhere, and answers `POST /deliveries/{delivery}/source-delete` with
  `{attempt, state: deleted | failed, error?}`. A pushed branch stays on the remote.
- **Pull requests:** after a `pr` delivery ends, the host keeps the pull request (delivery, task, folder, remote,
  number, head branch) and reads it every 2 minutes (jittered) with
  `gh pr view <n> --repo <owner/name> --json state,mergeable,reviewDecision,statusCheckRollup`, the reviews and
  conversation comments through a read-only `gh api graphql` query that drops those by bots, and, when the checks newly
  fail, the last 8 KiB of `gh run view <id> --log-failed`. It runs no `gh` call that writes. Only a change is posted to
  `POST /deliveries/{delivery}/pr`: `state` is `open`, `merged` or `closed`; `checks.state` `none`, `pending`, `success`
  or `failure` with the failed checks' names (at most 20); `review` `none`, `review_required`, `approved` or
  `changes_requested`, with the `reviewer` who asked for changes; `conflict` when GitHub reports one; `comments` only
  the ones not sent before (at most 20, 2000 characters each). The watch stops on `merged` or `closed`, after 14 days,
  or when Desklet answers `404` or `409`. A later `pr` delivery of the same pull request replaces the record. A `start`
  with `pull_request` fetches `target` from its remote without moving a local branch or a remote-tracking ref and starts
  the copy at that commit, so the next `pr` delivery pushes a descendant of what is on the remote; its merge counts the
  commits already on the pull request as not extra. The server lists `pull_requests` in `features`.

## Report schema v1

After the last work turn of a run, the host prompts the same agent session once more with the facts it computed and
the schema below. The agent replies with one JSON object. The host takes the object from the reply, cleans it, fills in
its own facts and posts the result as the run's report.

```json
{
  "schema": 1,
  "asked": "Add a monthly plan to the pricing page",
  "outcome": "done",
  "summary": "You can now pick a monthly plan next to the yearly one on the pricing page.",
  "worth_knowing": ["People on a yearly plan keep it until it ends."],
  "changes": {
    "files": [
      {"path": "src/pricing/plans.ts", "status": "modified", "added": 12, "removed": 3,
       "flags": ["critical_path"], "note": "the monthly price"}
    ],
    "flows": [{"name": "Buying a plan", "what": "you pick monthly or yearly, then pay for that period"}]
  },
  "attention": {
    "level": "deep",
    "signals": [{"kind": "critical_path", "level": "deep",
                 "detail": "Changes a critical path: src/pricing/plans.ts", "paths": ["src/pricing/plans.ts"]}]
  },
  "diagram": {"nodes": [{"id": "page", "label": "Pricing page", "changed": true},
                        {"id": "table", "label": "Price table", "changed": true}],
              "edges": [["page", "table"]]},
  "checks": [{"name": "The pricing tests pass", "command": "npm test", "result": "passed"}],
  "remarks": [{"id": "rmk_1", "status": "addressed", "note": "renamed the helper"}],
  "questions": ["Should the toggle remember the last choice?"],
  "pull_request": {"title": "Monthly plan", "body": "…", "url": "https://example.com/pulls/42"}
}
```

### Who fills what

- **The computer:** `schema`, `asked` (the task's title and instruction), every file's `path`, `status`, `added`,
  `removed` and `flags`, and `attention` with its level and signals. The agent cannot change them.
- **The agent:** `outcome`, `summary`, `worth_knowing`, each file's `purpose` and `note` (matched by path),
  `changes.flows`, `diagram`, `checks`, `remarks`, `questions`, `pull_request`, and two signal kinds:
  `out_of_proportion` and `outside_task`, whose detail the host prefixes with "The agent says: ". Anything else the
  agent writes is ignored, except `how` and `changes.overview`, which are kept.

The agent writes for a person who doesn't code: `summary` says what changed for them in 1–2 sentences,
`worth_knowing` holds what they wouldn't guess, flows and diagram labels are plain steps, and each check has a plain
`name` with the `command` run. File, function and command names stay in `path` and `command`.

### Fields and limits

| Field | Rule |
|---|---|
| `schema` | `1` |
| `asked` | the task's title and instruction, cut to 4000 characters |
| `summary` | required; cut to 4000 characters |
| `outcome` | required; `done`, `partial` or `blocked` |
| `worth_knowing` | the first 3 lines, each cut to 500 |
| `how` | the first 30 lines, each cut to 1000 |
| `changes.overview` | cut to 4000 |
| `changes.files` | the computer's files; `purpose` and `note` cut to 1000 |
| `changes.flows` | the first 30 with a name; `name` cut to 64, `what` cut to 1000 |
| `diagram` | node ids `^[A-Za-z0-9_-]{1,32}$` and unique, or the whole diagram is dropped; `label` 1–64 (cut); at most 40 nodes; edges to unknown nodes and self loops dropped; at most 80 edges |
| `checks` | the first 30; `name` 1–200, `command` cut to 500, `result` `passed`, `failed` or `not run`, or the check is dropped |
| `remarks` | only the remarks sent to this run, each id once, at most 50; `status` `addressed` or `not addressed`; `note` cut to 2000 |
| `questions` | the first 20, each cut to 1000 |
| `pull_request` | for an agent connected to Desklet directly; an agent on this computer leaves pull requests to the delivery ("Deliveries"); dropped unless `url` starts with `https://` and is at most 2048 characters; `title` cut to 200, `body` to 16000 |
| `attention` | the computer's level and signals |

### Cut and clean

The host cuts and cleans the agent's text rather than refusing it:

- invalid UTF-8 is replaced, NUL characters are removed and every string is trimmed;
- bidi controls, zero-width characters and C1 controls are removed. File paths are sent exactly as they are on disk
  and may hold any character but NUL; a client shows them escaped;
- a string over its limit is cut and ends with `…`;
- an empty line, and a check, flow or file without a name or path, is dropped;
- the JSON object is the last ` ```json ` block of the reply, or else its first `{…}` object.

A reply without `summary` or a valid `outcome` gets one repair prompt listing up to five problems. The whole report is
then fitted to 2000 files and 256 KiB: files with flags first, then the largest; past the size, file notes go first,
then the purposes of files without flags, then the files without flags, then `how` beyond 10 lines, then the diagram and
the flows, the pull request body, the check commands, the remark notes, and `how`, the questions and the overview, then
the paths of the signals when they alone pass the size, and last the flagged files with the fewest lines.

### The fallback

When the agent's part is still missing or broken, or Desklet refuses it, the host posts a fallback report:

- `summary` is `Summary unavailable.` followed by the agent's last message of the run (cut to 4000);
- `asked` is the task's title and instruction;
- `outcome` is `partial` when the run stopped on a token or turn limit, and `done` otherwise;
- `changes.overview` reads `3 files changed, +40 −12.`, with the computer's files and attention as usual.

A run that changed no file, put nothing on the desk and had no remark to answer gets no report. In a task's copy the
files count only when the attempt's end tree differs from the previous attempt's end tree; a new or remade copy, or
one whose record was cleared, counts them as before.

### Remarks

When a person's message or a return from review continues a task, the next attempt's prompt holds the message as a line
`"<name>" (<role>) wrote:`, the name quoted so it cannot pose as a role, and its text indented by two spaces, with its
attachments, then each remark with its id, its text, its anchor (lines of a file, a part of the report, a result or a
step of the work log) and the quoted text. The report prompt asks for a status on each one. The host keeps only the
remarks whose ids it sent, one entry per id.

A person's message may also carry remarks on the agent's own earlier message: `message.remarks` while the run is
working, `followUp.remarks` when the message continues the task. Each is `{id, text, anchor, from}` with the anchor
`{type: "message", message, start?, end?, point?, quote?, prefix?, suffix?, lines?}`: no `start` means the whole
message, `start`..`end` are 1-based lines of that message's markdown, `point` is the numbered point the line belongs to
("2", "2.3") and `lines` is the source text of those lines. The prompt lists them under "Remarks on your message:"
after the message, each with its place ("line 7 of your message, point 2"), its source lines and its body quoted line by
line with `> `, and the selected words only when they are not the whole lines. These remarks ask for no status in the
report; a return's remarks keep their own list.

## Review rules format v1

The rules decide which changed files are flagged and which signals the run raises. Attention, the run's review level,
is the highest level among its signals: `quick` with none, then `careful`, then `deep`.

```toml
version = 1                       # optional

[critical]
paths = ["app/payments/**", "db/migrations/**"]

[flows.checkout]
paths = ["app/payments/**", "src/store/cart.ts"]
critical = true

[thresholds]
large_change_lines = 400          # 1–1000000, default 400
```

### Where the rules come from

- **A folder in git:** `.desklet/review.toml` read from the commit the run started from, checked against its hash; in
  a separate copy that commit is the snapshot of the folder as it was, kept in the host's store and never in the
  repository, so uncommitted edits to the file count. An attempt to resolve a conflict set reads it from `target_sha`.
  An agent that edits the file during a run does not change that run's rules, and the edit itself raises `agent_rules`.
- **A folder outside git:** the folder's local rules, kept by the host: `desklet host folder rules <folder> <file>`
  saves them, `--clear` removes them, and the folder alone prints them.
- **A folder below a repository's top:** compared as a folder outside git, with the built-in patterns and the defaults.
- **Otherwise:** the built-in patterns and the defaults.

### Refused files

A rules file is refused for:

- an unknown key, a `version` other than 1, or a file over 64 KiB;
- more than 200 patterns in total, or more than 30 flows;
- a flow name outside `^[a-z0-9_-]{1,64}$`;
- a pattern that is empty, does not compile, holds `..` or starts with `/`.

A refused file raises `review_rules` (`careful`) with the parser's message, and only the built-in patterns apply.
A rules file that cannot be read from the stored files raises `review_rules` at `deep`.

### Patterns

| Pattern | Matches |
|---|---|
| `CLAUDE.md` (no `/`) | the base name at any depth |
| `db/migrations/**` | everything under `db/migrations` |
| `db/` | the same as `db/**` |
| `*.sql` | a base name at any depth |
| `config/*.yml` | only directly under `config` |
| `**/migrations/*.sql` | under any `migrations` directory |

`*` and `?` stay within one path segment; `**` spans any number of segments. Paths are relative to the folder, with
`/` on every system. Matching ignores letter case and the characters macOS ignores in names, so
`.Claude/settings.json` matches `**/.claude/**`.

### Built-in patterns

The host applies these on top of the folder's rules. A file matching a family with a flag gets that flag; `test` and
`code` only feed `tests_missing`. A file matching an exception of its family is left out of it.

| Family | Flag | Patterns | Exceptions |
|---|---|---|---|
| migration | `migration` | `**/migrations/**`, `**/migrate/**`, `**/alembic/versions/**`, `**/prisma/migrations/**`, `**/flyway/**`, `**/liquibase/**`, `*.migration.sql` | |
| dependency manifests | `dependency` | `go.mod`, `package.json`, `Cargo.toml`, `pyproject.toml`, `requirements*.txt`, `Pipfile`, `Gemfile`, `composer.json`, `pom.xml`, `build.gradle`, `build.gradle.kts`, `mix.exs`, `Package.swift`, `Podfile`, `deno.json`, `*.csproj`, `pubspec.yaml` | |
| dependency lockfiles | `dependency` | `go.sum`, `package-lock.json`, `npm-shrinkwrap.json`, `yarn.lock`, `pnpm-lock.yaml`, `bun.lock`, `bun.lockb`, `Cargo.lock`, `poetry.lock`, `uv.lock`, `Pipfile.lock`, `Gemfile.lock`, `composer.lock`, `gradle.lockfile`, `mix.lock`, `Package.resolved`, `Podfile.lock`, `deno.lock`, `packages.lock.json`, `pubspec.lock` | |
| runs_code | `runs_code` | `.githooks/**`, `.husky/**`, `lefthook.yml`, `.pre-commit-config.yaml`, `**/.vscode/tasks.json`, `**/.vscode/launch.json`, `**/.vscode/settings.json`, `*.code-workspace`, `.idea/runConfigurations/**`, `.idea/workspace.xml`, `.zed/tasks.json`, `.zed/settings.json`, `.github/workflows/**`, `.github/actions/**`, `.gitlab-ci.yml`, `.gitlab/**`, `.circleci/**`, `azure-pipelines.yml`, `Jenkinsfile`, `.buildkite/**`, `bitbucket-pipelines.yml`, `.travis.yml`, `Dockerfile`, `Dockerfile.*`, `*.dockerfile`, `docker-compose*.yml`, `docker-compose*.yaml`, `compose.yml`, `compose.yaml`, `.devcontainer/**`, `.envrc`, `.tool-versions`, `mise.toml`, `.mise.toml`, `flake.nix`, `shell.nix`, `Makefile`, `makefile`, `GNUmakefile`, `*.mk`, `justfile`, `Justfile`, `Taskfile.yml`, `Rakefile`, `build.rs`, `setup.py`, `gradlew`, `gradlew.bat`, `.mvn/**`, `.cargo/config.toml`, `.npmrc`, `.yarnrc.yml`, `.pnpmfile.cjs`, `.gitattributes`, `.gitmodules`, `.lfsconfig`, `**/.claude/settings*.json`, `.mcp.json`, `**/.codex/config.toml`, `conftest.py`, `noxfile.py`, `.cargo/config`, `gradle/wrapper/gradle-wrapper.properties`, `Taskfile.yaml`, `Vagrantfile`, `Containerfile`, `bunfig.toml`, `.yarnrc`, `lefthook.yaml`, `.lefthook.yml`, `Gemfile`, `Podfile`, `build.gradle`, `build.gradle.kts`, `mix.exs`, `Package.swift` | |
| agent_rules | `agent_rules` | `CLAUDE.md`, `CLAUDE.local.md`, `AGENTS.md`, `GEMINI.md`, `**/.claude/**`, `**/.codex/**`, `**/.gemini/**`, `**/.cursor/**`, `.cursorrules`, `.windsurfrules`, `.clinerules`, `.github/copilot-instructions.md`, `.mcp.json`, `.desklet/**` | |
| secrets_risk | `secrets_risk` | `.env`, `.env.*`, `*.pem`, `*.key`, `id_rsa*`, `id_ecdsa*`, `id_ed25519*`, `*.p12`, `*.pfx`, `*.keystore`, `*.jks`, `.netrc`, `.pgpass`, `credentials.json`, `service-account*.json`, `*.kdbx` | `*.example`, `*.sample`, `*.template`, `*.dist`, `*.pub` |
| test | | `*_test.go`, `*.test.*`, `*.spec.*`, `test_*.py`, `*_test.py`, `**/tests/**`, `**/test/**`, `**/__tests__/**`, `**/spec/**` | |
| code | | `*.go`, `*.ts`, `*.tsx`, `*.js`, `*.jsx`, `*.vue`, `*.svelte`, `*.py`, `*.rb`, `*.rs`, `*.java`, `*.kt`, `*.swift`, `*.c`, `*.h`, `*.cc`, `*.cpp`, `*.cs`, `*.php`, `*.ex`, `*.exs`, `*.scala`, `*.sql` | |

`package.json` and `composer.json` also get `runs_code` when their `scripts` changed.

### New dependencies

A changed manifest is compared by name with its version at the base:

| Manifest | Names compared |
|---|---|
| `go.mod` | module paths in `require` |
| `package.json` | keys of `dependencies`, `devDependencies`, `peerDependencies`, `optionalDependencies` |
| `Cargo.toml` | keys of `[dependencies]`, `[dev-dependencies]`, `[build-dependencies]` and their `target.*` forms |
| `pyproject.toml` | `[project]` `dependencies` and `optional-dependencies`; `[tool.poetry.*dependencies]` keys |
| `requirements*.txt` | the name before any version or extra |
| `Gemfile` | `gem "<name>"` |
| `composer.json` | keys of `require`, `require-dev` |

A new name raises `dependency` at `deep`; any other manifest or lockfile change raises it at `careful`. A manifest that
becomes a link raises `runs_code`.

A changed source (a `replace` in `go.mod`, a URL, git or file spec in `package.json`, an option line in
`requirements*.txt`, a `[patch]` or git/path dependency in `Cargo.toml`) also raises `dependency` at `deep`.

### Secrets in added lines

Every added line is scanned, in every work log setting:

| Kind | Looks for |
|---|---|
| private key | a `-----BEGIN … PRIVATE KEY-----` block |
| AWS access key | `AKIA` or `ASIA` and 16 characters |
| GitHub token | `ghp_`, `gho_`, `ghu_`, `ghs_`, `ghr_` or `github_pat_` tokens |
| Slack token | `xoxa-`, `xoxb-`, `xoxp-`, `xoxr-`, `xoxs-` tokens |
| Anthropic key | `sk-ant-` keys |
| OpenAI key | `sk-` and `sk-proj-` keys |
| Google API key | `AIza` keys |
| Stripe key | `sk_live_` and `rk_live_` keys |
| assigned secret | `api_key`, `secret`, `token` or `password` assigned a quoted value of 12 or more characters |

A finding raises `secrets_risk` with the kind, the path and the line, such as "Adds what looks like an AWS access key
in config/app.yml:12". The value itself is never sent.

### Signals

| Kind | Raised when | Level | Flags the file |
|---|---|---|---|
| `critical_path` | a file matches `[critical] paths` | deep | yes |
| `flow_changed` | a file matches a flow; one signal per flow | careful; deep when the flow has `critical = true` | yes |
| `migration` | the migration family | deep | yes |
| `dependency` | the dependency families | careful; deep with a new name | yes |
| `runs_code` | the runs_code family, or changed package scripts | deep | yes |
| `agent_rules` | the agent_rules family | deep | yes |
| `secrets_risk` | a secret-like file added or changed, a secret in an added line, or a link that points outside the folder | deep | yes |
| `large_change` | added plus removed lines, lockfiles left out, above `large_change_lines`; or more files than can be compared; or files changed in ignored folders the review does not compare (counted, not shown) | careful | no |
| `deleted_files` | a file deleted | careful | no |
| `tests_missing` | a code file changed, no test file changed, and no passed check whose name or command mentions tests | careful | no |
| `permissions_used` | you allowed an action the agent asked for during the run | careful | no |
| `out_of_proportion` | the agent's report says the change is large for what was asked | careful | no |
| `outside_task` | the agent's report names changed files the task did not call for | careful | no |
| `changes_unavailable` | the changes could not be compared: a missing base, too many new files, a sparse checkout, too many ignored files to check, or a file that may run code whose lines cannot be shown | deep | no |
| `git_metadata` | git settings, another branch, tag or other git ref (including replace refs and the stash) or the stored objects changed during the run (the host removes stored objects that do not match their ids), the branch disagrees with the folder, or a nested repository was added, or the agent added or changed files that git ignores next to the folder's own files, or what git commits next (the staging area) changed during a run in the folder itself | deep | no |
| `network_blocked` | the network rule blocked a connection during the run; the detail names the first three sites and the paths hold the blocked hosts; under the `off` work log setting neither does | deep | no |
| `review_rules` | `.desklet/review.toml` was refused, or could not be read from the stored files | careful; deep when it could not be read | no |

- Each signal has a plain detail of at most 500 characters and at most 20 paths.
- A flow's name appears in its signal's detail, never as a file flag.
- Signals are ordered by level, then by the order of this table.

### What each work log setting sends

| Work log | The agent's activity | Changed files and signals | Patch | Report | Answer | Changed-file count of a copy |
|---|---|---|---|---|---|---|
| Everything it does (`full`) | yes | yes | yes | yes | yes | yes |
| Only the result (`report`) | no | yes | no | yes | yes | yes |
| Nothing (`off`) | no | signals only: kind, level and a generic detail, no paths | no | no | yes | yes, without the paths |

The answer is the agent's last message of the work turn, up to 32 KiB, sent with the run's end like an answer the agent
posts: it is the agent's reply to the person. The count lets Desklet ask whether to apply a separate copy's changes.

Under `off` attention still works, so a critical change still waits for a person.

### Redaction

- **In the patch:** a secret-like file keeps its file header with no lines. A secret found in any line of a hunk, the
  unchanged context lines included, keeps its first 4 characters followed by `[redacted]`; a private key block becomes
  `[redacted private key]` line by line, and so does a run of key-wide base64 lines (64 characters or more) or one that
  ends at an `END … PRIVATE KEY` line, for a hunk that starts below the key's `BEGIN` line. Line counts still come from
  the real content, so they match git. A NUL byte in a line is shown as `␀`.
- **In the work log:** tool titles, commands, command descriptions and tool output are redacted the same way, and a
  secret-like file's diff reads `[not shown: this file may hold secrets]`.

## The local gateway

Agents on this computer reach Desklet through the host, never with a Desklet token of their own.

```
agent ──► http://127.0.0.1:<run port>/mcp/<run secret>    the host ──► POST <Desklet URL>/mcp
                                                                        Authorization: Bearer <host access token>
                                                                        X-Desklet-Run: <run>
agent ──► http://127.0.0.1:<run port>/model/<secret>/…    the host ──► the runtime's model vendor, with the key
```

- **One listener per run** on `127.0.0.1` at a random port, closed when the run ends. It serves only that run's
  `/mcp/<secret>` and `/model/<secret>/…`, 32 random bytes each. A protected run's sandbox can connect only to its own
  listener. On Linux a protected run has no TCP port on the computer: its listener is a Unix socket, which a bridge
  inside the sandbox's network serves on `127.0.0.1:3129`, the run port in its URLs.
- **Refused requests:** any request with an `Origin` header and any `Host` other than `127.0.0.1:<run port>` get 403,
  so a web page in a browser cannot call it. An unknown secret, or another run's, is 404; any method but `POST` on
  `/mcp/…` is 405.
- **MCP calls:** the body is at most 16 MiB. The host forwards only `Content-Type`, `Accept`, `Mcp-Protocol-Version` and
  `Mcp-Session-Id` and adds the host bearer and `X-Desklet-Run`; Desklet acts as the run's agent, with that agent's
  desks and mode, and only on the run's own task. It answers only `Content-Type`, `Mcp-Session-Id`,
  `Mcp-Protocol-Version` and `Retry-After` back. While the host asks the agent for its report, every tool call
  answers "Desklet's tools are off while the report is written." A run has at most 8 calls in flight and 10 a second
  (burst 20), within the host's 25 a second; beyond that, or when the host is busy for more than 2 seconds, the answer
  is 429 with `Retry-After`.
- **The model forwarder** (protected runs): `/model/<secret>/…` forwards to the runtime's vendor and adds the model key,
  so the key never enters the sandbox. Only these routes pass; any other path, or one that is not clean, is refused:

| Runtime | Vendor | Routes |
|---|---|---|
| Claude Code | `https://api.anthropic.com` | `POST /v1/messages`, `POST /v1/messages/count_tokens`, `GET /v1/models` |
| Codex | `https://api.openai.com` | `POST /v1/responses`, `GET /v1/models` |
| Codex on a ChatGPT plan | `https://chatgpt.com/backend-api/codex` | `POST /responses`, `GET /models` |
| Gemini CLI | `https://generativelanguage.googleapis.com` | `POST /v1beta/models/*:streamGenerateContent`, `POST /v1beta/models/*:generateContent`, `POST /v1beta/models/*:countTokens` |

  `*` is one path segment. A request body is at most 32 MiB. Only a fixed list of headers passes each way: the content
  type and encoding, the agent's User-Agent and its vendor's protocol headers out, and the request id and rate-limit
  headers back. A run has at most 16 model calls in flight; beyond that the answer is 429.

  On a ChatGPT plan the forwarder adds `Authorization: Bearer` with the sign-in's access token and `ChatGPT-Account-Id`,
  and passes the `X-Codex-*` headers back. A 401 from ChatGPT renews the token once and goes back to the runtime, which
  retries the call; when the renewal is refused, the forwarder answers 401 itself.

## Versioning

- **The version:** every Host API request carries `User-Agent: desklet/<version> (<goos>; <goarch>)`. A release sends
  `0.4.0`; a `go install` build sends `v0.4.0`; both are read as the same version.
- **The minimum:** Desklet may set the oldest version it accepts. A request from an older version, or one whose version
  cannot be read (a commit hash, `unknown`), is answered `426 Upgrade Required` with code 30 and
  `X-Desklet-Min-Version: <minimum>`. A prerelease or a pseudo-version sorts below its release; a `make build` from a
  tag or after it (`v0.4.0-3-gabc1234`) counts as that tag; `+dirty` and `-dirty` are ignored. Desklet's MCP endpoint
  for agents has no such check.
- **What the host does on a 426:**
  - it stops every run and keeps its connection;
  - `desklet host status` and `desklet host doctor` show "Update required" with both versions, and Desklet shows
    "Update Desklet on <computer>";
  - on macOS and Linux it tries again every 10 minutes and goes back to work when the minimum allows it. When the
    `desklet` file it was started from is replaced, it exits with an error so the service manager starts the new
    binary;
  - on Windows it exits, so an upgrade can replace the running file; the scheduled task starts it again within 5
    minutes.
- **Formats:** a new Host API would be served as `/api/host/v2` beside v1 for a time. The report schema and the review
  rules format carry their own numbers.
