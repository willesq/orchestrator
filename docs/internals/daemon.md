# Daemon, RPC and state

`orchd` is the only long-lived process. Everything stateful lives in it; `orch`, `orch-hook` and
the MCP servers are clients that dial it per call.

## Process model

`cmd/orchd` cancels a context on SIGINT/SIGTERM and runs `daemon.Run`, which starts, in order:

1. Create the config and data directories (0755). Append Homebrew and `~/.local/bin` to `PATH`,
   because launchd's minimal `PATH` hides `gh` and `claude`; an explicit `PATH` keeps precedence.
2. Open `orch.db` (SQLite, pure Go, WAL, `busy_timeout=5000`, foreign keys on) and apply the
   embedded migrations.
3. Import an older release's `config.yaml` once ([config.md](config.md#the-old-configyaml)), then
   load the settings from `orch.db`.
4. Resolve the Qdrant API key: the env var named by `rag.qdrant.api_key_env` if set, else
   `<data>/qdrant-api-key`, else generate 32 random bytes, hex-encode, write the file 0600.
5. Download the embedding model if missing.
6. Build the embedder (lazy-loaded, 384 dims) and the RAG service over the Qdrant store.
7. Open the durable workflow backend (`<data>/workflows.db`) and wire the task ledger, completion
   notifier and dispatcher.
8. Register the supervised subsystems below and start them, failing fast. The exception is a
   unit that fails *degraded* (today only `qdrant` with a rejected API key): it is left `failed`
   and the rest start, so orchd stays up.
9. Listen on the Unix socket (remove a stale one first, then `chmod 0600`). The socket is the
   trust boundary: anything running as the user can connect. orchd listens on nothing else; the
   only TCP listener it starts is the Qdrant engine, on 127.0.0.1.
10. Serve gRPC until the context ends.

If any of steps 4 to 8 fails, orchd stops what it started and serves only the settings (`Ping`,
`GetConfig`, `SetConfig`, `RemoveLegacyConfig`, `Restart`) on the same socket, with the failure
in `GetConfig`'s `startup_error`, so the setting at fault can be fixed in Orch.app
([config.md](config.md#when-a-setting-stops-orchd)). `Restart` there exits for the service manager
to start orchd again, as it does by itself after 10 minutes.

Before step 2, `log` output is also teed into an in-memory ring of the last 5000 lines
(`internal/logs`), which `TailLogs` serves. Each line is tagged with a source from its prefix:
a subsystem name (`pr-babysitter: ...`), `qdrant` for the engine's stdout and stderr, `database`
for migration output, `rag` for the embedder, and `orchd` otherwise. Control and ANSI
characters are stripped and lines are capped at 2000 characters.

Shutdown runs in reverse: graceful gRPC stop, remove the socket, stop subsystems in reverse order,
close the workflow backend, the embedder, then the database. Self-update exits through the same
path by cancelling the run context.

### Queued callers

Queued task sessions run as the user too, so orchd attributes each connection to the process that
opened it (`internal/daemon/callers.go`) rather than trusting clients to check `ORCH_TASK_ID`:

- **Peer:** at connect time the server's transport credentials read the peer PID
  (`LOCAL_PEERPID` on macOS, `SO_PEERCRED` on Linux) and walk its parents (`procstat.Parent`, at
  most 256 steps). After the walk orchd checks the PID against the peer's kernel token (D-44,
  `internal/daemon/peer_token*.go`): on macOS the `LOCAL_PEERTOKEN` audit token's PID and PID
  version must match the process now at that PID (`proc_pidinfo` `PROC_PIDUNIQIDENTIFIERINFO`); on
  Linux the `SO_PEERPIDFD` pidfd (kernel 6.5) must still name that PID. A peer that handed its
  socket on and exited, its PID then reused by another process, or whose token cannot be read,
  is not identified: it resolves to no session and no space, and gets a task's limits. A Linux
  kernel before 6.5 has no `SO_PEERPIDFD`, so there no peer is identified and, while spaces are
  configured, every guarded call is refused for want of a pin (fails closed; orch targets macOS,
  D-49). A process descended from orchd is one orchd started: a task session, its MCP
  servers, hooks and shell commands, or a verification run. orchd itself is not its own
  descendant. A walk that fails is retried once; a peer that still cannot be placed, or a call
  without orchd's peer information, is treated as a task. On platforms without peer lookup, and
  for a Linux peer in a PID namespace orchd cannot see (PID 0), only the next signal applies.
- **Identity (for spaces):** `internal/procstat` also reads a process's start time
  (`StartTime`: sysctl `kern.proc.pid` on macOS, to the microsecond; on Linux the start ticks in
  `/proc/<pid>/stat` added to the boot time, which is read once per process so a clock step
  cannot shift it within that process) and working directory (`Cwd`: libproc `proc_pidinfo`
  on macOS; `/proc/<pid>/cwd` on Linux), never through a command. PID plus start time
  (`procstat.Identity`, compared with `Same`) names one process for its life, so a reused PID
  never matches an earlier record. `procstat.NearestAncestor` walks from a PID up through its
  parents (at most 256 steps) and returns the first one a registry callback accepts. Each step
  reads start time and parent in one kernel read, and a parent that started after its child
  (its PID was reused mid-walk) ends the walk with an error. The starting PID is taken on trust:
  a caller with a socket peer PID must confirm that process is still the one that connected.
  Other platforms return `ErrUnsupported`, which the walk reports as not found with no error:
  such a caller has no identity and so gets no space. On an M3 Max one lookup costs about 15 µs
  (start time) or 1.4 µs (cwd), and a full walk to the root about 0.12 ms.
- **Harness:** at connect time orchd also walks the peer's ancestry and records the nearest
  agent harness, its PID and its start time (read at accept, while the caller still runs under
  it; an unreadable start time is a harness error), then walks on and records every harness
  above that one. `procstat.ReadProgram` reads each process's kernel name and, for the user's own
  processes, its executable and arguments: sysctl `kern.proc.pid` and `kern.procargs2` on macOS,
  `/proc/<pid>/comm`, `exe` and `cmdline` on Linux. A process is a harness when its name, its
  executable or one of its first two arguments is `claude` or `codex`, or is under
  `@anthropic-ai/claude-code`, `@openai/codex` or `claude/versions/`. The kernel name alone is
  not enough: npm installs run as `node`, and Claude Code's native installer names its binary
  after the version. The walk is not retried: a session exiting mid-walk would leave a second
  walk with no harness to find. `DiffSpaces`, `ApplySpaces`, `ListSpaces` and `ScanSpaces` use
  it (`refuseNonOperator`).
  They are refused to queued tasks, to any caller inside an agent session, and to a caller whose
  ancestry orchd cannot read, so a session can neither read nor apply the spaces policy it runs
  under. The limits below apply here too: a process that leaves the session's tree is not caught,
  and a harness installed some other way and renamed is not recognised.
- **Report:** `orchdclient` sends the `orch-task-id` metadata when `ORCH_TASK_ID` is set, which
  names the task in the refusal and covers callers outside orchd's process tree.

Unary and stream interceptors allow a queued caller only the RPCs registered with `taskRPC`
([Adding an RPC](#adding-an-rpc)), which read state: `Ping`, `Search`, `ListSources`,
`ListTasks`, `GetTask`, `Status`, `RecommendModel`, `ListPRs`, the GitHub reads
(`GetGitHubIdentity`, `ListGitHubScopes`, `ListGitHubRepos`, `ListGitHubItems`), `TailLogs`,
`GetSystemMetrics`, `ListDocs`, `GetDocument`, `GetDocsSync`, `ListRegisteredSources`,
`ListSettings`, `GetSafetyNet`, the spaces reads `ExplainPlacement`, `GetEnforcement`,
`ListOutboundRules` and `ListToolEvents` (each answers only about what the caller may see), and
`RecordToolEvent`, which a task's tool hooks send. Every other RPC (`Dispatch`, `RateTask`, `RetryTask`, `CancelTask`, `Ingest`, `DeleteSource`,
`SummarizeSession`, the migration calls (`MigrateHybrid`, `DropBackup`, `ReindexKeywords`), the source, docs-sync, GitHub-scope, `RequestGitHubSweep` and `Restart` calls, and any
RPC added later) is refused with `PermissionDenied`, and the refusal is logged. A test fails
when an RPC is in neither list. A queued session's own transcript is still
stored: its session-end hook's `Ingest` and `SummarizeSession` are refused, so the hand-off unit
stores the record and queues the summary from the entry the hook left.

**Limits.** This raises the bar from "unset a variable" to "leave orchd's process tree"; it is
advisory, not a sandbox, because a task runs as the user. `orch config reset` and the `orch docs` commands that
change what is synced refuse inside a task and are denied to its Claude Code sessions, though a task could still
write the settings in `orch.db` itself (as it could edit `config.yaml` before), and can read them. A task can leave the tree in one
command: `launchctl submit`, `open` (a `.command` file or an app), `osascript`, `at` or cron, or
`systemd-run --user` all start a process launchd or systemd owns, and a process whose parent
exits before orchd accepts its connection is reparented the same way. A task can also write the
files orchd reads directly: hand-off entries, `workflows.db` (a retry or reconcile replays a task's input from its history), `orch.db` (the CLI writes routing and the model
registry there, not over the socket) and the Qdrant API key file. The harness sandbox (Codex's,
or Claude Code's permission rules) is the boundary for those. A PID can also be reused between
connect and accept; audit tokens (`LOCAL_PEERTOKEN`) or pidfds would close that.

### Spaces switch

Memory spaces are opt-in. The switch is the setting `spaces.enabled`, which is off by default
([config.md](config.md#spaces-switch)). While it is off, orch works as it did before spaces
(`internal/daemon/spaces_switch.go`, `spaces_off_gate.go`):

- **The engine reports no policy.** `spaces.Engine.SetOff` makes `Current` and
  `CurrentRevision` report none to every reader. Placement, reads, task pins and the guard
  snapshot therefore take the same path as with no policy (INV-10):
  - writes are stored unplaced (`labels_v` 0);
  - every caller reads every collection;
  - the operator is the process tree alone;
  - the snapshot carries `spaces_off` and no policy.
- **Apply is refused** with `spaces.ErrSpacesOff`. The applied revision and every record (revisions, retags, pins, the command log, switches, rules) stay in `orch.db` and `toollog.db`, inert.
- **An interceptor gates the spaces RPCs:**
  - it refuses `ApplySpaces`, `SetEnforcement`, `SetSandboxSetting`, `ChangeOutboundRule`,
    `Relabel`, `PurgeQuarantine` and `RetagSource` with `FailedPrecondition`;
  - it answers `RecordToolEvent`, `PinSession` and `EndSession`, which hooks from an earlier
    install still send, without recording anything;
  - read-only spaces RPCs still answer from the kept records.
- **Checkout settings are taken out.** The checkout settings sync removes orch's entries, as it
  does with no policy.

**Changing it.** The switch changes only through `SetConfig`, and these rules apply:

- `spaces.enabled` must be the only key in the request, and the change must be confirmed.
- The caller must be the operator (`refuseNonOperator`). While a policy is applied, that is
  Orch.app alone.
- orchd applies the change at once and logs it with the caller. A recovery-mode orchd, which
  serves only settings, refuses it.

**Turning it off.** Enforcement stops immediately. orchd rewrites the guard snapshot, nudges
the checkout settings sync, and starts a **merge**: `rag.Service.MergeSpaces` moves every chunk of
every space collection, quarantine included, into the base collection, then drops the emptied
collections. Quarantined content becomes readable again, as it was before spaces.

**Turning it on.** orchd writes `<data>/migrations/spaces-split.json` *before* it stores the
value, then starts a **split**: `SplitSpaces` moves every base chunk whose stored `space` is
neither empty nor `shared` to that space's collection. Until the split ends:

- the engine stays off;
- `SpacesStatus.state` is `turning_on`;
- reads work as they did while off.

Reason: with enforcement on, a Shared read of the base would reach other spaces' chunks that are
still waiting to move. When the split ends, orchd removes the marker, turns the engine on,
rewrites the snapshot, and runs the normal relabel (`relabelAfterSplit`). The relabel places
content written while spaces were off, which is stale (`labels_v` 0); a chunk whose `labels_v`
is current keeps its space.

**Running the moves.**

- **No re-embedding.** Both moves copy payloads and vectors as they are. Every chunk keeps
  `space`, `labels_v` and `origin`.
- **Resumable without a ledger.** Each source is copied, counted, then deleted under the source
  lock, so a stopped run repeats over the same point IDs. A newer write already at the
  destination (later `ingested_at`, another `ingest_hash`) is kept.
- **One at a time.** A move holds the migration lock, so it never runs alongside a hybrid
  migration, a keyword re-index or a relabel. A move that fails runs again after a minute.
- **At startup.** orchd merges while off (one collection listing when there is nothing to do)
  and splits while the marker exists. A switch made while a move runs cancels that move first.
- **During a move.** A search returns one copy of each point (`onePerPoint`), since a source being
  moved is briefly in two collections.
- **Progress.** `SpacesStatus.store_move` carries the move's progress, and `orch status` shows it.

**Upgrade.** A store with no stored `spaces.enabled` reads as on exactly when it has ever applied
a policy, so an upgrade never changes what is enforced. orchd stores that value at startup
(`spacesSwitchAtStart`, logged as `orchd:keep-on`). The operator's "off" is stored as a row
([config.md](config.md#spaces-switch)), so it is kept. A store orchd cannot read keeps spaces on.

### Harness integration switch

The setting `harness.mode` ([config.md](config.md#harness-integration-switch)) turns what sessions
get back from orch off without unwiring any harness (`internal/daemon/harness_switch.go`):

- **Changing it.** Only through `SetConfig`, with `harness.mode` the only key, confirmed, by the
  operator (`refuseNonOperator`; while a policy is applied, Orch.app alone, since the key is
  Sensitive). A recovery-mode orchd can change it too.
- **`off` under a policy is refused** (`FailedPrecondition`), including a policy kept while
  spaces are switched off (`policyApplied`, as for the operator). `off` records nothing, which would
  leave guarded spaces with no enforcement and no command log; `record_only` keeps the log.
- **A policy is applied only while the mode is `on`.** `ApplySpaces` is refused while it is
  `record_only` or `off`, or cannot be read. Reason: disabled, the guard enforces nothing, and
  the mode may have been chosen before any policy existed, when a process tree alone counted as
  the operator (D-71); turned on first, a disabled mode under the policy is Orch.app's alone. The
  check and the switch both run under the config service's lock, so neither can slip between the
  other's check and change. A legacy `config.yaml` import never sets `harness.mode`.
- **The mode file.** orchd writes `<data>/harness_mode` (owner-only, atomic) at startup and
  after every change, so the hooks, which run on every tool call, need not open `orch.db`. A
  write that fails removes the file, so readers fall back to `orch.db` rather than trust an old
  `on`; a store orchd cannot read at startup removes it too.
- **Dispatch.** While the mode is `off`, `Dispatch` is refused (`FailedPrecondition`): a task whose
  session orch neither pins nor records can be neither tracked nor verified. Tasks already
  waiting still start; `orch harness off` lists them first. A store orchd cannot read refuses
  the task too.
- **Accepted risks.** With no policy applied, the operator is a process tree, so an agent that
  detaches a process from its session could switch the mode, as it could any Sensitive setting
  (D-71); `orch status` and the session-free `orch harness` show the mode. An agent that can write
  orch's data directory can plant a mode file saying `on`, which turns output and recording back
  on against the operator's choice but never weakens enforcement; orchd rewrites the file on the
  next change or start.

### Session pins

Each interactive session is pinned once, at SessionStart (SP-010, INV-05). The pin is a row in
`session_pins`: session ID, harness (`claude`/`codex`), the harness process's PID and start
time, the first directory, its main checkout (from the git layout, not a command), the space a
session started there writes to, the applied spaces revision, `pinned_at`, `ended_at` and
`inherited_from`, plus `resumed_at`. The space, first directory, main checkout and revision
never change after the insert; a resume moves the pin to its new harness process (below), and
`ended_at` records the end. A pin stays after its session ends so the command log's retention
can count from `ended_at` (SP-015).

`PinSession` takes only the session ID, the hook's `cwd`, `parent_session_id` and the
SessionStart `source` (`startup`, `resume`, `clear`, `compact`). The harness
and its PID come from the connection's process tree (above), so a caller cannot name another
process; a caller outside a harness, one orchd could not walk, or one whose harness has exited
since it connected (its PID now has another start time) is refused (`PermissionDenied`).
orchd decides, in order, holding one lock so two hooks cannot both create a pin:

1. The session already has a pin: it is returned unchanged. Only the harness process it names
   gets it; any other caller is refused (`PermissionDenied`), unless `source` is `resume`
   (SP-017). A resume in a new harness process moves the pin there: `harness_pid` and
   `harness_started` become the new process's, `ended_at` is cleared and `resumed_at` set, and
   the space, first directory and revision stay (INV-05). It is refused while the old process
   still runs the session (not ended and alive, `PermissionDenied`), from another harness
   program (`PermissionDenied`), and to any harness that could not take a new pin of its own
   (`FailedPrecondition`): one that already holds a pin or runs inside another session, an
   orphan, or one older than 5 minutes. The new process's own working directory must then place
   into the pin's space (`FailedPrecondition` otherwise), so a resume never widens what a process
   reads. orchd cannot tell a real in-process `/resume` from an agent calling `PinSession` itself
   to take a dead session of its space, so a harness holding a pin cannot resume another
   process's session; its events stay in its own pin's chain. A resume in the pin's own process
   only clears `ended_at`.
2. `parent_session_id` is set (a subagent): it gets a copy of the parent's pin, and its own
   `cwd` is ignored. The parent must be pinned (`FailedPrecondition`) and pinned to the
   caller's harness process (`PermissionDenied`).
3. The harness process already holds a pin, ended or not: the new session copies its earliest
   one. Claude Code's `/clear` starts a new session ID in the same process, so it keeps the
   process's space.
4. The caller's harness runs inside another harness (an agent started `claude` in another
   directory, or ran any program named `claude`): it copies the nearest outer harness's pin,
   ignoring its own `cwd`, and gets none (`FailedPrecondition`) when no outer harness is pinned.
   Only a harness with no harness above it takes a new pin.
5. Otherwise a new pin, refused (`FailedPrecondition`) to a harness whose parent is launchd or
   init: one command can detach a process named `claude` from the session (a backgrounded
   subshell that exits), leaving it with no harness above it. A new pin is also only taken within
   5 minutes of the harness process starting
   (`FailedPrecondition` after), since SessionStart fires as it starts and an agent might later
   move the harness's own working directory. `cwd` must be absolute and, with symlinks resolved, equal the harness
   process's own working directory as the kernel reports it (`FailedPrecondition` otherwise),
   so a process inside a harness that started without a pin (hooks not yet installed, orchd
   down at SessionStart) cannot choose its space. The space is the `SystemSession` placement of
   that directory under the applied policy: `""` with no policy (INV-10), `quarantine` when the
   applied revision does not verify. Placement runs to its own 10 s deadline, so a hook that
   gives up waiting does not cost the session its pin.

`EndSession` sets `ended_at` once (a repeat returns the first time); only the pinned harness
process may call it, and an unknown session is `NotFound`. Session IDs must match
`^[A-Za-z0-9_-]{1,128}$` (`InvalidArgument`). Both RPCs are refused to queued tasks, whose
identity comes from their task record (SP-011).

<a id="task-pins"></a>**Task pins (SP-029, INV-09).** A queued task runs pinned to the space its
dispatch recorded (D-46), but orchd pins it, not its hooks: the runner tells orchd each time a
run changes (`agentrun.Runner.OnLive`), and once the run's agent process has started
(`internal/daemon/task_pins.go`) orchd records a pin for the run's session ID (the task's own,
`agentrun.SessionID`; a resumed Codex run's thread) with that process, the run's directory, the
recorded space and the applied revision, with `inherited_from` set to `task:<id>`, and writes its
guard pin file (or removes a stale one it cannot write). A task with no recorded space, or one the
applied policy does not have or makes public, is pinned to `quarantine`. While spaces are
configured, `PinSession` refuses a new pin under an ID shaped like a task's (a version 5 UUID,
which harnesses never generate) (`PermissionDenied`), since any harness may call it with any ID
and a pin taken before the task starts would place the task's records, and judge its calls, in
that harness's space. Once the task holds the pin, `PinSession` from another process is refused as
pinned elsewhere; a resume follows the usual rule (same space only). The task's pin replaces a
pin in another space found under its ID (one taken before this check, or a Codex thread resumed by
hand), and a run of the same task restarted in the same space takes it over. A pin under a task's
session ID that does not name a task (taken before this check) is not trusted: the session's
records are quarantined and no guard pin file is written for it (the file sync re-reads each pin
under the registry's lock, so it never writes back a pin a task replaced). Replay trusts a task's
pin only when it names that task. One cost: resuming by hand the session of a task that ran
before spaces were configured is refused, since that task never got a pin. The pin decides where the task's transcript,
record and summary are placed and the guard's verdicts on its calls; the task's own RPCs still
resolve to the task (its reads and client writes use the recorded space directly). With no
policy configured nothing is pinned (INV-10). A fresh Codex run learns its thread only when it
ends, so it gets no pin: its records are quarantined and the enforcing guard refuses its calls.

Refusals name no process to the caller; orchd logs why.

**Limits.** Harnesses are recognised by name, executable or first arguments, all of which a
process can choose (`exec -a claude`). The orphan check looks only at the harness's own parent,
so a single command in a session can still take a new pin in another directory: a backgrounded
subshell that exits leaves a shell that stays alive under launchd, and that shell starts a
process named `claude` there (`( cd /other && sh -c 'exec -a claude …; true' & )`). Opening a
`.command` file in Terminal, `osascript` or `launchctl submit` do the same, and on Linux so does
an orphan adopted by a subreaper rather than init. Ancestry alone cannot tell these from a real
session (tmux's server also runs under launchd). Memory reads by a pin's space (SP-025) rely on
the pre-tool guard to stop a session from starting such a process (D-38). The enforcing guard
(SP-041) refuses such a launch only when its command names another job's folder; one in a folder
of no space, or hidden in an opaque command under `block-other-jobs`, still runs (RC-101), and a
pin it takes then reads its own folder's space (see [reading memory by
space](#reading-memory-by-space)). Any process in a session can
end that session's pin early; retention (SP-015) still keeps a live process's log, and a
resume in the same process clears the end. The detached fake harness above can also resume a
dead or ended session of any space whose directory it starts in, and then write that session's
command log, unless the guard refuses its launch (above). Codex sessions are pinned the same way:
orch's Codex install registers SessionStart and SessionEnd too (every Claude Code event but
`CwdChanged`, `internal/install/codex.go`), and Codex runs them only once the user trusts its
hooks. Gemini CLI sessions are never pinned (D-20). SP-011 (below) resolves callers from these rows, and
[session liveness](#session-liveness) follows their processes.

### Session liveness

Whether a pinned session still runs comes from the kernel, never from hook events (SP-017;
`internal/daemon/liveness.go`): its harness PID must exist with the start time the pin
recorded. A PID the kernel gave to another process has another start time, so a pin never
follows it. A sweep runs when orchd starts and every 60 s (and before each `ListSessions`); it
sets `ended_at` to the time it noticed on every pin not yet ended whose process is gone or
unreadable, and writes the session's [command log](#command-log) end record as SessionEnd
would. It also sets `exited_at` (migration `0027`), the time it noticed the process gone, on those
pins and on pins SessionEnd ended earlier whose process has since exited; retention counts from
it. A resume clears it with `ended_at`. The sessions of one harness process are read once per sweep; a sweep of 50 pins takes
about 1 ms.

A session's state, computed when listed:

| State | Meaning |
|---|---|
| `active` | the harness process runs and the session's last activity was under 30 minutes ago |
| `idle` | the process runs with no activity for 30 minutes or more, however long (a session left open for a week stays idle) |
| `ended` | SessionEnd came, or the process is gone or its PID reused |
| `unpinned` | a running `claude`, `codex` or `gemini` process holding no pin not yet ended, e.g. started before the hooks were installed or whose `PinSession` failed |

Last activity is the latest of `pinned_at`, `resumed_at` and the session's last tool event in
the command log (the hook events orchd records per session); with the log off it is the pin's
own times. Unpinned processes come from the process table (`procstat.Processes`, one sysctl;
none outside macOS), matched by kernel name as `procstat.FindByName` does. A process named
`node`, `bun`, `deno` or for a version number (Claude Code's native binary) is matched by its
program, as [caller resolution](#queued-callers) does. An unpinned process's row carries its
[command log](#command-log) chain's tool-event count, refusals and last event (SP-073, D-36);
with `all` the operator also sees the chains of unpinned processes that have since exited
(`ended`) or been pinned (`unpinned`, the events from before the pin). Read one with
`orch spaces log process:<pid>`. The liveness sweep also ends and anchors the chain of every
unpinned process that has exited.

`ListSessions` (all → sessions) returns, per row, the harness, session ID, PID, space, pinned
directory, state, last activity, tool-event count, refusals (events whose decision is
`refused`, which only the enforcing guard SP-041 writes) and `ended_at`, newest activity first.
Ended sessions appear only with `all`. The operator sees every pin and every unpinned process;
a session's caller sees only its own row (the pin caller resolution names, RC-27); any other
caller gets an empty list, and queued tasks are refused. A process an agent detaches from its
session resolves as the operator (RC-26) and so sees every space and directory here, as with
other operator reads. Pins are not capped per process or pruned, so the sweep and the list read
every pin (RC-50); [retention](#command-log) deletes command-log records but keeps the pins, whose
`ended_at` it counts from.

### Caller sessions

Every RPC learns whom it serves before its handler runs (SP-011, INV-02, INV-05;
`internal/daemon/caller_session.go`). A unary and a stream interceptor, after the queued-caller
guard, attach one of four results to the call's context:

- **task:** a process orchd started, or a client that reports `orch-task-id`. Its record (the
  live run: task ID, directory, session) comes only from the process tree: orchd's own child on
  the caller's path, with the PID and start time read at accept, must be a running task's agent
  CLI, whose start time the runner reads when the CLI starts. Matching the start time matters
  because a process that escaped a finished task can keep its connection until a later task's
  CLI reuses the PID; an unreadable start time matches no run. A reported task ID only marks the
  caller as a task, which narrows it; it never selects a record.
  A spawned process that is no task's agent (a verification run) is a task with no record.
- **operator:** identified, not started by orchd, and with no agent harness above it.
- **session:** the nearest harness at or above the caller, among the ones recorded at accept
  (the caller's harness, then each harness above it), that holds a pin, matched by PID and the
  start time read at accept. The pin is that process's current one: its latest pin not ended,
  else its latest. All pins of one process share a space (the process took its first pin and
  copied it for every later session, subagents and `/clear` included), so the resolved session
  ID means "a session of this harness process", not necessarily the caller's own; nothing may key
  per-session data on it without telling those apart. A harness an agent started without a pin
  resolves to the pinned session above it.
- **none:** everything else: no peer information, an ancestry orchd could not read, a platform
  without peer lookup or start times, a harness no session has pinned (also when its PID was
  reused by a later process), or a pin store that cannot be read (logged). Once spaces are
  enforced such a caller reads only public content.

Nothing in a request takes part, so an agent that runs `cd elsewhere && orch search` (or sends
another `cwd`) resolves to its own session. Each connection caches its task once found, and a pin
once found on its nearest harness. A pin found on an outer harness, and a miss, are looked up
again on the next call, since an MCP server can connect before its session's SessionStart hook
pins it, and a nested harness may pin itself after the connection opened. Lookups run outside
the connection's lock. Resolving a new connection, including
orchd's walk of the real process table at accept, measured p50 0.57 ms and p99 0.79 ms on an M3
Max (`TestResolveCost`, 1000 connections, 300 other pins in the store); the pin lookup alone is
p99 about 0.05 ms, so the walk dominates, and a cached call costs about 0.1 µs. A shared Linux CI
runner testing other packages in parallel measured p99 6.5 ms, so the test holds the 5 ms bound
only on macOS. The recovery server resolves nothing, so every call there is `none`.

The result decides what the caller's memory reads see ([reading memory by
space](#reading-memory-by-space)). Since SP-041 the connection's peer PID is checked against its
kernel token (see [queued callers](#queued-callers)), so a peer that hands its socket to a child
and exits cannot be resolved to whatever process reuses its PID; it gets no space.

### Operator evidence

Under a spaces policy a process tree is no evidence of the user: a process an agent detaches from
its session has no harness above it, and it can give itself a terminal of its own (a
pseudo-terminal from `script`, Python's `pty` or `tmux new -d`). So while a policy with spaces is
applied, or the applied one does not verify, only **Orch.app** is the operator (D-71, settling
RC-705 to RC-707; `internal/daemon/operator_evidence.go`). An operator result without that
evidence reads public memory only and gets a queued task's limits: the resolver interceptor
refuses it every RPC in `operatorActions` before the handler runs (`refuseUnproven`), and
`refuseNonOperator` refuses it too (applying or diffing the policy, the enforcement and sandbox
switches, outbound rules, relabel, the command log, settings, ingest, dispatch and the rest).
Interactive sessions keep what they could call before. With no policy applied, the process tree
alone is the operator, as before spaces (INV-10). Under a policy a terminal becomes the operator
only through an [unlock confirmed in Orch.app](#operator-unlock) (SP-077); without one, the CLI's
operator commands are refused and Orch.app is the way to run them.

Interactive sessions keep `Ingest`, `Dispatch` and the task RPCs (`ListTasks`, `GetTask`,
`WatchTasks`, `RateTask`, `RetryTask`, `CancelTask`), but some settings are the operator's alone
while a policy is applied (D-74, settling RC-710; `internal/daemon/policy_operator.go`). The
resolver interceptor refuses these to every caller except Orch.app (a terminal under an
[unlock](#operator-unlock) included, D-78), interactive harness sessions (pinned or not) and
queued tasks included, before the handler runs,
and logs each refusal with the RPC and the caller's kind and ID (`refuseSettings`):

| RPC | Operator-only under a policy |
| --- | --- |
| `SetConfig` | when the request sets a `Sensitive` key (`internal/config/schema.go`); other keys stay open to sessions |
| `SetSettingEnabled`, `AddSetting`, `RemoveSetting` | always (Claude Code, cc-safety-net, instruction, subagent and skill settings) |
| `InstallSafetyNet` | always |
| `Restart` | always |
| `LandPR`, `UndoPRLanding`, `DiscardPRLanding` | always |
| `PurgeDocs` | always (D-77) |

`DeleteSource` stays open to sessions, but under a policy a session deletes only from its own
space ([records by space](#records-by-space), D-77).

The policy is read only for these RPCs, so other calls from sessions cost nothing more. With no
policy applied every RPC behaves as before (INV-10). Refused to sessions with or without a policy,
through `refuseNonOperator`, are the spaces policy RPCs (diff, apply, list, scan and replay), the
enforcement and sandbox switches, outbound rule changes, relabel, retag and the command log
verification and summary.

orchd recognizes Orch.app by its code signature (RC-706; `appsig_darwin.go`, macOS with cgo).
The check runs the first time a call on a connection needs evidence, while a policy is applied,
and its answer is kept for the connection. Other builds recognize no app, so under a policy no
caller is the operator there; the policy can then be changed only by editing `orch.db` with orchd
stopped. Through the socket's audit token, so a reused PID cannot pass,
the caller's running code must meet the requirement `identifier "com.willesq.orch"`, carry the
hardened runtime flag (which keeps `DYLD_*` libraries and debuggers out), and run from the
installed bundle: `/Applications/Orch.app` or `~/Applications/Orch.app`, whichever one exists
(with both present neither counts, since one may be planted). That bundle on disk must meet the
same requirement, and its code directory hash must equal the running code's, so a signed copy
elsewhere, a program named `Orch`, and an app whose bundle changed after it started all fail.
`build-app.sh` signs ad-hoc builds with the hardened runtime too; an Orch.app built before that
change is not recognized until it is reinstalled (`make app-install`). When an Orch.app is refused
(installed twice, built without the hardened runtime, changed on disk after it started), orchd's
log says why, once per connection. Accepted risk: an ad-hoc
signature names no signer, so a process that can write the install folder can put its own
bundle with that identifier there, which is replacing the app the user opens.

The recovery server (settings only) resolves callers without session pins, so a harness caller
there is no session; while a policy is applied it holds the same Orch.app rule, the settings
refusals above included.

### Operator unlock

`orch spaces unlock --for <duration>` (SP-077, D-71; `internal/daemon/unlock.go` and
`unlock_rpc.go`) is how a terminal becomes the operator while a policy is applied, for example to
run `orch rag relabel`. Its evidence is `operatorBy = "unlock"`, which every check that accepts
Orch.app's evidence accepts too (reads of every space, `refuseNonOperator`, `refuseUnproven`,
dispatch placement), with two exceptions. Confirming or listing unlocks stays Orch.app's alone
(`refuseNonApp`). And RPCs that weaken protection stay Orch.app's alone even under an unlock (D-78,
settling RC-1150; `unlock_scope.go`, `refuseUnlocked` in the resolver interceptor): `ApplySpaces`,
`SetEnforcement` to a relaxing state (off, or the guard's log) or, in the handler, to any state
looser than the layer's current one or than the state its running timer reverts to (the guard
from strict back to block-other-jobs; checked under the switches' lock), `SetSandboxSetting`,
`ChangeOutboundRule`, `SetSpaceTerms` (SP-053) and SP-078's settings RPCs below. Reason: those changes outlast the unlock,
so a mistaken confirmation must not leave a weaker policy behind. Reads of every space, relabel,
retag, diff, tightening a switch and the other operator commands stay open to the unlocked
terminal.

1. **Request.** `RequestUnlock{for_seconds}` (1 s to 60 min) is accepted only from a caller that
   resolves as the operator by process tree: no harness above it and not started by orchd
   (`refuseQueued` and the caller kind refuse tasks, sessions and harness descendants), and only
   while a policy is applied (with none, a terminal is the operator already). `refuseUnproven`
   lets `RequestUnlock`, `ProveUnlock` and `Lock` through for such a caller (`unlockCallable`).
   orchd records the requester by PID and start time, its command line (each argument quoted when
   needed), its executable, its controlling terminal (`procstat.TTY`, e.g. `ttys003`, which the
   CLI prints too) and its parents' programs (bounded, with control, separator and invisible
   format characters replaced), then checks that the PID still names the process that
   opened the connection (`livePeer`, see below), and holds the call open. Nothing is granted
   while it waits. At most 4 requests wait at once (one per process), and at most 6 are accepted
   a minute.
2. **Confirm.** Orch.app lists requests with `ListUnlocks` and answers with `ConfirmUnlock{id,
   allow}`; both are refused to every caller but Orch.app recognized by its code signature
   ([operator evidence](#operator-evidence)), including an unlocked terminal. The app asks for
   Touch ID or the login password before it confirms (LocalAuthentication's device-owner
   policy, with a prompt naming only the duration and PID), so a program driving its buttons
   through Accessibility cannot confirm (RC-711). Denying needs no authentication. A request ends
   unconfirmed when denied, after 2 minutes, when its caller gives up (Ctrl-C, even as it is
   confirmed), or when Orch.app locks it; `RequestUnlock` then fails.
3. **Prove.** A confirmed request is not yet an unlock. orchd makes up a code (`NNN-NNN`) that
   only Orch.app receives (in `ListUnlocks`), and `RequestUnlock` returns to the terminal without
   it. The user types the code into the terminal, and the CLI sends it with
   `ProveUnlock{id, code}` from the requesting process (the same PID and start time, its
   connection checked with `livePeer`). A match within 2 minutes grants the unlock; a third wrong
   code drops the request. Reason: the terminal is not a channel orchd can trust, since any
   process of the user can write to it, so the proof flows from the app, which only the user
   sees, to the terminal; a request an agent filed at the same time, even if confirmed by
   mistake, never receives its code.
4. **Grant.** At every call the resolver gives `operatorBy = "unlock"` to a caller resolved as
   the operator by process tree whose process, or an ancestor, is the requester of an unlock in
   force, matched by PID and start time. Because the walk starts from the connection's PID at
   call time, orchd then checks again, against the socket's kernel token, that this PID still
   names the process that opened the connection (`livePeer`, D-44): a connection handed on by a
   process that exited does not inherit the unlock of whatever process reuses its PID. A
   descendant inside an agent harness never resolves as the operator, and its first call (a
   session's hooks and MCP servers connect as it starts) ends every unlock above its harness
   (`endUnder`; only while the harness orchd identified at accept still runs), so an agent
   started in an unlocked shell cannot drive that shell. A process an agent detaches is
   reparented to launchd and leaves the tree. At most 8 unlocks are in force.
5. **End.** An unlock ends at its duration, when its requesting process exits (its descendants
   are then reparented and no longer covered), when `Lock` ends it, when an agent harness calls
   from under it, or with orchd (unlocks are kept in memory only). `Lock{id}` from Orch.app ends
   the one named or, with no id, every unlock (pending, confirmed or in force); from a terminal it
   ends only the unlocks covering the caller. The CLI runs `$SHELL` (or the command after `--`)
   as its child once granted and calls `Lock` when it exits.

orchd logs each request (with the PID, never the command line), confirmation, denial, refused
code, grant and lock, and its refusals at most once a second. Accepted risks (RC-1151): the user's
choice of which request to confirm is the gate. A process an agent detached, or a terminal window
an agent opened through the terminal app's scripting, can ask for an unlock at the same time as
the user; the rows differ by terminal, process, executable and parents, all read from the kernel.
If the user confirms the agent's row, the agent can print a fake code prompt into the user's
terminal (any process of the user can write to and read from it, and nothing else reads it while
`orch` waits for Orch.app) and prove its own request with what the user types, so the user should
check that the row's terminal is theirs (the terminal app can show its tty name in the window
title); requests
held open or filed six a minute keep the user's own request out; an unlocked shell is as trusted
as anything that can type into it (the one-command form narrows this), and the unlock ends on an
agent's first call only when that harness connects to orchd (its orch hooks or MCP server); a
stream opened while unlocked (`WatchTasks`) keeps the caller it resolved to; and only the
harnesses orch knows (Claude Code, Codex) are told apart from a terminal.

### Reading memory by space

Every memory read path applies the caller's readable spaces inside orchd (SP-025, INV-01,
INV-02; `internal/daemon/readscope.go`): `Search`, `ListSources`, `ListCollections`,
`BrowseChunks`, `GetDocument` and `ListDocs`, and so every client built on them (`rag_search`,
`rag_list_sources`, auto-RAG, session recall, `orch rag collections`, `orch rag browse`, Orch.app's
Memory view and `orch rag why`, whose `--cwd` only picks project tags). `readScope` decides, per call:

- **No policy with spaces** (none applied, or no engine): every collection, as before (INV-10).
- **The applied revision does not verify:** nothing.
- **Memory filtering switched off** (SP-070): every collection, and the response is logged as
  `<RPC> for <caller>: not enforced (memory filtering is switched off)`.
- **Orch.app** ([operator evidence](#operator-evidence)), or a terminal under a confirmed
  [unlock](#operator-unlock): every collection, quarantine and the base's unplaced chunks
  included, as before spaces.
- **A session:** its pin's space, every public space and the private spaces it lists
  (`spaces.Resolved.CanRead`; D-16). A pin is taken only by a harness in its own session's tree
  or, for a new session, a harness started from a shell (an orphaned harness gets none), so a
  session started through the guard reads no more than its original session (D-38).
- **A queued task:** what the space recorded when it was dispatched reads (D-46). `Dispatch`
  records the dispatching session's pin, or for Orch.app (or, with no policy, the operator) the placement of the
  task's directory as a session there would get it (quarantine for a scratch directory). A PR
  review task orchd dispatches records its PR owner's space (quarantine, so public memory only,
  for an owner no space binds; SP-026). Any other dispatcher, and tasks dispatched before SP-025,
  record none. The
  space travels in the task's durable workflow input (`AgentTaskInput.Space`) to the live run
  the resolver finds, and a task's client writes are placed in it too.
- **Anyone else** (an unpinned harness, an unidentified process, the operator when it is not Orch.app,
  a task orchd does not track, a pin whose space the policy does not name): public spaces only.

Request fields (tags, `source_uri`, scope, a URI prefix, `collections`, `cwd`) only narrow within
those spaces: a collection name outside them is ignored, never read.
`GetDocument` answers `NotFound` for a source held only in a space the caller cannot read, as for
one that does not exist. `ListDocs` lists the stored docs of the caller's spaces, the owners and
repos those docs are in, and owners whose GitHub org is bound to a readable space with all their
repos; an owner listed for only some of its repos loses its own error, and the sync progress is
returned only for an owner that is listed. For a filtered reader a
store failure answers `Unavailable` without the store's error (which names collections, and so
spaces), and the detail goes to orchd's log; others get the error as before.

Chat direct messages are left out of every one of these reads, for every caller, the operator
included (SP-060). Only `SearchDirectMessages` (`orch search --direct-messages`) keeps them, and
only the operator may call it: queued tasks (D-19) and interactive sessions are refused. While a
spaces policy is applied that is Orch.app, whose Memory → Direct messages view calls it (D-81,
SP-083); with no policy, also a terminal outside any agent session. `SearchDirectMessages` is not
among the RPCs [an unlock](#operator-unlock) keeps from a terminal, so an unlocked terminal can call
it too, although D-81 meant DM search for Orch.app alone. See [memory.md](memory.md#chat-feeds).

Each search hit names the space its chunk is stored in (`SearchHit.space`, from the payload's
`space`, SP-083), and a chat hit its tenant (`SearchHit.tenant`,
`<system>:<tenant>` from the stored origin). Both are what was stored, not where the content would
be placed now. A hit is returned only when the caller reads its space (INV-01), so the space named
is always one the caller reads. With no policy applied, or with spaces off, `space` is empty,
though chunks are stamped `shared`.

Every RPC has an entry in `readSpaceDecisions` (`internal/daemon/readspaces_registry.go`,
SP-025.2; registered beside its handler, see [Adding an RPC](#adding-an-rpc)): `filtered` (the six above and `SearchDirectMessages`), `operator` (refused to every caller but the operator),
`own` (the caller's own data or public content), `records` (orch records other than memory,
[kept by space](#records-by-space)) or `none`. A test fails for an RPC with no entry, as for one
missing from `taskCallable` and `operatorActions`.

### Records by space

orch records other than memory are kept within the same readable spaces (SP-026, INV-01;
`internal/daemon/records_scope.go`). `recordScope` is `readScope` for these RPCs, except that
Orch.app reads every record without a log line while memory filtering is switched off (the app
polls them). Each record's space is decided by orchd, never by a request field:

- **PRs and GitHub items** (`ListPRs`, `ListGitHubItems`, `GetPRDetail`, `ListPRReviews`, PR
  landings): the space the repo's owner is bound to under the applied policy, matched as GitHub
  matches logins; an owner no space binds is quarantine, the operator's alone. Fork parents play
  no part. `GetPRDetail` answers `NotFound` before the detail cache (keyed by URL, RC-351) is read
  or filled. The babysitter also stamps each cached item with that space each sweep (`prs.PR.Space`,
  `prs.Watch.Space`), and its events carry it.
- **Tasks** (`ListTasks`, `GetTask`, `WatchTasks`, `GetTaskActivity`, landings): the space the
  task recorded at dispatch, read from its durable workflow input (`queue.Runs.RecordedInput`,
  which also reads a waiting task's start event from the backend's pending queue). A task with
  no space (dispatched before SP-025, or by a caller orchd does not track) is the operator's
  alone. Another space's task reads as one that does not exist (`GetTask` found false, empty
  activity). `ListTasks` applies its limit before the filter, so a caller may get fewer.
  `RetryTask`, `CancelTask` and `RateTask` need the caller to act in the task's own space (a
  session's pin or a task's recorded space), not just read it (RC-708); others get the
  `no such task` answer a missing task gets.
- **GitHub and docs registries** (RC-700): `GetGitHubIdentity` keeps the orgs and teams of the
  caller's spaces; `ListGitHubScopes`, `ListDocsOwners` keep their owners; `ListGitHubRepos`
  and `ListDocsOwnerRepos` answer `NotFound` for another space's owner; `GetDocsSync` reads as
  idle while another space's owner syncs. `ListRegisteredSources` records no space, so under a
  policy it is empty for everyone but the operator, and `TailLogs` (whose lines name source URIs
  and filtered readers' store errors) is refused to them.
- **Review watches** (`WatchPRReview`, `SetPRReviewUpdateInPlace`, `StopPRReview`): a watch
  dispatches a task that reads the PR owner's space with the caller's instructions, and the
  answer carries the review's report, so only a caller acting in that space (a session's pin or
  a task's recorded space) or the operator may start, change or stop one; others are told the PR
  does not exist. `SyncDocs` answers for another space's owner as for one not registered, and its
  progress and busy message name no owner, repo or counts of another space's sync.
  `SaveDocsOwner`, `RemoveDocsOwner` and `SetGitHubScope` change an owner only from its space
  (others are told it is not registered, or not the user's), and under a policy a
  `RemoveDocsOwner` purge, like `PurgeDocs`, is Orch.app's alone (D-77).
- **Ingest** (RC-701): a caller that does not read the space holding a synced copy gets the
  refusal any other space's copy gets, not which sync keeps it.
- **DeleteSource** (D-77): under a policy a session deletes a source only from its own space's
  collection (`rag.Service.DeleteSourceIn`), and is told only that count, so it neither deletes
  nor learns of another space's copy. A caller with no space of its own, or pinned to quarantine,
  is refused; Orch.app deletes from every space. `PurgeDocs` is Orch.app's alone.

Quarantine holds what no space could place, so a session pinned to it (one started outside every
root) reads none of it and cannot retry, cancel, rate, watch or delete in it. A task's space is
cached for orchd's life once found, since it is fixed at dispatch.

With no policy, or memory filtering switched off, every caller sees every record (INV-10): the
[memory filtering switch](#enforcement-switches) governs these records too, and has no separate
layer for them.
`GetConfig` and `ListSettings` are not filtered (RC-1250). The CLI commands that read orch's
files directly (`orch docs list`, `orch docs owners list`, `orch docs status`, `orch prs`) show,
under a policy, only what orchd's `ListDocs` and `ListPRs` list for the caller, and fail when
orchd does not answer; the files themselves stay readable by any process of the user, which the
OS sandbox layer bounds (RC-302).

`Search` also says what it searched (SP-031; `internal/daemon/searchscope.go`), for `orch rag
why`: `caller_space` (the session's pin or the queued task's recorded space; empty for anyone
else), `scoped` (false when every collection was read) and `collections`, the collections read.
A filtered reader's collections are only its readable spaces' own; an unscoped search under a
policy (memory filtering switched off) lists them only for Orch.app, since every collection's
name holds a space's.

A filtered read sees only chunks labelled under the applied revision (INV-08;
[memory.md](memory.md#spaces)), so after a new apply sessions and tasks read nothing placed
earlier until `orch rag relabel` (SP-027) runs. Chunks stored before SP-024 stay in the base,
which only the operator and unfiltered reads see (RC-355).

### Spaces counts

`Status` carries `SpacesStatus.counts` (SP-031; `internal/daemon/spacecounts.go`) while a policy
with spaces is applied: each collection's chunks and how many are not labelled by the applied
revision (`rag.CountSpaces`, two exact Qdrant counts per collection), and the live sessions
pinned to quarantine whose first folder places as a conflict under the applied policy (at most
50 are placed again; a pin does not record why it went to quarantine, RC-502). The counts are
taken at most once per 30 s per revision, with a 3 s limit, and a failed count is not retried
until that time ends (a count that runs out of time, conflicts included, is a failure, never a
partial answer); the caller then gets a fixed error, the detail going to orchd's log
(RC-350). Each caller gets them narrowed by `readableBy`: Orch.app every policy space, the
totals over every collection (unplaced content and quarantine included) and the conflicts;
anyone else only the spaces it reads, totals over those, and no conflicts. Quarantine's own
counts are SP-028's `SpacesStatus.quarantine`.

### Command log

orchd stores every event the [tool hooks](hooks.md#tool-hooks) hand to `RecordToolEvent`
(spaces SP-014, D-04, D-17; `internal/toollog`, `internal/daemon/toollog.go`). It is never indexed
into RAG (INV-12): the log package imports only the standard library, SQLite and `redact`, and
`TestCommandLogNeverReachesRAG` type-checks the repository and fails if any function reachable
by calls from the code that takes, stores or reads tool events (`internal/toollog`,
`internal/daemon/toollog.go`, `toollog_read.go`, `toollog_anchors.go`, `toollog_chains.go`,
`toolevents.go`) calls `IngestText`, `Upsert` or `Ingest`, or if
any function both touches the log and calls one. A call through an interface may reach any
method of that name; calls through function values are not followed.

- **Where:** `toollog.db` in the data directory, a SQLite file of its own apart from `orch.db`
  (D-29), created mode 0600; SQLite gives its `-wal` and `-shm` files the same mode, and an older
  wider file is tightened at open. A symlink or anything but a regular file at that path is
  refused, and the log is then off (orchd logs why and counts and drops events as before).
- **Whose:** each record belongs to one chain, keyed by the [caller orchd
  resolved](#caller-sessions): a session's pin, a queued task's ID (`task:<id>`, D-31), or a
  harness process that holds no pin (`process:<pid>-<start>`, D-36). The
  `session_id` a hook sends is kept as `claimed_session`; it chooses the chain only when that
  session is pinned to the same harness process as the caller's pin (an earlier session of the
  process, before `/clear`), so a hook cannot write into another process's chain. That check
  reads `orch.db`, so it runs on the log's writer, never on the hook's RPC; dropped events are
  resolved the same way, so their gap lands in the chain that lost them. A hook whose nearest
  harness process holds no pin (started before the hooks were installed, or one whose
  SessionStart pin failed) logs into a chain keyed by that process: its PID and its start time in
  unix nanoseconds, so a reused PID starts a new chain (SP-073, D-36). Its events share that
  process's quota, its `claimed_session` is kept as evidence only, and a session pinned in the
  process later writes and reads its own chain, never the process's. At most 8 unpinned processes
  have a chain open at once (`maxProcessChains`, counted again from the file at open): a running
  chain is never expired nor cut for the total cap, and any process named like a harness counts,
  so without the bound a local process could grow the log without limit. Events of further
  processes are dropped and counted (logged by the next liveness sweep) until one exits or is
  pinned: the liveness sweep also ends the chain of a process that has since been pinned, whose
  sessions log in their own chains from then on. Events from the operator,
  from a task orchd cannot find, or from a caller under no harness are counted by caller kind
  and not stored (RC-29): they have no owner, and storing them would let any local process
  grow the log.
- **What:** per record `seq`, `ts` (when orchd took it) and the hook's `hook_at`, `kind`
  (`event`, `gap` or `end`), harness, event, tool, tool_use_id, agent_id, agent_type, cwd,
  old/new cwd, `targets` (the JSON of [`spaces.Targets`](hooks.md#tool-call-targets)), the
  command, the input size, `decision`, `rule`, `policy_rev` (the applied spaces revision),
  `rules_rev` (the [outbound rules](#outbound-rules) revision orchd applied when the event
  arrived, D-66; 0 for the baseline, and left out of a record's hashed JSON when 0, so records
  stored before it keep their hashes) and the hashes. The command is a shell tool's command (an argv list joined with spaces) or any
  other tool's input, credential-redacted with `redact.RedactCommand` (the rules RAG ingestion
  uses plus command-log-only ones that prefer losing text to keeping a secret: any `login -p`
  or `--password` value, quoted or not, an unquoted YAML `password:` ending its line, a private
  key with no END line; pattern-based, so best-effort) and then capped at 2 KB with a
  `…[truncated N bytes]` marker. Every other text field is redacted and capped at 4 KiB; targets
  over 16 KiB are stored as opaque. Redaction reads at most twice the cap plus 4 KiB of a field,
  so a secret the cut passes through is still found and a 1 MiB input costs little. Text is made
  valid UTF-8 (invalid bytes become U+FFFD) before it is stored and hashed. The decision is the
  one the hook's [enforcing guard](hooks.md#enforcing-guard) reports (SP-041): `refused` or
  `allowed` with its rule id when it enforced; otherwise `logged`, with `rule` holding the
  verdict it would have given (`would refuse (<rule>)`, `would allow (<rule>)`, RC-86). While
  the guard's [enforcement switch](#enforcement-switches) is `off` the decision is `not
  enforced`. An event from a hook that sent no decision stays `logged`. The decision is the
  hook's report: a caller can only write to the chain orchd resolved for it, and a rule that is
  not a rule id is stored as `unknown`. Logging never stops: every switch state stores every event. `RecordToolEvent` refuses an event whose fields
  other than `tool_input` exceed 4 KiB, or that carries protobuf fields orchd does not know.
- **Off the hook's path:** `RecordToolEvent` only queues the event. The queue holds at most
  4096 events and 64 MiB (each event counted at its encoded request size plus 512 bytes), and one
  harness process (all its sessions together) or one task may hold at most a quarter of either,
  so a session flooding the log, or pinning more sessions, drops its own events, not others'. One writer goroutine reads each call's targets (up to `Targets`' 100 ms
  budget), builds the record, releases the event's share and stores up to 256 at a time in one
  transaction, so each chain keeps the order events arrived. Events dropped because the queue,
  the budget or the owner's share is full, or because a batch could not be stored, are counted
  per chain; a `gap` record with the count is written just before the chain's next queued record
  (an end record included), or after the batch, within a second, when none follows (D-30). A
  session can still hide what it ran by flooding its own share; the gap shows that it did.
  Refusals are not pushed out that way (D-37): a call the guard refused (enforced) for a pinned
  session or a task that finds its owner's share or the queue full goes into room kept apart
  for guard decisions (a quarter of the queue's length, 1024 events, and 16 MiB, with the same
  quarter-per-owner shares), so it is stored with its decision while the ordinary events past
  the share drop with a gap record. Unpinned harness processes' chains get no reserved room, so a
  process cannot fill it by starting programs it names claude; the decision is the hook's report
  (RC-104). Events lost before they reach orchd (orchd down, or slower than the
  hook's deadline) leave no trace; the guard has already decided the call.
- **Integrity:** each record's hash is SHA-256 over its JSON with the previous record's hash, so
  records chain per owner. When a chain's owner ends orchd writes an `end` record after its
  queued events and anchors its hash in the `anchors` table, unless the chain is empty or already
  ends in an end record: a repeated end adds nothing, and a resumed session or a retried task,
  which continues the same chain, is anchored again at its next end. A session ends at
  SessionEnd (or when the liveness sweep finds its process gone); a queued task when its ledger
  status becomes terminal (`complete`, `failed`, which includes a timed-out run, `blocked`,
  `cancelled` or `interrupted`) and no run of it is live: orchd follows the task ledger's
  changes (one of the task hub's 16 watcher slots), and every retention sweep, and the
  follower when it starts or falls behind, also anchors any task chain left open whose task is
  terminal; an unpinned harness process's chain when the liveness sweep finds the process gone
  (SP-073, D-35, D-36). One end per chain is in flight at a time; an end that arrives meanwhile
  runs one more after it.
- **Copies in orch.db** (SP-073, D-35; `internal/daemon/toollog_anchors.go`, tables
  `toollog_anchors` and `toollog_cuts` in `orch.db`): the writer hands every anchor it committed,
  and retention every cut it committed (its pruned head), to orchd, which copies them into
  `orch.db` on a goroutine of their own, so a slow `orch.db` never stalls the writer. An anchor
  already copied is never replaced (a disagreeing one is logged); a copied pruned head only moves
  forward. Copies `orch.db` refuses wait in memory (at most 10,000 of each; past that the oldest
  are dropped and logged) and are written by the next hand-over, retention sweep or verify; one
  handed over after the copier stopped (a sweep outliving shutdown) is written at once. A pruned
  head whose copy is lost anyway (a crash between the cut and its copy) is reported by verify for
  that chain until a later cut moves the copy past it. When
  orchd opens the log it copies every anchor `toollog.db` holds that `orch.db` lacks, so a crash
  between the two writes is repaired (an anchor added to the file by hand only constrains the
  chain further). Pruned heads are copied at open only the first time (`toollog_copy_started`),
  for a log that predates SP-073: copying them later would let a pruned head written into the file
  by hand excuse the records it claims retention deleted. What was copied that way is only as
  trustworthy as the file was then.
  `orch spaces log verify <session|task:<id>|process:<pid>>` (`VerifyToolLog`,
  operator-only) recomputes the chain and reports each record whose content no longer matches its
  hash, that no longer links to the one before it, that is missing from the sequence, and each
  anchored head that is gone or changed. It then compares the file with `orch.db`'s copies: an
  anchor in only one store, a pair that disagrees, a copy whose record is gone or has another
  hash, and a pruned head that differs from the copied one are reported, and the chain is then
  checked against the copied pruned head, so records deleted under one written into the file by
  hand show as missing. That catches what the file alone cannot: records removed after the last
  anchor the file still holds (with the later anchors), a chain rewritten from its first record
  with the same code (`TestAnchorCopiesCatchWhatTheFileCannot`), and a chain deleted under a
  forged pruned head (`TestForgedPrunedHeadReported`). Records written after a chain's last
  anchor in both stores are still unprotected until its next end. Both files belong to the same
  user, so this is defense in depth against edits to `toollog.db`, not against a process that
  can write both: it is tamper-evidence, not a defense. Verify works one chain at a time, so a
  chain deleted whole shows only when that owner is verified. An anchor only in the file is
  reported until orchd next opens the log, which copies it.
  Up to a chain's pruned head (retention, below) a missing record is no problem and a kept record
  links only to one kept just before it; retention keeps only refusals there, so any other record
  at or before the head is reported, as is a kept head record whose hash is not the head's. The
  first record after the head must link to the head's hash, and every kept record must still
  match its own hash. An anchor at or before the head may be gone with its record; the `anchors`
  rows themselves are never deleted. `VerifyToolLog` returns the head as `pruned` and the CLI
  prints it.
  Mode 0600 keeps out other users only: an agent running as the user can read the file, so
  "operator only" holds at orchd's RPCs, and the OS sandbox (SP-046) is what keeps sessions out of
  the file. `VerifyToolLog` waits at most 10 s for queued events to be stored first.
- **Cost:** `TestToolLogThroughput` (RecordToolEvent through stored, targets read for each
  `cd … && git -C … && cat … | grep` command, four sessions) measured 3,500–3,650 events/s on an
  M3 Max over five runs; the store alone (`TestAppendThroughput`) 37,000–40,000. The gate is 1,000 events/s (SP-014.2.a2).
- **Retention** (SP-015, D-05; `toollog.Store.Sweep`, `server.sweepToolLog`): orchd sweeps the
  log when it starts and every 10 minutes. A chain is *ended* when its owner no longer runs: a
  session once its pin has `ended_at` (SessionEnd, or the [liveness sweep](#session-liveness))
  and the liveness sweep has seen its harness process gone (`exited_at`); a queued task once the
  runner no longer runs it. A session ended early while its process runs (any process in it can
  call `EndSession`, and Claude Code's `/clear` ends one) is still running here, so the log of a
  process that keeps working is never expired, and an agent cannot start the clock on its own
  log. The end time is the latest of `ended_at`, `exited_at` and the chain's last record: for a
  session that ended normally that is within a minute of SessionEnd, and one ended early gets its
  full retention after its process exits. A task and a session chain with no pin ended at their
  last record (a task's end record once it is terminal). An unpinned harness process's chain runs
  while that PID runs with the same start time and ended at its last record once it exits.
  - An ended chain loses every record except refusals `sessions.command_log.retention` after it
    ended (`3d`, `7d` or `30d`; default `7d`, [config.md](config.md)). A refusal (decision
    `refused`, written by the guard, SP-041) goes once it is also 90 days old.
  - A running chain is never expired, however long it is idle. Over
    `sessions.command_log.max_session_mb` of records (default 50, 10 to 1000; the stored text plus
    64 bytes a record) it loses its oldest records except refusals until it fits.
  - Then, while the file's pages in use exceed `sessions.command_log.max_total_mb` (default 500),
    the chains that ended first lose, early, what an expired chain loses: everything but
    refusals under 90 days old. A running chain is never cut for it, and refusals under 90 days
    are never deleted, so the file can stay over the cap; orchd then logs that it is.
  - Each cut moves the chain's *pruned head* (table `pruned`: the last record the cut reached, its
    hash and kind) forward, so `verify` still checks what is left (above), shows how far records
    were cut, and a resumed session's next record continues the chain from it. Anchored heads are
    kept. orchd logs every cut (reason, owner, records deleted, the pruned head after it and its
    hash) to its own log, a record outside `toollog.db` to compare a pruned head with: the latest
    line for an owner names its head. `verify` reads the records, the head and the anchors in one
    read transaction, so a cut committed meanwhile is seen whole or not at all.
  - A sweep never deletes past the records a chain had when it read the owner's state, so a
    session resumed meanwhile keeps what it writes, and a second sweep at the same time deletes
    nothing. The writer and the sweep take turns for each write transaction, and a sweep stops
    waiting when orchd stops (SQLite's busy wait lets one that commits continuously starve the
    other), and each transaction still
    takes the write lock with its first statement, since in WAL mode a transaction that reads first
    cannot wait for another writer (it fails at once with `SQLITE_BUSY_SNAPSHOT`). A chain whose
    owner's state cannot be read, or that fails to cut, is logged and left for the next sweep; the
    rest are swept.
  - Freed pages go back to the file system (`auto_vacuum` incremental, then `incremental_vacuum`
    in steps of 2,048 pages, each taking its turn with the writer, after a sweep that deleted
    anything) and `journal_size_limit` keeps the `-wal` file to 64 MiB once checkpointed.
    `auto_vacuum` is set once, on the connection that creates the tables, never in the
    connection string, where every new connection would take the write lock to set it and a read
    would wait behind any write. A log created before SP-015 is converted with one `VACUUM` at
    open (schema version 2; version 3 adds `rules_rev` in place with `ALTER TABLE`), before orchd serves; when that fails (no room for a copy, the file
    held open) orchd logs it, the log works on without shrinking, and the next start tries again.
  - **Limits.** The total cap is the one place retention deletes records before their time, and
    anything that writes the log fills it: ten sessions busy at once, or an agent flooding events
    push the ended sessions' records other than refusals out early. Each chain of a running
    process may keep the per-session cap (50 MB by default), and a process keeps a chain for every session it ended early
    (each `/clear`), so one long-lived process can hold several. A pruned head written into the
    file by hand is reported by `verify` against `orch.db`'s copy (above); without `orch.db` it
    still excuses any records deleted before it, refusals included, when nothing other than
    refusals is kept there and the next record links to it, and orchd's log has no line for it. A large delete holds the write lock for its whole statement; the writer waits
    for it, and events that overflow the queue meanwhile are dropped and recorded as a gap. Pins are not pruned here (RC-50), and the policy is read when orchd starts.
- **Reading** (SP-016, INV-12; `internal/daemon/toollog_read.go`, `toollog.Store.Page`,
  `toollog.Store.ActivitySince`): `ListToolEvents` returns one chain's records in sequence order
  after an `after_seq`, with the chain's pruned head: up to 1000 per call, and fewer once a page
  holds about 3 MiB for the operator or 512 KiB for an agent (a record can hold about 55 KiB;
  always at least one), so a reply stays under gRPC's 4 MiB limit. An agent's handler reads one
  page of a chain at a time; a call while one runs is refused (`ResourceExhausted`), never
  queued, so agents cannot pile up reads or delay the operator's. That bounds work, not memory: Before reading it flushes the writer, best effort:
  concurrent readers share one flush, so reading cannot pile control jobs on the writer's queue,
  a reader joining a running flush may miss events taken just before it called, and a flush that
  fails or times out is logged and what is stored is served anyway. gRPC keeps a reply until its
  client reads it, after the handler returns, so orchd caps every connection at 128 open calls
  (`maxStreamsPerConn`), at most 64 MiB of agent pages per connection; a client that opens many
  connections and reads no replies can still make orchd hold them (RC-63). The operator reads any chain and must name it. A pinned session reads only
  its own: the current session of the harness process its [resolved pin](#caller-sessions) names
  (RC-27), and only while that is still the connection's pin, so a pin a resume moved to another
  process (RC-50), or a session `/clear` (or a later subagent's pin) has since replaced, is no
  longer readable from a connection that resolved it earlier; a new connection reads the current
  session. A session `/clear` replaced is readable only by the operator. A queued task reads only `task:<its id>` (`ListToolEvents` is in
  `taskCallable`; the handler narrows it). Any other caller (an unpinned harness, a task orchd
  cannot find), and any request naming another chain, gets the same `PermissionDenied` whether or
  not that chain exists; that includes an unpinned process's chain, which only the operator reads
  (`process:<pid>` names the latest chain of that PID, `process:<pid>-<start>` one chain;
  `NotFound` when the PID has none). `SummarizeToolLog` (operator-only) sums every chain's `event` records
  taken in a window (7 days unless `since` names an earlier time) per space: sessions and tasks
  with events, tool calls (`pre-tool-use`), refusals, directory moves (`cwd-changed`) and moves
  into another space, which are moves whose new directory a session would be pinned to a
  different space for under the policy applied now (`placeSession`, with GitHub lookups answered
  from the cache alone: the directories are whatever sessions reported, so placing them spends
  none of the lookups pinning relies on, and an uncached repo keeps the owner its remote names).
  Placing stops after 20 seconds. A session counts in the
  space it is pinned to; tasks, which have no space yet, sessions pinned with no policy applied,
  chains with no pin and unpinned processes are under `""`, and their moves are not compared. One summary places at
  most 500 distinct directories; moves past that or the time limit are counted as unplaced. Moves a Bash `cd` makes without a `cwd-changed` event (Codex
  sends none) are not counted. CLI: `orch spaces log [<session>|task:<id>|process:<pid>]`,
  `orch spaces log summary [--since 168h]`.

Clients dial `unix://<socket>` lazily (failure surfaces on the first call) and set their own
deadlines: hooks 0.5 s for writes and 3 s for prompt search; `orch status` 2–3 s; long CLI
commands up to 2 hours (migration).

### Policy replay

`ReplaySpaces` (SP-047, `internal/daemon/spaces_replay_rpc.go`) decides one command log's stored
tool events again and reports where the verdict differs from the recorded one, so a policy
change can be tried on real behavior first. It reads the chain a page at a time (after flushing
what is queued), deciding each page before reading the next and keeping only the rows it returns, the owner's pin (a session's, or for a task its agent session's [task pin](#task-pins);
harness processes, and tasks with no pin, have none, so the guard judges them `pin_missing`), and stored revisions; it writes nothing. Each event becomes the
guard's input with `spaces.GuardEventOf`: a tool call's stored targets JSON (never re-extracted
from the redacted command; unreadable targets are opaque), and for a cwd-changed event the old
directory as cwd and the new one as its destination. `spaces.Replay` then calls the live
`spaces.Decide` and compares its `Would` verdict and rule with the recorded ones, which
`spaces.RecordedVerdict` reads from the record: `would <verdict> (<rule>)` in the rule for a
call the guard did not enforce (`wouldRule`), or a `refused`/`allowed` decision with its rule.
Events recorded while no guard decided (decision `logged` with no rule) are counted as having
no recorded verdict and are still decided. By default each event is decided under the revision
recorded with it (`policy_rev`), read with `Engine.ResolvedRevision`, which checks the
revision's hash and validates it; a revision that fails is a per-event problem, not a verdict.
`policy_revision` or `policy_json` (validated as a draft, `Engine.Resolve`) replays under one
policy instead; each revision is read and validated once per replay. The guard policy is built with the same
[self-protection](hooks.md#self-protection) the live guard's snapshot carries
(`guardWriter.protection`: `spaces.GuardProtection` for that revision, with the guard directory and orch's binaries,
RC-110), so a recorded `self_protection` refusal replays as one. Events recorded before RC-110,
when only the guard directory was protected, can therefore show as changed where they write a
path protected since; and the directories are the replaying orchd's. The mode is the request's or the guard switch's current state; the record does
not keep the mode it was judged in.

A call the hook's [outbound terms](hooks.md#outbound-terms) check refused (recorded `refused`
with rule `outbound_term` or `outbound_unchecked`, RC-116) cannot be checked again: the log never
keeps the text the check read (INV-07), and the checkout it read has moved on. `spaces.Replay`
carries that recorded verdict while the replayed guard lets the call through (its `Verdict` is not
`refuse` in the replayed mode) and the terms layer's switch is on now
(`GuardEnforcement.Terms`); otherwise the row shows the guard's verdict, as changed. A call the
check let through is judged by the guard alone, and then by the operator's
[outbound rules](#outbound-rules) of the revision recorded with it (`rules_rev`; SP-075, D-66,
`spaces.ReplayWithRules`), read from `spaces_terms_rules` (`spaces.LoadRulesTimeline`), so a later
change of the rules never changes how an earlier call is judged; an on `fail_closed` rule matching the tool and
the stored command refuses the call as `outbound_unchecked` while the event's policy names a
terms file and the terms layer is on. Events recorded under rules that do not verify are
problems, as are revisions the store does not hold. The rest of the check needs the text the log never keeps, so it is not judged again;
the stored command is redacted (terms, credentials) and capped, so a pattern that only matches
redacted text is not found.

### Enforcement switches

Each layer of spaces enforcement has an operator-only switch (spaces SP-070, D-11, D-12, D-40,
INV-16; `internal/spaces/enforce.go`, `enforce_store.go`, `internal/daemon/enforcement.go`):

| Layer | States (default first) | What it switches |
|---|---|---|
| `memory` | `on`, `off` | memory filtering by space (SP-025) |
| `guard` | `block-other-jobs`, `off`, `log`, `strict` | the pre-tool-use guard's mode (SP-040, SP-041) |
| `terms` | `on`, `off` | outbound term checks (SP-044, SP-045) |
| `sandbox` | `on`, `off` | generated sandbox deny rules (SP-046), for debugging; the lasting choice is the [sandbox setting](#sandbox-setting) |
| `hooks` | `on`, `off` | the tool hooks themselves (pre-tool-use, cwd-changed) |

- **Stored** in `orch.db` (migration `0029`): `spaces_enforcement` holds one row per switched
  layer (state, set_at, set_by, and for a timed switch `until` and the state it reverts to); a
  layer with no row is at its default. `spaces_enforcement_log` appends every change with its
  time, caller (`callerLabel`, or `timer` for a revert) and whether a timer expired, in the same
  transaction as the row.
- **orchd's copy wins:** orchd loads the switches once at startup (`spaces.LoadVerified`) and
  afterwards keeps them in memory, writing each change to `orch.db` before it takes effect. At
  startup a layer whose row does not match its newest log entry (state, time, caller, timer and,
  for a timed switch, the state it reverts to; a row written, or an entry appended, outside
  orchd), whose state it does not have, or whose time cannot be read starts at its default, which
  enforces; a timer that cannot be read reads as expired. While orchd runs, an edit to `orch.db` changes
  nothing; `GetEnforcement` and `orch status` report it as drift until orchd rewrites the layer.
  Switches that cannot be read at startup are the defaults.
- **Set** by `SetEnforcement` (`orch spaces enforce <layer> <state> [--for 15m]`). It is
  operator-only: refused to queued tasks and to any caller with a harness or orchd among its
  ancestors, or whose ancestry orchd cannot read (`refuseNonOperator`). `--for` (more than 0, at
  most 24 h) makes a timed switch, which reverts to the state before it; a timed switch set over
  another keeps the first one's revert state, and an untimed set replaces any timer. Setting the
  state a layer already has changes nothing.
- **Timers:** every read (`GetEnforcement`, `Status`) reverts expired switches first, and orchd
  checks every 5 s so the revert's event arrives on time. The command log's writer only reads
  (`enforcement.state`): it sees an expired switch as reverted without writing.
- **Announced:** every change is logged by orchd and appended to the `spaces` event stream
  (`[info] enforcement: <layer> switched from X to Y by <caller> [until T]`, plus what a hooks
  switch could not do to Claude Code's settings). Sessions do not read that stream:
  `GetEnforcement` is open to every caller, queued tasks included, and the SessionStart digest of
  every session names each layer that is off, or the guard in `log`, and since when, and any
  drift ([hooks.md](hooks.md#events)). When orchd does not answer, the digest reads `orch.db`'s
  switches read-only (`spaces.ReadEnforcement`), so stopping orchd does not hide a switched-off
  layer. `orch status` names them in its `spaces` section, with who set them for the operator.
- **Refusals** (SP-048) go to the same `spaces` stream, written by orch-hook rather than orchd:
  one `refusal` event per tool call the enforcing guard or the outbound terms check refuses (see
  [hooks.md](hooks.md#refusal-events)). With the guard off or logging nothing is refused, so no
  refusal event is written; the command log still records the would-be verdict.
- **The hooks switch** (D-40): orch settings cannot turn the Claude Code tool hooks on or off
  (`SetSettingEnabled` refuses them with `FailedPrecondition`), and while spaces are on `orch
  install` writes them whatever a settings toggle says ([install.md](install.md#claude-code)); while
  spaces are off it writes none ([install.md](install.md#tool-hooks-and-the-spaces-switch)). Switching `hooks` off
  turns Claude Code's `PreToolUse` and `CwdChanged` orch-hook entries off through the settings
  service, and on again when switched back or when the timer reverts it; install then leaves them
  out while the switch is off. Codex's `hooks.json` is not managed by orch settings, so its
  `pre-tool-use` hook stays and its events are still logged. While the switch is on, a tool hook
  orch installed that is now turned off, or missing or removed from `settings.json` (by hand,
  outside orch), makes the hooks layer read as not enforcing, with the reason (`problem`), in the
  digest and status, as does a settings listing or sync orchd cannot read. With a spaces policy
  applied and orch's session-start hook (which prints the digest) in Claude Code's settings, a
  tool hook with no settings row at all counts as not installed, so deleting its row from
  `orch.db` does not hide it; the check goes by the items' identities, which each sync derives
  from the file, never by their stored origin. With every orch hook gone from Claude Code's
  settings, no digest runs and the layer reads as enforcing (`orch status` lists the tool hooks as
  missing under harness wiring). The check reads Claude
  Code's settings through the settings service, under its own 5 s deadline, and is reused for 5 s. `orch spaces enforce hooks on`
  puts them back even though the switch is already on.
- **Limits:** operator-only rests on the [caller checks](#queued-callers), so a process an agent
  detaches from its session (whose parent exits, so it is reparented to launchd) passes as the
  operator, as for `ApplySpaces`. A process running as the user can also write both tables
  consistently while orchd is stopped, which the next start takes. Either way the switch shows in
  every digest and in `orch status`. Self-protection paths (SP-042) are the guard's answer to
  both. A `"disableAllHooks": true` in a project's Claude Code settings turns off every hook,
  the digest included, without any switch, except in a checkout holding orch's sandbox rules,
  whose `settings.local.json` sets it back to false (D-67, [install.md](install.md#per-space-harness-settings));
  the hooks check reads only the user's `~/.claude/settings.json`. When orchd does not answer, the digest's fallback reads only the
  switches in `orch.db`, not whether the tool hooks are still in `settings.json`.
- **The sandbox switch** (SP-046): orchd's checkout sync reads it at every sync, and a change
  asks for a sync at once. Off takes orch's entries out of every per-checkout settings file and
  `orch run` adds no deny rules; on puts them back, as the [sandbox setting](#sandbox-setting)
  decides ([install.md](install.md#per-space-harness-settings)).
- **The guard switch** sets the enforcing guard's mode: orchd writes it into the
  guard's snapshot after every change and timed revert, so the next tool call of every running
  session uses it ([hooks.md](hooks.md#enforcing-guard), SP-041).
- **The memory switch** (SP-025): every memory read reads it; while it is off and a policy is
  applied, reads are not filtered and each is logged as not enforced
  ([reading memory by space](#reading-memory-by-space)).
- **Not yet:** terms read `enforcement.state` when SP-044 lands.

### Outbound rules

The operator's configuration of the [outbound terms check](hooks.md#outbound-rules) (SP-075;
`internal/spaces/terms_rules.go`, `terms_rules_store.go`, `internal/daemon/terms_rules.go`):
which baseline rules are on, and the stricter rules the operator added.

- **Stored** in `spaces_terms_rules` (migration `0030`): one row per change, never updated or
  deleted, holding the time, the caller, the action (`enable`, `disable`, `add`, `remove`), the
  rule's id, the whole rule set after the change as JSON and its SHA-256. The newest row applies;
  with none, the baseline (every rule on, none added). orchd reads it at startup; a newest row
  whose hash, time or rules do not verify is reported in orchd's log and makes the rules broken:
  the snapshot says so and the hook refuses every shell command and MCP tool while some space has
  terms ([hooks.md](hooks.md#outbound-rules)), until the operator's next change, which starts
  again from the baseline. The hash finds damage and careless edits, not a writer who recomputes
  it (RC-600).
- **Listed and changed** through `ListOutboundRules` and `ChangeOutboundRule`
  ([gRPC API](#grpc-api)), by `orch spaces terms rules` ([cli.md](cli.md)) and Settings → Spaces
  in the app ([app.md](app.md)).
- **Changed** only by the operator (INV-06, `refuseNonOperator`): callers descended from a harness
  or orchd, queued tasks and callers orchd cannot place are refused. Each change is written to
  `orch.db` first, then the guard snapshot is rewritten, and the change is logged by orchd and
  appended to the `spaces` event stream as `outbound rule <id>: <action> by <caller> (rules
  revision <n>)`, never with a value. A change that changes nothing is not stored. A rule that
  would loosen the check, or a value its kind cannot take, is `InvalidArgument`; an unknown id
  `NotFound`.
- **Read back** without values: a list shows each rule's id, kind (`baseline` or the added kind),
  state, whether a baseline rule loosens, and what its kind does.
- **Recorded and replayed** by revision (D-66): every command log record stores the rules revision
  orchd applied when the event arrived (`rules_rev`, taken at receipt, before the log's writer
  builds the record; `-1` while no rules could be read at all, which no replay judges with), and a [policy replay](#policy-replay) judges each event with that revision.
  The hook sends the revision it judged under (`guard_rules_rev`, from the snapshot's
  `rules_rev`); orchd keeps it when it is one orchd has applied (0 up to its current revision),
  else, and for an older hook that sends none, records its own.
- **Limits:** as for the switches, a process running as the user can append a matching row while
  orchd is stopped, which the next start takes; sandboxed shells cannot write `orch.db` and the
  guard refuses tool calls that name it.

### Sandbox setting

The sandbox layer is also a user choice (spaces D-61; `internal/spaces/sandbox_setting.go`,
`internal/daemon/sandbox_setting.go`, `spacesettings.Choice`): `auto` (default), `on` or `off`
decides whether orch writes its sandbox rules into checkouts and gives them to `orch run`
([install.md](install.md#per-space-harness-settings)). With `auto`, a session gets them only when
they keep it out of another isolated space's root.

- **Stored** beside the switches, under the key `sandbox-setting` in `spaces_enforcement` and
  `spaces_enforcement_log` (no migration): the row holds the value, time and caller, and every
  change is appended to the log in the same transaction. The switch readers (`LoadEnforcement`,
  `LoadVerified`, the hooks' `ReadEnforcement`) skip it, as it is not a layer, so it can never mark
  a digest. At startup a row that does not match its newest log entry, a log entry without a row,
  or an unknown value makes the setting `on` (the strictest, as a switch that does not verify
  enforces) and is reported, as does a setting orchd cannot read; while orchd runs its copy
  wins, and an edit to `orch.db` is reported as drift (`problem`) until the next set.
- **Set** by `SetSandboxSetting` (`orch spaces sandbox auto|on|off`), operator-only like
  `SetEnforcement` (`refuseNonOperator`). Setting the value it has changes nothing. A change is
  logged by orchd, appended to the `spaces` event stream (`[info] enforcement: the sandbox setting
  changed from X to Y by <caller>`) and asks for a checkout sync at once.
- **Shown** by `GetEnforcement` (`sandbox_setting`, open to every caller; who set it only to the
  operator) and by `Status` (`spaces.sandbox`, which the app reads): the value, whether any space's
  sessions are sandboxed now (`active`) and what that means (`detail`). `orch status` prints one
  `sandbox` line; `off` is a warning there, a problem with `orch.db`'s copy an error.
- **Not a switch** (INV-16 as amended by D-61): `off`, or `auto` with nothing to deny, does not
  mark any session's start digest as enforcement off. The `sandbox` switch still does whenever it
  is off, timed or not, and while it is off no rules are written whatever the setting says.
- **Named once** (D-68): a session's next start digest names the setting once (`[info] orchd: the
  sandbox setting is <mode> (set <time>): <detail>`) after each change to it, and, while it is
  `off`, after each orchd start. The hook remembers per session the mode, `set_at` and orchd's
  start (from `Ping`'s uptime, within 5 s) it last named, so later digests of that session stay
  quiet until one of them changes; a session's first digest names a setting that was ever set
  (or is off), and the default never set is not named. With orchd down the hook reads the setting
  from `orch.db` read-only (`spaces.ReadSandboxSetting`) and says so.
- **Limits:** as for the switches, a process running as the user can write a matching row and
  log entry while orchd is stopped, which the next start takes; it is then named in the next
  start digest of each session (D-68, RC-216), and `orch status` and the app show it. Sandboxed shells cannot
  write `orch.db` (it is outside every space's writable folders) and the guard refuses tool calls
  that name it.

## gRPC API

Service `orchd.v1.Orchd` (`internal/rpc/orchdv1/orchd.proto`; regenerate with `make proto`).
Times are Unix seconds with 0 meaning unknown or open. The tables below list most RPCs; the rest
are described with their feature: the spaces policy's `SetSpacesDraft`, `DiffSpaces` and
`ApplySpaces` ([config.md](config.md#spaces-policy)), `ExplainPlacement`
([memory.md](memory.md#placement)), `Relabel` ([memory.md](memory.md#relabel)),
`ListQuarantine` and `PurgeQuarantine` ([memory.md](memory.md#quarantine)), `BackfillSessions`
([memory.md](memory.md#transcripts-and-harness-text)), `ListToolEvents` and `SummarizeToolLog`
([command log](#command-log)), `SetSandboxSetting` ([sandbox setting](#sandbox-setting)),
`RequestUnlock`, `ProveUnlock`, `ConfirmUnlock`, `ListUnlocks` and `Lock`
([operator unlock](#operator-unlock)), and `SetPRReviewUpdateInPlace`
([tasks.md](tasks.md#pr-review-watch)).

| RPC | Request → response | Server rules |
|---|---|---|
| `Ping` | → version, uptime | — |
| `Ingest` | text, source_uri, source_type, scope, tags, started_at, ended_at, timeline → chunks | type defaults to `manual`; always written as `client`, whatever type or URI is declared; refused (`FailedPrecondition`) for a source the docs or sources sync stored, matched on the exact URI, so it is advisory (see [memory.md](memory.md#provenance)) |
| `Search` | query, top_k, scope, source_type, tags (any), mode, since, until, per_source, ranking, collections → hits (with heading, the writer-assigned trust, the stored space, a chat hit's tenant, and the collection, point ID and chunk index it was read from), fallback | top_k 0–100; mode `hybrid`/`dense`/empty; ranking `weighted`/`plain`/empty; per_source at most 100 (0 = `rag.search.per_source`, negative = no cap); since ≤ until, neither negative; explicit hybrid that cannot run → `FailedPrecondition`; `collections` only narrows the caller's readable collections (a name outside them is ignored) |
| `ListSources` | source_type, scope, uri_prefix, limit, since, until, collections, tags, all_tags → sources, totals | same range rules; limit 0 = all; `collections` narrows and `tags`/`all_tags` filter as in `Search` |
| `ListCollections` | → collections (name, space, chunks, hybrid; the base first, then by name), spaces_on | the collections the caller reads that exist ([memory.md](memory.md#browsing-and-listing-collections)); `chunks` counts what a browse of it would total; never the migration backup (`rag.qdrant.backup_collection`) or a running migration's target; `space` empty with no policy applied; `spaces_on` while spaces are on and enforced; open to queued tasks |
| `BrowseChunks` | collections, source_type, scope, source_uri, tags (any), all_tags, since, until, limit, cursor → hits (no scores), next_cursor, total | every matching chunk, unranked, page by page ([memory.md](memory.md#browsing-and-listing-collections)); limit 0–200 (0 = 50), negative or larger → `InvalidArgument`; tags as `Search`; same range rules; a malformed cursor, or one from another listing → `InvalidArgument`; `total` on the first page only; chat direct messages never returned; open to queued tasks |
| `DeleteSource` | source_uri, confirm → deleted | `confirm` required server-side (`FailedPrecondition`), so no client can skip it; logged before and after |
| `RetagSource` | source_uri, space, confirm, expect_from → from, chunks, moved | operator-only (refused to callers descended from a harness or orchd); moves one source with its vectors to the space and records a sticky override ([memory.md](memory.md#retag)); no URI, a URI over 4 KiB or a space the applied policy lacks → `InvalidArgument`; no policy, an unconfirmed move into public, out of an isolated space or out of quarantine, a source not in `expect_from`, or a migration, re-index or relabel running → `FailedPrecondition`; not stored → `NotFound`; answers name spaces and counts only |
| `Dispatch` | agent, body, cwd, task_kind, model → id, worker_enabled, route | agent default `dev`; body ≤ 64 KiB; cwd absolute; routing below; queue full → `ResourceExhausted` |
| `ListTasks` / `GetTask` | filters / id → tasks / task | limit default 50, max 500; missing task → `found=false` |
| `Status` | → version, uptime, subsystems, migration progress | — |
| `Restart` | name (empty = all) → restarted | restarts subsystems in place, never the process; unknown → `NotFound` |
| `PinSession` | session_id, cwd, parent_session_id, source → the pin | see [session pins](#session-pins); `source` `resume` moves a pin to a new harness process; refused to queued tasks |
| `EndSession` | session_id → ended_at | sets `ended_at` once; only the pinned harness process; refused to queued tasks; writes the session's [command log](#command-log) end record and anchors its head in the background |
| `RecordToolEvent` | event (`pre-tool-use`/`cwd-changed`), session_id, cwd, tool_name, tool_input (≤ 1 MiB), tool_input_size, tool_use_id, agent_id, agent_type, old_cwd, new_cwd, at → — | takes a [tool hook](hooks.md#tool-hooks) event and answers at once; attributed to the [caller orchd resolved](#caller-sessions), never to session_id; open to queued tasks. Counted by caller kind and stored in the [command log](#command-log) when its caller is a pinned session, a running task or a harness process holding no pin; never indexed |
| `ListSessions` | all → sessions (harness, session_id, harness_pid, space, first_cwd, state, last_activity, tool_events, refusals, ended_at) | runs a [liveness](#session-liveness) sweep first; the operator sees every session and unpinned harness process (with its command log chain's counts and last event), a session only its own row, anyone else none; refused to queued tasks; ended sessions, and the chains of unpinned processes that exited or were pinned since, only with `all` |
| `ListSpaces` | → status (as in `Status`), spaces (name, kind, github_orgs, roots, web_prefixes, chat, reads, readable, terms_file, gh_config_dir), public_root_sessions, logins (space; gh and claude, each own, dir, state, account, storage, detail: SP-074, from `gh auth status` and `claude auth status` metadata, never a token) | the applied revision's spaces by name; `readable` is every space it may read (itself, public spaces, the ones it lists); a policy that does not verify lists none and the status says why; operator-only (`refuseNonOperator`) |
| `ScanSpaces` | folders (≤ 32, absolute), max_depth (0 = 3, capped at 6), offline → checkouts (path, owner, repo, visibility, anonymous, space, rule, outcome, reason), accounts (profile, login, orgs, error), truncated, problems | one scan at a time (`Aborted` while one runs); walks each folder through a read-only `fs.FS` over an `os.Root`, so no path resolves outside it, never following symbolic links or entering hidden folders below it (a chosen hidden folder is walked) or a checkout's own folders, at most 20,000 folders and 2,000 checkouts (`truncated`); reads each checkout's `.git` without running git (`handoff.CheckoutAt`, which follows a linked worktree's `.git` pointer; an anonymous `.git`'s remote is not believed); looks up visibility through the placement repo lookups, at most 15 from GitHub per scan so `ExplainPlacement` keeps its budget, the rest (all when `offline`) from the cache, and places each checkout as `ExplainPlacement` does; accounts are the default gh login and each space's gh profile, from the profiles' 5-minute check (none when `offline`). Writes nothing: no file, revision or org binding. Unreadable folders → `problems`; a policy that does not verify → `FailedPrecondition`; operator-only |
| `GetEnforcement` | → switches (layer, title, state, default, states, relaxed, set_at, set_by, until, reverts_to), error | every [enforcement switch](#enforcement-switches); open to every caller, queued tasks included; `set_by` only for the operator; switches that cannot be read are returned as the defaults with `error` |
| `ListOutboundRules` | → rules (id, kind, on, loosens, summary, baseline), revision, set_at, set_by, problem, terms_layer, history (revision, at, by, action, rule_id), kinds | the [outbound rules](#outbound-rules) by id and kind, never a value (INV-07); open to every caller, queued tasks included; `set_by` and `history` only for the operator; rules that cannot be read list as the baseline with `problem` |
| `ChangeOutboundRule` | action (enable, disable, add, remove), id, kind, value → rule_id, changed, revision, current | operator-only (refused to callers descended from a harness or orchd, also for an unknown action); a missing id, an unknown action, a rule that would loosen the check or a value its kind cannot take → `InvalidArgument`, an unknown id → `NotFound`; the value is never echoed, logged or returned; logged with time and caller and emitted on the `spaces` stream |
| `GetSpaceTerms` | → spaces (space, terms_file, exists, count, fingerprint, problem) | the applied policy's spaces by name, each [terms file](hooks.md#outbound-terms) described without a term (INV-07): how many terms the check reads from it and the first 12 hex digits of an HMAC-SHA256 of the file, keyed with a random secret orchd keeps (0600) in `<data dir>/terms-fingerprint-key`, so a one-word file cannot be matched by hashing guesses; a missing file is `exists` false, an unreadable or invalid one names the line in `problem`; no policy → none; operator-only (SP-053) |
| `SetSpaceTerms` | space, terms → the space's `SpaceTerms` | replaces one applied space's terms file with `terms` once they parse as a terms file (an invalid line → `InvalidArgument` naming the line, never the term); only the applied revision's `terms_file` is written, so a draft cannot point orchd at a file; the folder is created 0700 when missing and the file is written beside it (0600) and renamed into place; a path that is a symbolic link or not a regular file is refused; no such space → `NotFound`, a space with no terms file → `FailedPrecondition`; the terms are never echoed, logged or returned; operator-only and Orch.app's alone even under an [unlock](#operator-unlock) (D-78) |
| `SetEnforcement` | layer, state, for_seconds → current switch, changed, notes | operator-only (refused to callers descended from a harness or orchd); unknown layer or state, or `for_seconds` outside 0–86400 → `InvalidArgument`; logged with time and caller and emitted on the `spaces` stream; `notes` say what the hooks switch did to Claude Code's settings |
| `VerifyToolLog` | owner (session ID, `task:<id>` or `process:<pid>[-<start>]`) → records, anchors, ends, gaps, dropped, problems | recomputes the owner's [command log](#command-log) chain after storing what is queued, and compares its anchors with orch.db's copies; operator-only |
| `ReplaySpaces` | owner, policy_revision or policy_json, mode, all → owner, mode, pin_space, pinned, counts (events, compared, changed, unrecorded, problems), rows (seq, event, tool, revision, recorded and replayed verdict and rule, changed, problem), truncated | [policy replay](#policy-replay); *operator-only* (refused to harness sessions and tasks); both policies, a negative revision, an unknown mode or a policy that does not parse or validate → `InvalidArgument`; a named revision that is missing or edited → `FailedPrecondition`; rows are the changed and undecided calls, every call with `all`; at most 50,000 events and 5,000 rows (`truncated`) |
| `SummarizeSession` | session_id, transcript_path, tags → accepted | ID `^[A-Za-z0-9_-]{1,128}$`; path absolute, `.jsonl`, regular file; enqueue only (backlog 32) |
| `RecommendModel` | task_kind → route, from_table | see [tasks.md](tasks.md) |
| `RateTask` | id, rating (`good`/`rework`/`bad`) → — | sets the task's rating; with the PR-outcome sweep, the only ledger writes outside the queue |
| `RetryTask` | id → run_id | runs the task again from its recorded input, resuming its session; the newest run still active → `FailedPrecondition`, unknown → `NotFound` |
| `WatchTasks` | status filter, limit → stream of `TaskEvent` | operator-only (refused to queued tasks); snapshot, then changed tasks, then a 15 s tick (docs/internals/tasks.md) |
| `CancelTask` | id → outcome | stops a running session, cancels a queued run, or marks a stranded task `cancelled`; already ended → `FailedPrecondition` |
| `MigrateHybrid` | target, apply → report, error | one at a time (`Aborted` if busy); see [memory.md](memory.md) |
| `DropBackup` | apply → collection, points, dropped | collection name only from config, never the caller; shares the migration lock |
| `ReindexKeywords` | apply → collection, tokenizer_version, total, stale, updated, applied, error | shares the migration lock (`Aborted` if busy); a refused plan → `FailedPrecondition`; an applied run that stops reports what it did in `error`; see [memory.md](memory.md#keyword-re-index) |
| `GetGitHubIdentity` | refresh → login, orgs, teams | through `gh`; cached 10 minutes unless `refresh`; GitHub unreachable → `Unavailable` |
| `ListGitHubScopes` | refresh → scopes, warning | creates a scope for each newly discovered account (the user's own enabled, orgs disabled) and never overwrites one; with spaces, also a disabled scope for each org a space binds that only its own gh profile's account is or belongs to (SP-074), listed to the operator only; GitHub unreachable → the stored scopes plus a `warning` |
| `SetGitHubScope` | scope → scope | only a discovered scope (`NotFound` otherwise); its kind cannot change; enabled, items (`involving`/`all`), repo mode (`all`/`include`/`exclude`) and repo names, including `everything_repos`, are validated (`InvalidArgument`); turning one on checks membership as the gh login the owner's space uses |
| `ListGitHubRepos` | owner → repos (name, private, archived) | as the gh login the owner's space uses (SP-074; a refused profile → `Unavailable`, never another login; an owner whose space names its own profile → `NotFound` for agents): that account's own repos through `/user/repos?affiliation=owner`, an org through `/orgs/<org>/repos`; login validated |
| `ListGitHubItems` | kind, owner → items (PRs and issues with kind, number, author, reasons, attention), updated_at | the watcher's cache only, never `gh`; kind `pr`/`issue` or empty (anything else → `InvalidArgument`); owner matched case-insensitively |
| `RequestGitHubSweep` | → nothing | asks the watcher to sweep soon, at most once a minute with other requests; returns before the sweep, whose result shows as `ListGitHubItems`' `updated_at` advancing; refused to queued tasks |
| `TailLogs` | after_seq, source, limit → entries (seq, time, source, message), last_seq, oldest_seq, sources | in-memory lines only; limit default 500, max 5000, and at most 3 MiB, newest kept when more match; `oldest_seq` past the caller's `after_seq` means lines rolled out |
| `GetSystemMetrics` | → processes (orchd, qdrant: pid, RSS, CPU %, uptime), goroutines, heap, data sizes, task counts by status | read natively through `internal/procstat`, never a command; CPU since the previous call; data sizes cached 30 s; a failed task count leaves `tasks` empty |
| `Search` filters | source_uri, all_tags | `source_uri` keeps one source; `all_tags` requires every tag (e.g. `owner:o`, `repo:r` for one repo's docs), alongside `tags` (any); each tag list at most 32 tags of 256 bytes |
| `SearchDirectMessages` | search (a `SearchRequest`) → as `Search` | `Search` with chat DMs and group DMs kept in ([memory.md](memory.md#chat-feeds)); every other read leaves them out. Operator-only (`refuseNonOperator`; the handler also refuses a caller resolved as a task or session, D-19); read with the operator's readable spaces; no search → `InvalidArgument` |
| `ListDocs` | → owners (repos, indexed commit), files (URI, path, chunks, GitHub URL), truncated | files are docs both the store holds and the registry recorded; GitHub URLs pinned to the indexed commit; owner and repo names validated before a URL is built; at most 10,000 files or 3 MiB |
| `SyncDocs` | owner (empty = all), force, confirm_prune (needs owner: grants each of its repos with a current refused prune, for one prune no larger within the hour, and forgets their HEAD so this sync walks them; `FailedPrecondition` when none is refused) → sync state | refused with `Aborted` while a sync runs, which is never interrupted (nothing is queued); owner validated and must be registered (`NotFound`); with the scheduler's run lock held, force clears the owner's caches and the owner is marked due; the `docs-scheduler` tick (every 2 s) then scans |
| `ListDocsOwners` | → owners (enabled, repo mode, selected repos, each repo's files and status) | operator-only |
| `ListDocsOwnerRepos` | owner → repos (name, archived, fork) | asks GitHub; the owner need not be registered; operator-only |
| `SaveDocsOwner` | owner, enabled, repo_mode, repos, refresh_secs → owner | registers the owner if new; `Aborted` while a docs sync runs |
| `RemoveDocsOwner` | owner, purge, confirm → purged counts | purge needs `confirm`; a failed purge leaves the owner; `Aborted` while a docs sync runs |
| `PurgeDocs` | owner, repos (empty = every repo not covered), confirm → purged counts | needs `confirm`; a repo still synced → `FailedPrecondition`; `Aborted` while a docs sync runs |
| `GetConfig` | → fields (each with `overridden`), restart_required, legacy_file, startup_error | every setting, from `orch.db` ([config.md](config.md#schema)); operator-only |
| `SetConfig` | values (key → JSON), confirm_sensitive → same as `GetConfig` | all or none; a default value deletes the key's row; invalid → `InvalidArgument`; unconfirmed sensitive → `FailedPrecondition`; logs key names, never values; operator-only |
| `RemoveLegacyConfig` | → same as `GetConfig` | moves `<config>/config.yaml` to `<data>/backups/`, never a path from the request; before the import ran → `FailedPrecondition`; operator-only |
| `GetDocsSync` | → running, owner, started/finished, done of total, last repo | the docs scheduler's progress |
| `GetDocument` | source_uri → text, chunks, malformed, oversize, web_url, writer, content_hash, trust | rebuilt from chunks (see [memory.md](memory.md)); over 3 MiB → `oversize`, no text; nothing indexed → `NotFound`; URI ≤ 4096 bytes |
| `ListRegisteredSources` | → sources (with how to search within each) | the `sources` registry |
| `SaveSource` | source, replace_id → source | `sources.Validate` (`InvalidArgument`); upsert by kind and URI; `replace_id` (an edit that changed kind or URI) is removed after the new entry is stored, and must exist (`NotFound`) |
| `RemoveSource` | id, purge, confirm → purged counts | unknown → `NotFound`; `purge` needs `confirm` (`FailedPrecondition`); content is purged before the source is unregistered, and docs the docs registry owns are kept |
| `RefreshSource` | id (empty = all), confirm_prune (needs id: grants each of its prefixes with a current refused prune, for one prune no larger within the hour; `FailedPrecondition` when none is refused) → marked | marks due, then restarts `sources-scheduler`, which refreshes on start; at most one restart per 10 s, so repeated calls cannot keep cutting a refresh short |
| `GetSafetyNet` | → state (`missing`/`legacy`/`outdated`/`disabled`/`ok`), ok, pinned version, commit and release date, installed version and commit, competing copies, rules (rule.json state, every listed rulebook and its rules, problems), unreadable files, action | read from Claude Code's plugin files and the cc-safety-net rules on every call; runs no command |
| `InstallSafetyNet` | rules_only → the same state | one action at a time: a request while one runs is refused with `Aborted`, never queued. Writes the marketplace manifest, the `orch-guards` rulebook and the rule.json merge (backed up to `<data>/backups/`), then runs the planned `claude plugin` commands (see [install.md](install.md#safety-net)) with the configured `queue.worker.claude_bin`, or the one found on `PATH`. The action is detached from the request with its own 10-minute deadline, so a client that gives up mid-migration cannot leave Claude Code without the plugin; `GetSafetyNet` reports how it ended. Unlike `orch install`, it re-enables a disabled plugin. `rules_only` writes only the rule files. A failed action is returned as the state with the action's error and log, not as an RPC error. The log keeps the last 4 KiB of each command's output and 16 KiB in all, with URL credentials and secret-shaped strings masked. Logged before and after |
| `ListSettings` | provider, kind (empty = all) → providers (kinds and add-form fields, files, error, last look), items (state, origin, status, group, summary, payload), revision | syncs the files first; task-callable. See [settings.md](settings.md) |
| `SetSettingEnabled` | provider, kind, identity, enabled → item | writes the file at once (backed up before the first change, atomic, refused with `Aborted` if the file changed underneath); unknown → `NotFound`; a plugin or rule gone from its file → `FailedPrecondition`; operator-only |
| `AddSetting` | provider, kind, fields → item | hooks and permission rules only; validated (`InvalidArgument`); already listed → `AlreadyExists`; operator-only |
| `RemoveSetting` | provider, kind, identity → — | items added by you or found; orch's → `FailedPrecondition`; operator-only |
| `ListPRReviews` | → reviews (mode, state, heads, verdict, reason, comment, instructions, for_user, report, posted, note, times, last and next check) | `orch.db` only, never `gh`; operator-only |
| `WatchPRReview` | url, mode, set_comment, comment, set_instructions, instructions → review | URL exactly `https://github.com/<owner>/<repo>/pull/<n>`, mode `verdict`/`approve`/`feedback`/`auto`/`comment`, instructions ≤ 4000 bytes (`InvalidArgument`); `review_anyway` lets one review of an untrusted author's PR run; restarts a stopped, closed or failed review; a post in flight for the PR → `Aborted`; operator-only ([tasks.md](tasks.md#pr-review-watch)) |
| `StopPRReview` | url, forget → — | unwatched → `NotFound`; a post in flight → `Aborted`; `forget` deletes the row; operator-only |
| `GetTaskActivity` | id → available, steps (time, tool, title, commands, risk, failed, output, duration, lines), total, counts of tools, commands, files and failures | from the task's transcript; none → not available; operator-only ([tasks.md](tasks.md#session-activity)) |
| `GetPRLanding` | task_id → state, problem, path, branch, base, commit, commits, files, diff, can_land, blocked, can_undo, revert, decided_at | the proposal checked against the PR's head; unknown → `NotFound`; GitHub failure → `Unavailable`; operator-only ([tasks.md](tasks.md#pr-landings)) |
| `ListPRLandings` | → each decision's task, URL and state | local only, for polling; operator-only |
| `LandPR` | task_id, sha → the landing | pushes that commit, fast-forward only; anything no longer true → `FailedPrecondition`; a failed push → `Unavailable`; operator-only |
| `UndoPRLanding` | task_id → the landing | pushes a commit restoring the earlier tree, while the landed commit is the head; else `FailedPrecondition`; operator-only |
| `DiscardPRLanding` | task_id, restore → the landing | records or forgets the decision; operator-only |
| `GetPRDetail` | url, refresh → title, body (≤ 8000 bytes), author, branches, head, sizes, CI, checks, labels, reviewers, reviews, files (≤ 100), fetched_at | one `gh pr view`, cached a minute per PR; GitHub failure → `Unavailable`; operator-only |
| `ListPRs` | needs_me → PRs (with reasons and attention), updated_at | reads the PR babysitter's cache only, never `gh`; most urgent first, then repo and title; `updated_at` is the cache file's mtime, 0 before the first sweep; an unparseable cache → `Unavailable` |

The macOS Spaces pane (SP-050) is a thin client over `ListSpaces`, `ScanSpaces`,
`ExplainPlacement`, `ListSessions` (the session pins), `ListToolEvents`, `DiffSpaces` and
`ApplySpaces`; every rule lives in orchd. `ListSpaces`, `ScanSpaces`, `DiffSpaces` and
`ApplySpaces` are operator-only. `ExplainPlacement`, `ListSessions` and `ListToolEvents` answer
any other caller only about what it may see, and only `ExplainPlacement` and `ListToolEvents` are
open to queued tasks (`taskCallable`).

Dispatch inserts the ledger row before creating the workflow (a row without a workflow is
diagnosable; the reverse is invisible), redacts the body, assigns `task-<uuid>`, and snapshots git
HEADs of the task's repository for later verification.

### Adding an RPC

No shared registration line changes when an RPC is added (SP-081), so features built in parallel
edit their own files:

- **Caller class and space decision:** just above the handler, in the handler's file under
  `internal/daemon/`, `var _ = registerRPCs(taskRPC(method, decision))` or
  `operatorRPC(method, action, decision)` (`rpc_registry.go`). The registrations fill
  `taskCallable` and `operatorActions` (`callers.go`) and `readSpaceDecisions`
  (`readspaces_registry.go`), which are declared empty; Go fills them before any initializer that
  uses them, so every entry is in place before orchd serves. A second claim on an RPC, an operator
  RPC without an action or a registration without a method panics at start.
  `TestEveryRPCIsClassified` and `TestEveryRPCHasASpaceDecision` check the filled maps against the
  served RPCs, so an RPC registered nowhere still fails them, and
  `TestEachRPCRegistersBesideItsHandler` fails for an RPC registered twice, in another file than
  its handler, or listed in one of the maps' literals.
- **Test fakes:** the `fakeClient` in `internal/cli`, `internal/hook` and `internal/mcpserver`
  embeds a nil `orchdv1.OrchdClient`, so an RPC the fake does not stub needs no edit there; a test
  that calls one panics. A test that needs an answer stubs the method in a
  `<feature>_fake_test.go` file.
- **Still shared:** the RPC itself in `orchd.proto` and its generated code (keep both sides of a
  conflict and run `make proto`), the handler's dependencies in `server` and `Run` in
  `daemon.go`, and a supervised unit in `subsystems.go`.

`scripts/check-registration-merge.sh [REF]` clones the committed tree, adds a fixture RPC
registration and app model on each of two branches, merges them and builds the result; it fails
on a conflict or an edit to an existing file, and checks that the served-RPC tests reject the
fixtures' RPCs, which are not in `orchd.proto` (`SWIFT=1` also builds the app).

## Supervised subsystems

A unit is either `Run(ctx, beat)` (returns promptly, works in its own goroutine) or `Tick` +
`Interval` (the supervisor ticks immediately on start, then every interval). Each gets a child
context. Stop cancels it and waits up to 15 s; a unit that does not stop is marked `failed`, so
two copies never run. Restart = stop + start; every operation is idempotent. Lock order:
`lifecycle` (serializes start/stop/restart), then `mu` (state); user code never runs under `mu`.
Unit names are a public contract (`orch restart <name>`).

| Unit | Shape | Cadence | Enabled by | Work |
|---|---|---|---|---|
| `qdrant` | Run + Stop | — | `rag.qdrant.mode: binary` | run the native engine from `<data>/bin/qdrant` |
| `workflow-worker` | Run + Stop | — | `queue.worker.enabled` and `max_concurrent` above 0 | durable task worker, `max_concurrent` parallel |
| `task-scratch` | Tick | hourly | with the worker (needs `orch.db`) | remove finished tasks' scratch folders after `queue.worker.scratch_retention` ([tasks.md](tasks.md)) |
| `sources-scheduler` | Tick | `sources.scan_interval` (5m) | always | refresh due web/repo/owner sources |
| `docs-scheduler` | Tick | `docs.scan_interval` (1m) | always | sync GitHub owners' repo markdown |
| `pr-reviews` | Tick | 15 s; each watched PR read from GitHub every 2 minutes or when changed | always (needs `orch.db`) | review watched PRs once ready and post what the user opted in to ([tasks.md](tasks.md#pr-review-watch)) |
| `pr-babysitter` | Tick | 15 s check; sweep every `poll_interval` (10m) or on request | `pr_babysitter.enabled` | refresh the cache of PRs and issues in enabled GitHub scopes, label task outcomes; each space's own gh account searches its orgs, and an isolated one past `github.isolated_account_hourly_budget` is deferred with its items kept (SP-074) |
| `routing-evaluator` | Tick | hourly check; run every `routing.evaluate.interval` (168h) | `routing.evaluate.enabled` | discover models, propose routes |
| `handoff` | Run | 10 s; entries settle 5 s | always | store work hooks handed off |
| `session-summarizer` | Run | queue-driven | `sessions.summarize.enabled` | model-written session summaries |
| `settings-watcher` | Tick | 2 s | the user's home resolves | import edits made outside orch to `~/.claude/settings.json` and cc-safety-net's rule files ([settings.md](settings.md)); never writes |
| `self-update` | Tick | 1m | orchd can locate its own binary | exit when a new build is installed (only logs when not supervised) |

**Self-update** never downloads. It watches the binary orchd was launched from (resolved path,
size, mtime). When it changes and orchd's parent is launchd (ppid 1), orchd exits and launchd's
KeepAlive starts the new build; unsupervised, it only logs. A briefly missing binary (an upgrade
unlinks before relinking) is not a change. Durable tasks resume after the restart.

**qdrant** reuses an engine that already answers `/readyz` on `http_port` (such as an orphan from
a hard kill) instead of spawning a second one, but only after one keyed request (`GET
/collections` with orchd's API key) succeeds. `/readyz` needs no key, so a different Qdrant on the
same port would otherwise pass and turn every request into a 401. The same check runs after
spawning, in case another engine took the port first. The check catches a misconfiguration, not an
impostor: a keyless engine still passes.

- **Key rejected (401/403):** the unit is marked `failed` with an error naming the port, and orchd
  keeps running; only memory is unavailable. Exiting instead would take the socket, hooks and task
  queue down and crash-loop under launchd's `KeepAlive`. Another engine may hold the port, or an
  orphan was started with an older key. To recover, either:
  - stop that engine, then `orch restart qdrant`; or
  - move orchd with `rag.qdrant.http_port` and `grpc_port`, then a full `orch restart`. orchd
    reads the ports only at startup, so `orch restart qdrant` would retry the old port.
- **Any other failure** (5xx, timeout): retried up to 3 times, 1 s apart, then logged, and the
  engine is used anyway, since it already answered `/readyz`.

`orch status` shows the failed unit under subsystems. Its vector-store line runs the same check
with the key it resolves itself (the env override, else `<data>/qdrant-api-key`; it never
generates one) and reports `rejects the resolved API key`. With no key it skips the check. Status
can't be certain it resolved the key orchd uses, for example when the env differs from orchd's
launchd environment.

## On-disk state

Config dir: `$ORCH_CONFIG_DIR`, else `$XDG_CONFIG_HOME/orch`, else `~/.config/orch`.
Data dir: `$ORCH_DATA_DIR`, else `$XDG_DATA_HOME/orch`, else `~/.local/share/orch`.
Socket: `$ORCH_SOCKET`, else `<data>/orchd.sock` (macOS limits socket paths to 104 bytes).

| Path | Contents |
|---|---|
| `<config>/config.yaml` | settings of older releases: imported into `orch.db` once, then never read ([config.md](config.md#the-old-configyaml)) |
| `<config>/AGENTS.md`, `policy/`, `rag-eval.yaml` | shared agent policy; retrieval golden set |
| `<data>/landings/<task>.git` | a proposal's commit, in a bare repository with no hooks; pruned after 30 days |
| `<data>/orch.db` | SQLite: tasks, sources, docs, models, routing, managed settings |
| `<data>/toollog.db` | SQLite, mode 0600: the [command log](#command-log); never indexed; trimmed by retention |
| `<data>/guard/` (0700) | the [enforcing guard](hooks.md#enforcing-guard)'s inputs, 0600: `policy.json` (applied policy, guard switch, `spaces_off`) and `pins/<session>.json` |
| `<data>/migrations/spaces-split.json` (0600) | the split the [spaces switch](#spaces-switch) owes after being turned on; removed when the split ends |
| `<data>/workflows.db` | durable workflow state |
| `<data>/terms-fingerprint-key` (0600) | the random key `GetSpaceTerms` hashes terms files with |
| `<data>/git-hooks.json` | the hooks folders `orch guard git-hook --install --apply` wrote to, which `orch uninstall` reads ([install.md](install.md#uninstall)) |
| `<data>/qdrant/`, `bin/qdrant`, `qdrant-api-key` (0600) | vector store, engine binary, API key |
| `<data>/models/minilm/` | embedding model |
| `<data>/sessions/` | session records and checkpoints (YAML), per-session hook state |
| `<data>/handoff/` (0700) | work hooks left for orchd; `failed/` after 8 attempts; `pr-sweep` request |
| `<data>/events/` | JSONL event streams (`queue`, `routing`, `pr-babysitter`, per session; `spaces`, the operator's, 0600: enforcement switch changes and refusals) |
| `<data>/pr_babysitter_state.json`, `routing_evaluator_state.json` | subsystem state |
| `<data>/marketplaces/orch-pinned/` | the orch-owned Claude Code marketplace pinning cc-safety-net |
| `<data>/repos/`, `tasks/`, `codex/`, `migrations/`, `eval/`, `backups/` | repo clones, task scratch, Codex state, migration markers, eval runs, install backups (0600 files) |

### `orch.db` schema

| Table | Columns (abridged) |
|---|---|
| `meta` | key, value |
| `tasks` | id, agent, body, result, status, updated_at, created_at, cost_usd, duration_ms, turns, session_id, models, prs, verification, task_kind, provider, model, effort, rating, rated_at, pr_outcome, pr_checked_at |
| `sources` | id (`<kind>\|<uri>`), kind (web/repo/owner), uri, scope, tags, owner, refresh_secs (86400), last_fetched, status |
| `docs_owners`, `docs_repos`, `doc_hashes` | GitHub owners and cadence; per-repo HEAD; content hash per `repo://` URI |
| `providers`, `models` | provider state; model registry (tier, efforts, visibility, state) |
| `routing`, `routing_history` | current table (kind, rank, provider, model, effort, rationale, evidence_n, pinned); prior generations |
| `config_values`, `config_import` | orch's settings that differ from a default (key, JSON value, updated_at, updated_by); whether the old config.yaml was imported ([config.md](config.md)) |
| `session_pins` | session_id (key), harness, harness_pid, harness_started (unix ns), first_cwd, main_checkout, space, policy_revision, pinned_at, ended_at, inherited_from, resumed_at, exited_at ([session pins](#session-pins)) |
| `spaces_enforcement`, `spaces_enforcement_log` | layer (key), state, set_at, set_by, until, previous; every change with at, layer, state, previous, by, until, expired ([enforcement switches](#enforcement-switches)) |
| `spaces_terms_rules` | rev (key), at, by, action, rule_id, rules (JSON), hash; one row per change of the [outbound rules](#outbound-rules) |
| `settings_items` | provider, kind, identity (key), enabled, origin (`orch`/`you`/`found`), payload (JSON), present, removed_at, created_at, updated_at ([settings.md](settings.md)) |
| others | `spaces_revisions`, `spaces_applied`, `spaces_org_bindings` and `spaces_retags` ([config.md](config.md#spaces-policy), [memory.md](memory.md#retag)); `toollog_anchors`, `toollog_cuts` and `toollog_copy_started` ([command log](#command-log)); `github_scopes`, `pr_landings` and `pr_reviews` ([tasks.md](tasks.md)); `session_files`, `prune_state` and `prune_confirm` |

## Invariants

- Clients stay thin; every long-lived component is a named supervised unit, not a bare goroutine.
- The socket (0600) is the trust boundary; destructive operations gate server-side, and
  operator-only RPCs refuse queued callers server-side.
- Bad requests fail at the RPC; nothing invalid becomes durable.
- Task-completion events carry no result text (results may be steered by an untrusted repo).
- Credentials orchd holds (the Qdrant key) are removed from child agent environments.
- Counts saturate rather than wrap.
