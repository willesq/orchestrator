# Background tasks and model routing

## Background tasks

`orch dispatch "<task>"` or the `queue_dispatch` MCP tool records a durable task. The worker
runs it as a headless session (`claude -p --agent <agent>`, default `dev`) in the directory it
was dispatched from. The agent's final message is the result: `complete`, `failed`, or `blocked`
if it starts with `BLOCKED:`. Read results with `orch tasks`, `orch task <id>`, or `queue_read`;
`orch tasks --stats` summarizes cost, run time and success per agent.

The worker is on by default. It runs only tasks that were dispatched, never with
`bypassPermissions`, and its sessions cannot dispatch more. To turn it off, set **Parallel tasks**
to 0 in Orch.app (Settings → Tasks) and restart orchd.

A config.yaml written by an older orch may have said `enabled: false` only because that orch saved
every key. orch imports such a file as it is, so a worker that was off stays off; set **Parallel
tasks** above 0 to turn it on.

**Accepted risk:** `orch install` pre-approves the queue MCP tools, `queue_dispatch` included. A
prompt injection in an interactive session can therefore dispatch a task the worker runs
unattended, in auto permission mode, in any directory. The bounds:
- queued sessions cannot dispatch more;
- `queue.max_active` caps what is in flight;
- a task that sat a day without running is stopped rather than started.

To require a prompt for each dispatch, add `mcp__queue__queue_dispatch` to your Claude Code
`permissions.ask` list, or turn the worker off.

Watching and steering a task:

```sh
orch task <id>            # for a pending or running task: running / waiting / ⚠ stalled,
                          # its process, how long, last activity, session, and how to open it
orch task <id> --retry    # run it again; its session resumes where it left off
orch task <id> --cancel   # stop a pending or running task
orch prs watches          # the PRs orchd watches for review
orch prs stop <pr-url>    # stop watching one; no new reviews start and nothing more is posted
```

A PR watch also ends by itself: when the PR is merged or closed (moving between draft and open keeps
it), and after 14 days, with a note saying so. Choose to review the PR again in Orch.app for another 14
days.

orchd checks each reviewed PR out itself and starts the reviewer with the repo's project
instructions, skills and agents from the default branch, never from the PR. The PR's own
`CLAUDE.md` and `.claude/` changes are reviewed as part of the diff. **Review setup** on the PR's
review card in Orch.app changes that per PR: take the instructions from the PR's base branch, its
head or nowhere, compare against the default branch to review a whole stack, and choose whether the
repo's Claude Code settings, hooks and MCP servers apply. By default they apply only to your own
repos and repos bound to one of your spaces; otherwise orchd removes them from its checkout. Repos that keep their instructions in `AGENTS.md` should import it from
`CLAUDE.md` with a single `@AGENTS.md` line.

`orch tasks` marks a task nothing is running as `⚠ stalled`. In Orch.app, the Tasks tab updates
live as tasks change (orchd streams them; no refresh needed). It shows the same running, waiting or
stalled state, with **Retry**, **Cancel…** and **Copy Resume Command**.

Settings are changed in Orch.app (Settings → Tasks):

| Setting | Default | Meaning |
|---|---|---|
| `queue.worker.permission_mode` | `auto` | `auto`, `dontAsk`, `acceptEdits` or `plan`; anything else, including `bypassPermissions`, fails the task |
| `queue.worker.timeout` | `60m` | Per task |
| `queue.worker.scratch_retention` | `168h` | How long a finished task's own folder is kept for Retry, then removed |
| `queue.worker.max_concurrent` | `1` | Tasks running at once, 0 to 50; 0 turns the worker off |
| `queue.max_active` | `20` | Pending plus running, 1 to 50; dispatch fails beyond it |
| `queue.worker.allowed_tools.claude` | read-only set | Permission rules granted without asking |
| `queue.worker.codex.enabled` | `false` | Also run tasks routed to Codex |

How tasks behave:

- **Verification.** For repos listed in `queue.worker.verify.repos`, each checkout the task
  changed is tested with its own command (make `test`, `go test ./...`, `cargo test`, or the
  `package.json` script) in a minimal environment. On failure the session is resumed once to fix
  it (`queue.worker.verify.retries`); if it still fails, so does the task.
- **No retries.** A failed task may already have pushed or opened PRs, so it is not rerun.
- **Restarts resume.** A task cut off by an orchd restart (or `orch restart worker`) is run again
  by its workflow once the worker is back, and resumes its own session. When the worker starts it
  also settles anything a stopped worker left behind: a task interrupted under an older orch is
  resumed, one whose workflow failed is marked `failed` with the reason, and one with no run at
  all is marked `interrupted` with how to retry it. A task is never left `in_progress` with
  nothing running it.
- **Bounded fan-out.** Queued sessions can't dispatch more tasks; `queue.max_active` is the
  hard limit.
- **Isolation.** Sessions don't receive the vector store's API key. Task bodies and results are
  redacted and capped at 64 KiB, and the session digest shows a task's status, never its result
  text.

## Model registry

```sh
orch model refresh                       # discover from each CLI's local cache
orch model list [--provider codex] [--state enabled]
orch model enable codex/gpt-6.1-sol
orch model tier codex/gpt-6.1-sol fast   # frontier | balanced | fast
orch provider enable codex
```

Discovery reads only model fields from each CLI's local cache, never account data. A discovered
model stays inert until you enable it, so a vendor release can't redirect your work. Your
enable/disable and tier choices survive refreshes. Claude Code is enabled by default; Codex is
not.

## Routing

A task can name a kind: `code`, `review`, `docs`, `research`, `ops`, `classify`, `test`,
`adversarial`. The routing table ranks enabled models per kind.

```sh
orch routing evaluate [--explain code]    # propose a table; writes nothing
orch routing apply | rollback | show
orch routing set docs claude-code/sonnet  # pin a kind
orch dispatch --kind code "<task>"
orch dispatch --model claude-code/opus "<task>"
```

- **Policy is config.** `routing.kinds.<kind>` sets each kind's preferred tier (frontier for
  code, review and adversarial; balanced for research, docs, ops, test; fast for classify).
  `routing.providers` orders and limits providers.
- **Evidence moves ranks.** A task's outcome comes from your rating
  (`orch task <id> --rate good|rework|bad`), else from what happened to the PRs it opened, else
  `bad` if it failed. After `routing.min_evidence` outcomes (default 5), a model's success rate
  is blended into its rank. Speed never counts.
- **Proposals, not surprises.** The `routing-evaluator` runs weekly and reports new models and
  proposed changes in the session digest. It applies nothing unless `routing.auto_apply` is on,
  and `orch routing rollback` undoes any change.
- **Fixed at dispatch.** The model is chosen when a task is queued and kept if it resumes.
- **Only you change it.** Routing, model and rating commands refuse inside a queued task, and
  orchd refuses ratings, further dispatches and RAG writes from task sessions. A task's report
  ends with a `## For RAG` section of proposed memories; the session that reads the result
  reviews them and ingests what you approve.
- **Agents can ask.** The `model_recommend` MCP tool returns the model for a kind and why.
