# macOS app

`Orch.app` is a menu bar app for orchd. It is a client like `orch`: it dials the daemon's Unix
socket over gRPC and never opens `orch.db`, `workflows.db` or Qdrant itself, so every rule the
daemon enforces (redaction, delete confirmation, migration locks) applies to it too. The source
lives in [`macos/`](../../macos/), a Swift package.

## Layout

| Target | Contents |
|---|---|
| `OrchKit` | Everything testable: the generated orchd client (`Generated/`), the Dashboard timeline (`Activity`), the connection (`DaemonClient`), health classification (`Health`), polling (`DaemonMonitor`, `PRMonitor`), PRs, attention and the tray icon (`PullRequest`), memory search, sources and browsing (`Memory`, `MemoryModels`, `MemoryBrowse`, `MemoryBrowseModels`, the typed-filter parser `MemoryFilters`, a hit's details `SearchHitDetail`, `DaemonClient+Memory`), tasks and dispatch (`Tasks`, `TaskModels`), GitHub scopes and activity (`GitHub`, `GitHubModel`), the PRs board lanes (`PRBoard`), handing PRs to agents (`PRHandoff`, `PRHandoffModel`), system metrics, logs and the status report (`System`, `SystemModel`), docs and registered sources (`Catalog`, `CatalogModels`), orch's settings (`Config`), the docs opt-in (`DocsOwners`), the safety net (`SafetyNet`), the harness integration switch (`HarnessIntegration`), the enforcement switches, the directory validator and the spaces' logins (`Spaces`, `SpacesModel`, `SpaceLogins`), the Spaces pane's Overview and badge (`SpacesOverview`, `SpacesOverviewModel`), its advanced editors (`SpacesEditor`, `SpacesEditorModel`, `SpacesPolicyEdit`, `SpacesAccess`, `SpacesRootsTree`, `SpacesRules`, `SpacesCoverage`), command palette matching (`CommandPalette`) and its Spaces entries (`SpacesPalette`), direct-message search (`DirectMessages`), the operator unlocks (`Unlocks`), the outbound rules (`OutboundRules`), the per-feature model store (`FeatureStore`), companion window geometry (`CompanionLayout`), fitting panes to the window (`AdaptiveLayout`), markdown rendering (`MarkdownRenderer`), the login item (`LoginItem`), daemon control (`DaemonControl`), and socket path resolution (`OrchPaths`) |
| `OrchApp` | The SwiftUI `MenuBarExtra`, the main window (`MainWindow`, `DashboardView`, `ActivityTimeline`, `SystemView`, `LogsView`, `MemoryView` (with `MemorySearchPane`, `MemoryBrowsePane`, `MemoryFilterBar`, `MemoryHitViews`, `MemoryFeature`), `DocsView`, `SourcesView`, `TasksView`, `GitHubView`, `PRsView`, `PRBoardView`, `PRHandoffCard`, `SettingsView`, `DocsOwnersSection`, `GitHubScopesView`, `ClaudeView`, `SafetyNetView`, `SpacesSection`, `SpacesView`, `SpacesEditorView`, `DirectMessageSearchView`), the connection (`AppClient`, `UnreachableDaemon`), the ⌘K command palette (`CommandPaletteView`, `PalettePanel`), the companion column (`CompanionView`, `WindowControl`), panes that fit any width (`AdaptiveSplit`, `FlowLayout`), and notifications (`Notifier`) |
| `OrchKitTests` | Swift Testing suites, including a round trip against a fake orchd on a temporary socket |
| `OrchAppSnapshots` | Renders app views to PNGs in light and dark from sample data, with no orchd; runs only when `ORCH_SNAPSHOT_DIR` is set (see [Snapshots](#snapshots)) |

### Adding a feature

`AppModel` (`OrchApp.swift`) holds the models of the features that predate SP-081. A feature
added since then changes none of its lines, so features built in parallel add files:

- **API:** a protocol and `extension DaemonClient: <Feature>API` in OrchKit
  (`DaemonClient+<Feature>.swift`). In the app, the feature's own file adds an accessor on
  `AppClient` (`AppClient.swift`: the live client or `UnreachableDaemon`, the stand-in used when
  the transport cannot be built) that returns either case as `any <Feature>API`, and
  `extension UnreachableDaemon: <Feature>API`, whose methods `throw failure`. The compiler checks
  that both conform. `AppClient.core` is the composition the older models share; it gains no new
  protocol.
- **Model:** an `extension AppModel` property that returns
  `features.get { <Feature>Model(api: client.<feature>) }`. `FeatureStore` (OrchKit) builds it on
  first use and keeps that one instance; a build may ask for other features but not for itself.
  A feature that must run from launch asks for itself once in `AppModel.start()`.
- **Fake orchd:** the feature's tests serve its RPCs from their own `RegistrableRPCService`
  through `withFakeOrchd(services:)` instead of adding to `FakeOrchdService`.

## Connection

- **Socket path:** the same as `internal/paths`: `ORCH_SOCKET`, else `ORCH_DATA_DIR/orchd.sock`,
  else `$XDG_DATA_HOME/orch/orchd.sock`, else `~/.local/share/orch/orchd.sock`.
- **Connection:** the app keeps one HTTP/2 connection (grpc-swift 2, POSIX transport, plaintext).
  The socket's 0600 mode is the trust boundary, as for every other client. The transport
  reconnects when orchd restarts and recreates the socket.
- **Deadlines:** each call has a 3 s deadline, matching `orch status`, except where a call says
  otherwise (searches 15 s; listing sources, collections and browse pages 30 s; long writes more).
- **Codegen:** `make proto` generates both the Go and the Swift client code. The Swift protoc
  plugins are built from the versions pinned in `macos/Package.resolved`, so generated code
  always matches the runtime the app links. CI fails if the committed Swift no longer matches
  `orchd.proto`.

## Health

`DaemonMonitor` calls `Status` every 10 s. The tray icon shows one of four states:

| State | When |
|---|---|
| unknown | before the first check |
| healthy | reachable, and no unit is `failed` or carries an error |
| degraded | reachable, with at least one `failed` unit or one recording an error; `stopped` does not count, because stopping a unit is deliberate |
| down | the call failed (no socket, refused, or past the deadline) |

## Needs you

`PRMonitor` calls `ListPRs` every 60 s. The babysitter refreshes its cache every 10 minutes, so
polling the cache costs nothing. The menu shows up to eight PRs that need the user, most urgent
first, each with its reason (see the PR babysitter in [tasks.md](tasks.md)). Clicking one opens it.

- **Opening PRs:** the app only opens URLs of exactly the form
  `https://github.com/<owner>/<repo>/pull/<n>`: no port, credentials, query or fragment. It hands
  them to the system to open, so nothing else should get through.
- **Badge:** the icon becomes a bell with a count while orchd is healthy and something needs the
  user. A degraded daemon keeps its warning icon with the count. A down or unknown daemon hides
  the count, because the list would be stale.
- **Notifications:** one per PR that newly needs the user, or now needs them for a different
  reason. Nothing is posted for what is already waiting at launch. More than three at once become a
  single "N PRs need you" summary. Clicking a PR's notification shows that PR in the GitHub tab's
  PRs pane; the summary shows the PRs pane narrowed to Needs action. A new review verdict posts its
  own notification ("Review verdict: Approve", the repo and number, the reason cut to 240
  characters), polled by `ReviewMonitor` from `ListPRReviews` every 20 s for the whole app; none is
  posted for verdicts that already existed at launch. A failed poll keeps the
  last good list, so a briefly unreadable cache cannot make every PR look new. Notifications need the app bundle, so a bare `swift run` binary skips them.
- **Refusals** (spaces SP-048): `RefusalMonitor` reads the operator's `spaces` event stream
  (`<data dir>/events/spaces.jsonl`, the data dir as `OrchPaths` finds it) every 5 s from where it
  ended when the app started, so only refusals made while the app runs are announced. Each tool
  call the spaces guard or the outbound terms check refused posts "Tool call refused", with the
  space and tool as the subtitle and the rule, session and (for a term) the term's space, line and
  hash as the body ([hooks.md](hooks.md#refusal-events)); more than three in one poll become one
  "N tool calls refused" summary naming their spaces. Clicking one opens Settings > Spaces. The
  stream is a file any process running as the user can append to, so `RefusalStream` takes only
  whole lines whose every field has the shape orch writes, and reads at most 1 MiB per poll. The
  monitor keeps the latest 20 (`recent`) for a future list; the menu's Needs you list still shows
  PRs only.

## Spaces

The app hides its spaces UI while memory spaces are switched off. `DaemonStatus.spacesState` comes
from `Status`, and `spacesOff` is true for `off`; an orchd that predates the switch reports
nothing, which counts as on. While spaces are off:

- the sidebar has no Spaces pane and no badge, so there is no "Not set up" dot;
- the tray shows no enforcement banner or switches;
- Settings → Spaces shows only the switch. That is the `spaces.enabled` setting, whose
  confirmation names what turning it off does.

The app shows the spaces enforcement switches ([config.md](config.md#spaces-policy), SP-070) and checks where a
folder's content goes (`ExplainPlacement`, SP-022). orchd decides everything: the app only reads
and asks.

- **Switches:** Settings → Spaces lists every layer `GetEnforcement` returns (memory filtering,
  tool guard, outbound terms, sandbox rules, tool hooks) with a dot (enforcing or not), its state,
  since when and who set it, any problem orchd reports, and a live countdown for a timed switch
  ("reverts to block-other-jobs in 14:59"). Each layer's menu lists its states, each with a
  duration: until changed, 15 minutes, 1 hour, 4 hours or 24 hours (`for_seconds`). A state that
  stops the layer enforcing (off, or the guard's log) is confirmed first, naming how long it lasts;
  a stricter one is sent at once. `SetEnforcement` is operator-only, and under a policy orchd
  recognizes the installed app by its code signature (D-71); orchd's refusal (for example, a copy
  started from an agent's terminal, or a build orchd does not recognize as Orch.app) shows under
  the layer, as do the notes it returns.
- **Kept current:** `EnforcementModel` reads `GetEnforcement` every 10 s for the whole app, just
  after a timed switch's expiry when that comes sooner, after every switch, and when Settings →
  Spaces or the menu bar panel opens. A switch made with `orch spaces enforce` shows within 10 s.
- **"Enforcement off" banner:** while any layer is relaxed, a banner names each one with its state
  and time left. It sits above every Settings section (with **Show Switches**) and at the top of the
  menu bar panel, and the Spaces section in the Settings list gets a warning dot.
- **Menu bar panel:** the switches in compact form, with **Spaces Settings…** to open the section.
- **Operator unlocks** (SP-077, [daemon.md](daemon.md#operator-unlock)): `UnlocksModel` reads
  `ListUnlocks` every 2 s for the whole app, and the menu bar panel lists what it returns below the
  banner. A pending request shows the command line, its terminal (tty), the process and its
  executable, its parents, how long it asks for, and what confirming allows (operator commands, but not
  weakening protection, D-78), with **Deny** and **Confirm…**. Confirm asks for Touch ID or the login password
  first (`DeviceOwnerConfirmer`, LocalAuthentication; the prompt names only the duration and PID;
  a cancelled or failed check sends nothing), then sends `ConfirmUnlock`. A confirmed request then
  shows the code orchd made for it, to type in the terminal that asked (named by its tty), with
  **Cancel**; an active
  unlock shows a live countdown and **Lock**. New requests post one notification (a later one
  replaces it) naming only the process and duration, none while screen-share-safe mode is on.
  orchd answers these RPCs only for the installed, signed app; an empty or refused list shows
  nothing.
- **Outbound rules** (SP-075): Settings → Spaces lists the [outbound terms check's
  rules](hooks.md#outbound-rules) from `ListOutboundRules`: every baseline rule with a switch and what
  it does (marked when switching it off reads commands strictly), then the rules the operator added
  by id and kind, each with a switch and a remove button, and a form to add one (kind, and a secure
  field for its value, cleared once orchd took it; the new rule's id is shown, never its value).
  Switching a baseline rule off relaxes the check, so it is confirmed first; anything else is sent
  at once through `ChangeOutboundRule`. orchd's refusal (operator-only) shows under the rule or the
  form. A warning says when the terms layer is off (from the switches above, so no rule applies) or
  when orch.db's rules cannot be read. `OutboundRulesModel` (held by `EnforcementModel`) reads the
  rules when the section opens and takes each change's answer. `SpacesAPI.outboundRules` defaults to
  unavailable, shown in place of the list. Tests: `OutboundRulesModelTests`; snapshot
  `outbound-rules-{light,dark}.png` (`SpacesSnapshots`).
- **Logins** (SP-074.3, D-59): Settings → Spaces lists each space of the applied policy with the gh
  login and Claude Code configuration it uses: the default one or its own (with the folder), the
  state orchd read (logged in, not logged in, refused, unknown), the gh account and where its token
  is stored (keyring or file), Claude Code's sign-in method, and what to fix. A space with a login
  that is not working gets a warning mark. `SpaceLoginsModel` (held by `EnforcementModel`) reads
  `ListSpaces`'s `logins` when the section opens; `ListSpaces` is operator-only, so a refusal shows
  in its place. Values are status metadata only, never a token, and go through `displaySafe`.
  `SpacesAPI.spaceLogins` defaults to none, so sources without it show no section. Tests:
  `SpaceLoginsTests` (one-login and two-login layouts).
- **Check a folder:** type a path (`~` expands to the home folder) or **Choose…** a folder or
  file, and the app asks `ExplainPlacement`. It shows every root holding it from shallowest to
  deepest with its space and kind (the deepest marked), the git remote with its effect (marked
  when it changes the result: a stricter remote, a conflict, or a repo not verified public), the
  effective space or quarantine or conflict, the deciding rule and reason, and where a session
  started there writes and reads. Relative paths are refused before asking. Every string from orchd
  goes through `displaySafe`.
- **Tests:** `PlacementValidatorTests` replays `Tests/Fixtures/placement-explanations.json`,
  `ExplainPlacement`'s answers for the nested-root fixture (`~/code` public, `~/code/willesq`
  private, `~/code/company1` isolated) at 12 paths, through the fake orchd and the app's client,
  and checks the validator's chain and result equal each answer.
  `TestAppPlacementFixtureMatchesExplainPlacement` in `internal/daemon` fails when the fixture no
  longer matches what orchd answers; `ORCH_UPDATE_APP_FIXTURE=1 go test ./internal/daemon -run
  TestAppPlacementFixture` rewrites it.

### Spaces pane: Overview (SP-051)

The sidebar's **Spaces** pane shows the applied policy at a glance (`SpacesView`,
`SpacesOverviewModel`, `SpacesOverview`). It reads `ListSpaces`, then, when a policy is applied,
`ListSessions`, `SummarizeToolLog` (last 7 days) and `DiffSpaces` (only its unconfirmed GitHub
orgs). All four are operator-only in orchd, so the pane works in an app the user opened.

- **Header:** the applied revision and any newer draft, the **Basic / Advanced** switch (kept in
  user defaults as `spacesDetail`) and **Screen-Share Safe…**.
- **Needs you:** conflicts, quarantine, drift, relabel progress and refusals. A live session pinned
  to quarantine is a conflict when `ExplainPlacement` on its first folder answers `conflict` now (at
  most 20 asked per refresh; the rest count as quarantine); otherwise it is quarantine, as is every
  applied GitHub org whose new content goes to quarantine until confirmed. Drift is a saved draft
  not applied, an applied revision changed outside orchd, or a policy orchd cannot read. Relabel
  progress shows while a relabel started from the pane runs (see **Relabel now** below); Relabel
  answers only when it ends, so it names the chunks being relabelled rather than a percentage.
  Refusals are the guard's refused calls over 7 days.
- **Relabel now (SP-079, D-76):** under a policy, content stored before an apply is labelled for an
  older revision and sessions cannot read it until it is relabelled; orchd never relabels on its
  own after an apply, and a terminal is not the operator (D-71). `SpacesRelabelControl` (driven by
  `SpacesRelabelModel`, given to the window through the SwiftUI environment) counts stale chunks with
  `Relabel` without `apply` when the pane shows and whenever the applied revision changes, and shows
  "N stored chunks are labelled for an older policy" with **Relabel Now** only while some are. The
  button calls `Relabel` with `apply` as Orch.app, the operator; while it runs the control shows a
  spinner and the chunk count, and the Overview's needs-you strip and the sidebar badge show the
  run (the model's `progress` feeds `SpacesOverviewModel`'s relabel progress). Leaving the pane does
  not stop it. When it ends the model counts again: with nothing stale the control says what the run
  updated and moved; otherwise it shows the chunks still stale with the button. A refused call,
  a run that stopped early (`error`) or left chunks stale (`failed`) shows why, and nothing is
  tried again until the user presses the button; a failed count shows why with **Check Again**.
  With nothing stale and no run this session, the control is absent. It is hidden in
  screen-share-safe mode, since the counts cover every space; it shows counts only, never the
  run's per-space transitions.
- **Space cards:** kind ("Isolated · job", "Private · personal", "Public · readable everywhere"),
  GitHub orgs and folders, and live sessions, tool calls, directory moves (with moves into another
  space) and refusals over 7 days. Advanced adds web prefixes, chat tenants, the gh profile folder,
  the outbound terms file's path (never its terms) and the other spaces it reads. Chunk counts per
  space wait for a collection per space (SP-024).
- **Sessions:** every live pin with its harness, short session ID, state (active, idle, unpinned),
  space, first folder (`~` for home), tool events, refusals and last activity; Advanced adds ended
  sessions and harness PIDs. Basic hides detail, never something that needs the user.
- **Fitting:** an `AdaptiveSplit` with the spaces beside the sessions, or one at a time behind a
  Spaces/Sessions picker when narrow; the header wraps at the 320 pt companion width.
- **Sidebar badge:** the most pressing of conflicts (red count), quarantine (orange count), drift
  (orange dot), then relabel progress (accent dot), in that order (`SpacesBadge.pick`); "Not set up"
  (grey dot) with no policy applied. `SpacesOverviewModel` reads every 60 s from the moment the
  window opens, and when the pane shows or "Refresh everything" runs.
- **Screen-share-safe mode (D-21):** **Screen-Share Safe…** picks one space. The model then keeps
  only that space's card (without the spaces it reads), its own sessions, drift and its own
  refusals: other spaces' data is dropped before it is stored, and conflicts, quarantine and relabel
  progress, which are about other spaces' content, are neither shown nor asked about. The window
  shows the Spaces pane alone (the sidebar lists only Spaces, the companion column shows the pane),
  ⌘K does nothing, no notification is posted, and the links into Settings (whose validator answers
  for every space) are hidden. A failed read shows a fixed message rather than orchd's, which could
  name another space. Filtering uses orchd's own space names, not their display-safe form.
  **Show All Spaces** ends it. The choice is kept in user defaults (`spacesShareSafe`), so a
  relaunch during a share stays safe. The other panes' models keep loading in the background but
  nothing of theirs is drawn. Not covered yet: the menu bar panel (RC-500).
- **Tests:** `SpacesBadgeTests` checks the badge order over every combination; `SpacesOverviewTests`
  checks the cards, sessions and needs-you strip in both modes, and that in screen-share-safe mode
  nothing the model holds names, paths or counts of another space
  (`screenShareSafeModeHoldsNothingOfAnotherSpace`). `SpacesPaneSnapshots` renders the pane at both
  widths in light and dark (see [Snapshots](#snapshots)). `SpacesRelabelModelTests` checks the
  control's states, the run's progress in the Overview and badge, and that a refused or failed run
  is not retried; `SpacesRelabelClientTests` checks the RPC through the fake orchd;
  `SpacesRelabelSnapshots` renders the control with stale chunks, during a run and after it
  (`spaces-relabel-{stale,running,done}-{default,companion}-{light,dark}.png`).

### Spaces pane: Activity and Review (SP-054)

An **Overview / Activity / Review** switch above the pane picks the page. Screen-share-safe mode
hides the switch and shows only the Overview, since the other two name every space's sessions and
bindings.

- **Activity** (`SpacesActivityView`, `SpacesActivityModel`, `ActivityRow`): the pinned sessions from
  `ListSessions` (ended ones included, most recent first) beside the chosen session's command log
  from `ListToolEvents`, newest record first. Each row shows the time, the tool (or "Directory
  move", "Events lost", "Session ended"), the folder it ran in, the command or its targets, and
  orchd's decision with its rule: refused (red), "would refuse" or not enforced (orange), logged.
  A directory move shows its two folders. **All / Directory Moves / Refusals** filters the rows.
  The log is read 5 pages of 1,000 records at a time; **Load More** reads the next; at most
  20,000 rows are kept, the oldest dropped first. Moves are the
  hook's cwd-changed events only; a Bash `cd` is a call, not a move (RC-62). A harness process with
  no pin has no row: `ListSessions` does not name its process chain (RC-70). The text shown is what
  orchd stored, already credential-redacted and capped.
- **Review** (`SpacesReviewView`, `SpacesReviewModel`, `SpacesReview`, `PolicyDoc`): `DiffSpaces`'
  newest draft against the applied revision, one line per space, binding and setting: `+` added,
  `−` removed, unchanged lines dimmed. A banner says the draft is pending, when and by whom it was
  saved (you, or an agent session), and that nothing in it is enforced; drift from `ListSpaces`
  (an applied revision changed outside orchd, a policy orchd cannot read) shows as a red banner.
- **Per-line validation:** each problem orchd reports is put on its line from its rule, its space
  and the value its message quotes (Go `%q`; roots compared after expanding `~` as orchd does), or,
  for `public_paths`, the entry number the message gives (a non-public space listing any has no
  single line). A
  space-level problem (bad or duplicate name) marks the space's line; `unknown_kind` its kind; a
  problem whose line cannot be found is listed under **Other problems**. Every problem blocks
  Apply, as orchd refuses to apply a draft with any.
- **Excluding invalid lines:** **Drop N Invalid Lines** reverts each marked line to the applied
  revision (an added value or space is removed, a changed setting gets its applied value back) and
  saves the result with `SetSpacesDraft` as a new revision, which the page then shows for review.
  Everything else in the draft, including fields this app does not know, is kept. A marked line
  the applied revision already has (for example a root that a newly added root now contains) is
  not dropped for the user, since removing it could move content to a less strict space; nor is a
  line in a conflict between two spaces (a duplicate name, an org, prefix, tenant or root bound
  twice, an isolated root inside another isolated space's root), since dropping a side picks which space wins; nor
  is a binding the applied revision has in any space, or a new space carrying one (a binding
  moved or a space renamed), since dropping it would leave that binding unbound rather than back
  where it was. Such lines say to fix the draft instead.
- **Effect counts:** spaces added, removed and changed, bindings and settings added and removed,
  and invalid lines. Live sessions keep their pins. Chunk, PR and task counts would need an RPC
  (RC-1050).
- **Apply:** enabled only with no problems. It names the revision shown (`reviewed_revision`), so a
  newer draft saved meanwhile is refused by orchd, not applied in its place. A draft an agent
  session saved needs **I reviewed this draft**, sent as `accept_agent_draft`. Dropping lines from
  an agent's draft needs that tick first: the saved revision is the user's own, and orchd records it
  as the operator's (RC-1052). Unconfirmed GitHub orgs can be confirmed (`confirm_github_orgs`). Before calling
  orchd, Apply asks for Touch ID or the login password through the system sheet
  (`SystemAuthentication`, LocalAuthentication's `deviceOwnerAuthentication`); cancelling sends
  nothing. That prompt is a speed bump against an unattended screen; orchd's operator check (only
  Orch.app under a policy, D-71) is the gate. After an apply the Overview reads again.
- **Not yet:** discarding a draft (no RPC: save the applied policy again as a draft with
  `orch spaces draft`), and process-chain logs.
- **Tests:** `SpacesReviewTests` (lines, every rule's line, exclusion, unchanged lines not dropped,
  unknown fields kept), `SpacesReviewModelTests` (drop then apply sends the reviewed revision, a
  stale review is refused, authentication runs first and a cancel calls nothing, agent drafts need
  acceptance), `SpacesReviewClientTests` (the four RPCs over a fake orchd) and
  `SpacesActivityTests`. `SpacesActivityReviewSnapshots` renders both pages, plus the review after
  dropping, at both widths in light and dark.

### Spaces pane: Edit (SP-053)

The pane's switch gains **Edit**: the advanced editors (`SpacesEditorView`, `SpacesEditorPages`,
`SpacesEditorModel`), hidden like Activity and Review in screen-share-safe mode. The model comes
from `AppModel.spacesEditor` (`features.get`, `SpacesEditor+App.swift`) through the SwiftUI
environment, on its own `SpacesEditorAPI` (`DaemonClient+SpacesEditor.swift`).

- **What is edited:** the newest draft from `DiffSpaces`, else the applied revision, as a JSON
  document (`SpacesPolicyEdit`), so fields this app does not know survive. **Save Draft** sends it
  with `SetSpacesDraft`; nothing is enforced until **Review & Apply…** opens the Review page, which
  applies it with Touch ID and orchd's operator check (D-71/D-78). A reload keeps unsaved edits;
  **Revert** drops them. The header names the revision edited (and an agent's draft) and orchd's
  problems with the last save.
- **Off state:** while memory spaces are off (`Status`' `spaces.state`) the page says nothing here
  is enforced and that a draft takes effect once spaces are on and applied, with **Open Spaces
  Settings** for the switch only the operator can use; while they turn on it says the store is
  being split. Relaxed enforcement shows the usual banner. The sidebar still hides the pane while
  spaces are off (see [Spaces](#spaces)), so the notice shows when the state changes under an open
  page.
- **Spaces:** each space's name, kind, GitHub owners, roots, public paths (public spaces, D-65),
  web prefixes, chat tenants, gh profile, Claude Code folder and terms file path, with its chunk
  and stale counts from `Status`' `spaces.counts` (RC-1101), and a form to add a space; removing
  or renaming one updates the other spaces' reads and `public_root_sessions`. Above them, the
  **roots tree** (`RootsTree`): every root nested by folder with its space and kind, and each root
  orchd would refuse marked with why, mirroring `checkRoots` (bound twice, less strict than a root
  above it, inside another job's root, not a full path). A marked root blocks **Save Draft**.
- **Terms, write-only (INV-07):** each space shows its terms file as `GetSpaceTerms` describes it:
  term count and a keyed fingerprint, or the line orchd cannot parse. **Replace Terms…** opens a
  sheet whose text lives only in that sheet's state; it is sent with `SetSpaceTerms`, cleared, and
  never shown again. Only an applied space's applied `terms_file` can be written, so a new path is
  saved and applied first.
- **Access:** the reads matrix (`ReadsMatrix`). A space reads itself and every public space; a
  public reader, and any read of an isolated space, is locked (orchd's `public_reads`,
  `isolated_reads_isolated` and `private_reads_isolated`); a private space may read another; a job
  (isolated) may read a private space after a confirmation that names what it shares. A locked read
  the document lists anyway is marked, can only be switched off, and blocks saving. Below it, where
  each kind of content goes and who reads it (`ContentKindRule`): orchd's fixed classifier rules,
  as the policy has no per-kind settings.
- **Rules:** **Where would this go?** (`PlacementTester`) takes a path (`~` expands), a web
  address, owner/repo or slack:/teams: tenant and shows `ExplainPlacement`'s answer for the applied
  policy. The generated rules (`GeneratedRule`) list each binding as a rule, roots deepest first,
  with how many of the sources `ListSources` returns (up to 2,000) its URI names (`file://` under
  a root, `repo://<owner>/`, a web prefix, `slack://`/`teams://`); public paths decide per file and
  show no count.
- **Coverage:** per harness (`HarnessCoverage`), what its hooks give spaces (Claude Code: pins,
  the tool guard and directory moves; Codex: no moves; Gemini CLI: none, D-20) with the live pinned
  sessions, running unpinned processes, tool calls and refusals from `ListSessions`, the tool-hooks
  layer's problem, and the enforcement switches (`EnforcementRow`, confirmed as in Settings). Which
  hook events are installed per harness is still only in `orch status`.
- **Sources:** quarantine (`ListQuarantine`) first, then `ListSources`, filterable, each with
  **Retag** to an applied space or quarantine. Every retag is confirmed with what it does (into a
  public space, out of quarantine, possibly out of a job's space) and sent with `confirm` and, for
  a quarantined source, `expect_from`; orchd's refusal shows in the header.
- **Tests:** `SpacesAccessTests` (every matrix cell against orchd's rules; locked cells cannot be
  enabled, SP-053.1.a1), `SpacesTermsTests` (no model property holds a fixture term after sending
  them, SP-053.1.a2), `PlacementTesterTests` (the tester equals `ExplainPlacement` for every case of
  `placement-explanations.json` and `placement-tester.json`, SP-053.1.a3), `SpacesRootsTreeTests`
  (each refused nesting is marked and nothing is saved, SP-053.1.a4), `SpacesPolicyEditTests`,
  `SpacesRulesTests`, `SpacesCoverageTests`, `SpacesEditorModelTests` and
  `SpacesEditorClientTests`. `TestAppTesterFixtureMatchesExplainPlacement` in `internal/daemon`
  keeps `placement-tester.json` (web pages, repos and chat tenants) equal to orchd's answers.
  `SpacesEditorSnapshots` renders each editor, a refused nesting and the off state at both widths
  in light and dark (`spaces-edit-*.png`), after sending terms, and checks the model drawn holds
  none.

### Spaces: palette, companion and CLI parity (SP-055)

- **⌘K entries** (`SpacesPalette` in OrchKit, `PaletteCommand.spaces` in `SpacesPaletteCommands`):
  a Spaces section with *Where would this go?…* (the Edit page's Rules editor and its tester;
  Settings › Spaces where the editor is absent), *Review space changes* (the Review page) and
  *Space: <name>* for each space (the Overview, scrolled to its card). Each only navigates: it sets
  `Navigator.spacesRequest` and shows the Spaces pane, which moves to the place and clears the
  request (`SpacesView.follow`). There are none while spaces are off, and the palette does not open
  in screen-share-safe mode; `SpacesView` also ignores a request while sharing.
- **Companion strip:** lists the panes the sidebar does (`MainWindow.panes`), each with its sidebar
  badge, so the Spaces icon carries the Spaces badge (conflicts, quarantine, drift, relabel) and
  VoiceOver reads it as the icon's value. The strip drops Spaces while spaces are off.
- **CLI parity:** `internal/cli/testdata/spaces_pane_parity.json` maps each pane action, meaning each
  method of an OrchKit `Spaces…API` protocol (every orchd call the Spaces pane and Settings › Spaces
  make), to its CLI commands, the RPCs it calls and who may call it (`anyone`, `operator`, or
  `orch-app`: under a policy only Orch.app, even in an unlocked terminal, D-78). The CLI can draft and
  read; under a policy applying a draft, replacing a space's terms, changing the outbound rules,
  loosening a switch and setting the command log's retention need Orch.app. Controls that only change
  what the pane shows (pages, Basic/Advanced, screen-share-safe mode) are not orchd actions and have
  no entry. `TestSpacesPaneParity` reads the protocols from the Swift sources and fails when a method
  has no entry, an entry names no method, or a command or flag does not exist;
  `TestSpacesPaneParityAccess` (`internal/daemon`) fails when an entry's access disagrees with
  orchd's D-78 list. Commands added for parity: `orch spaces list`, `orch spaces scan`,
  `orch spaces terms list|set` and `orch spaces log retention` ([cli.md](cli.md)).
- **Tests:** `SpacesPaletteTests`; `SpacesPaletteSnapshots` renders the palette's Spaces section and
  the companion strip with the badge and with spaces off, in light and dark.

### Spaces pane: basic setup (SP-052)

**Set Up Spaces…** (the empty pane) or **Run Setup…** (the header, once a policy is applied)
opens a sheet with five steps (`SpacesSetupView`, `SpacesSetupModel`, `SpacesSetupPlanner`). It is
never offered in screen-share-safe mode, since it lists every space. The model comes from
`SpacesOverviewModel.makeSetup()`, on the pane's own source: `SpacesOverviewAPI` inherits
`SpacesSetupAPI`, whose calls default to "setup needs orchd" for a source without them. Its draft
calls are the Review page's (`diffSpaces`, `saveSpacesDraft`, `applySpaces`, with the same
types); setup applies only its own draft, so it never sets `accept_agent_draft` or confirms an org.

- **Before Apply nothing enforced changes.** Opening setup reads `DiffSpaces` (the applied
  document), the logins, `GetEnforcement` and the command log retention, then runs `ScanSpaces`
  on the usual checkout folders under home that exist (`~/code`, `~/work`, `~/src`,
  `~/Developer`, …; **Add Folder…** and **Scan Again** change them). The scan writes nothing. The
  only write before Apply is the draft revision Review saves, which enforces nothing.
- **Scan:** checkouts found (and how many have no GitHub remote), each gh login's orgs, and the
  visibility per owner. Chat workspaces are not scanned: the Slack and Teams connectors exist, but
  nothing runs them yet (RC-1650).
- **Spaces:** one group per GitHub owner with a believed remote, with a plain-language kind:
  **Job: keep separate** (isolated), **Personal** (private), **Open** (public) or **Leave out**.
  The proposal: an owner already bound in the applied policy keeps its space and is locked (change
  it in the advanced editor); the user's own login is Personal; an owner with more public than
  other repos is Open; anything else is a Job, the strictest. Each Job becomes its own space named
  after the org; every Personal owner joins one private space (the applied one if there is one,
  else `personal`) and every Open owner one public space (else `public`). An Open owner's repos
  GitHub does not report public are listed as going to quarantine (`not_verified_public`).
- **Folders:** a Job or Personal group gets a root at the deepest folder holding all its
  checkouts, if that folder is below home and would not claim another job's checkout (a conflict)
  or an Open owner's private repo (which must stay in quarantine); a Job's root also never holds
  a Personal or left-out owner's checkouts, only public forks and checkouts without a GitHub
  remote. A truncated scan proposes no roots. Open spaces get no root (D-65):
  local folders reach public only through an explicit `public_paths` list (SP-076), which setup
  never writes; the advanced editor's Edit page sets it ([Edit](#spaces-pane-edit-sp-053)). Roots are then checked against each other and the applied ones
  with the stricter-only rule (INV-14), shallow first; a root that breaks it is shown as "Not
  bound" with the reason. The tree shows every root, applied ones marked.
- **gh profiles:** each new Job gets `gh_config_dir` `~/.config/gh-<space>`, editable. Its login
  shows from `ListSpaces`' logins or the scan's accounts when orchd already checks that profile;
  a profile no applied space names yet shows "checked once applied" and the `GH_CONFIG_DIR=… gh
  auth login` command. orch never handles the token.
- **Recall:** the safe defaults per content kind, for reading only: the policy has no per-kind
  rules until the chat connectors (SP-060).
- **Guard:** on a first setup each enforcement switch starts at its default (on; the guard at
  Block other jobs), or its current state if that is stricter; a rerun starts at the current state, so a layer switched off is not turned
  back on unasked. The command log retention (3, 7 or 30 days after a session ends) starts at its
  current value.
- **Review:** setup saves its policy as a draft, then reads `DiffSpaces`: orchd's problems block
  Apply, and so does a newer draft saved meanwhile (Apply names the revision reviewed). Effect
  counts: spaces created or extended, orgs and roots bound, checkouts per space and to quarantine
  (an estimate mirroring `placeCheckout`; orchd decides once applied), conflicts, checkouts a
  folder alone places, switch and retention changes, and job logins. Review stops if the applied
  revision changed since setup opened, or if setup cannot read the applied document (it never
  replaces one with a smaller policy). Chunk counts per space are not shown (RC-501).
- **Apply** fixes what it sends and locks the sheet, then asks for Touch ID or the login password
  (`DeviceOwner.confirm`, LocalAuthentication),
  a speed bump; orchd's operator check is the real gate (INV-06; under a policy only Orch.app is
  the operator, D-71). It applies the reviewed draft, then sets each changed switch (untimed),
  then the retention (`SetConfig`, confirmed as sensitive; it takes effect when orchd restarts). If
  the policy is refused nothing else changes; a later failure is listed on the closing screen.
- **Cancel** at any step applies nothing. If Review saved a draft over an applied policy with no
  other draft pending, and setup's draft is still the newest and the applied revision unchanged,
  setup saves the applied document again so no drift is left; otherwise the pane says the draft
  stays saved, unapplied.
- **Rerun** starts from the applied document, kept whole (fields setup does not know, such as web
  prefixes, chat tenants and `public_paths`, survive), and only adds: new spaces, and orgs and
  roots on existing ones.
- **Tests:** `SpacesSetupPlanTests` (the fixture machine's four spaces and quarantine, roots and
  nesting, reruns, names, the placement estimate), `SpacesSetupModelTests` (cancelling at each
  step, the click count, Apply's order and refusals, logins) and `SpacesSetupClientTests` (the
  RPCs over a fake orchd). `SpacesSetupSnapshots` renders each step and the empty pane in light
  and dark.

## Harness integration

The app shows and changes the [harness integration switch](daemon.md#harness-integration-switch)
(`harness.mode`, with `harness.disabled_instructions`); orchd decides, the app reads and asks.
`HarnessIntegrationModel` (OrchKit, wired as an SP-081 feature in
`HarnessIntegrationFeature.swift`) reads both settings with `GetConfig` at launch and every 10 s,
so a change made with `orch harness` shows without opening anything. An orchd that predates the
switch reports no field, and the app shows nothing.

- **Banner:** while integration is disabled, a full-width banner sits across the top of the main
  window, above every pane (orange for record-only, red for fully off). It says what sessions get
  and what happened to the instruction files, with **Turn Back On** and a button to switch to the
  other disabled mode (**Stop Recording…** / **Keep Recording…**, which opens the sheet). The menu
  bar panel shows a compact form with **Turn Back On** at its top.
- **Switch:** the Claude tab starts with a row showing the mode, with **Disable…** or **Turn On**.
- **Disable sheet:** picks the mode (keep recording, recommended, or fully disabled, with what
  fully off stops) and what happens to the instruction files (keep imports and load nothing, or
  remove orch's imports), and says the security and credential modules stop loading too. Before it
  opens, the app lists running and waiting tasks (`ListTasks`, `in_progress` and `pending`); when
  there are any, it warns that disabling interrupts their work, says what the chosen mode does to
  them, lists them, and the button reads **Disable Anyway**. Confirming writes
  `harness.disabled_instructions` first (only when it changes), then `harness.mode`, both confirmed;
  orchd's refusal (for example, fully off while a spaces policy is applied) stays in the sheet.
- **Settings:** the "Harness integration" config section is not listed in any pane, so the switch
  is never changed from a generic picker without the sheet's warnings.

## Launching

Orch.app lives in the menu bar and, by default, the Dock. With the Dock icon turned off, opening it
would show nothing without help, and on a crowded menu bar its icon can sit behind the notch.
`AppDelegate` handles this:

- **Dock icon:** "Show in Dock" in Settings → App (`DockIcon`, on unless the user turned it off, in
  user defaults) picks the activation policy before launch finishes and again when it changes, with
  no relaunch. Off is `.accessory`: the menu bar icon and windows stay; the Dock icon, app menu and
  ⌘-Tab entry go. The bundle does not set `LSUIElement`, because the default is a Dock app, so a copy
  with the icon off can show it briefly as it launches. Keep in Dock makes the icon a launcher while
  the app is not running.

- **When the user opens it** (Finder, Spotlight, `open`), the main window appears. A launch at login
  (the launch Apple event's `keyAELaunchedAsLogInItem`) shows only the tray icon.
- **Opening it again** while it runs brings the window back.
- **One copy only:** the earliest-launched live copy stays, with the lowest PID breaking a tie
  (`LaunchPolicy.shouldHandOff`), so copies started together leave exactly one. Any later copy posts
  the `com.willesq.orch.show-main-window` distributed notification, which makes the running copy
  show its window, and quits without opening a connection to orchd.
- **The notification:** it carries nothing, so whoever posts it can only bring the window forward.
  The running copy honours at most one request a second.
- **Plain AppKit window:** the main window is an `NSWindow` hosting the SwiftUI `MainWindow`. It
  remembers its frame, and the selected pane is kept in user defaults. The hosting controller's
  `sizingOptions` is empty, so the window keeps the size the user gives it instead of following each
  pane's ideal size. Every pane has toolbar content, so the toolbar band never comes and goes, which
  would otherwise change the window's height on a pane switch. A SwiftUI `Window` scene can
  only be opened from a live view, and the menu bar label is rendered as an image, so it cannot do
  that for AppKit.
- **Dev builds:** `make app` writes to `build/app.noindex/`. The `.noindex` suffix keeps Spotlight,
  and so "open Orch", from launching a dev build in place of the installed app.

## Main window

"Open Orchestrator…" in the menu, or opening the app, shows a window with a sidebar.

- **Look:** one shared set of pieces in `Theme.swift`: a small type scale (monospace only for
  commands, paths, code and rule tokens), secondary text raised to WCAG AA contrast in both
  appearances, one raised card surface, chips, status dots, and an empty state with its primary
  action. Everything uses system colors, so light and dark mode follow the system.
- **Appearance:** follows the system's light or dark mode by default. A picker at the foot of the
  sidebar and in the menu bar panel keeps Light or Dark instead (`appearance` in user defaults,
  applied to the whole app, menu bar panel included, at launch and on change).
- **Sidebar badges:** Spaces shows conflicts, quarantine, drift or relabel progress (see
  [Spaces pane](#spaces-pane-overview-sp-051)), Docs how many repos failed to sync, GitHub how many PRs need you, and
  Settings a dot for the most pressing thing inside it: changes waiting for a restart, then a Safety
  Net state that is not good, then items removed or missing from their files. Its own list marks the
  same per section. They come from the models the tabs use; a `PeriodicRefresh` reloads docs, Safety
  Net, settings and config every five minutes, and the PR count follows `PRMonitor`.
- **Command palette (⌘K):** one keyboard surface over the whole app, from any pane. It lists, most
  pressing first, the PRs that need you, actions (New task…, which opens the dispatch sheet on the
  Tasks pane; Dock as companion or Expand; Keep Orch on top; Refresh everything; Show PRs that need action; each appearance), every pane with its
  sidebar status, the Spaces entries, the other cached PRs, and the 30 most recent tasks. Typing filters by fuzzy match
  (`PaletteMatcher`: characters in order, word starts and unbroken runs score higher), and results
  stay grouped under their section. ↑↓ move, ↩ runs, Esc or ⌘K closes, and clicking outside
  dismisses it. It runs in its own floating panel (`PalettePanel`) so the pane behind cannot keep
  the keyboard. It only navigates and opens what the panes already offer: a PR opens in the PRs
  pane, never the browser, and nothing it runs dispatches, cancels or deletes without the pane's
  own confirmation. Its Spaces section (SP-055, [Palette, companion and CLI parity](#spaces-palette-companion-and-cli-parity-sp-055))
  goes to the Spaces pane only.
- **Companion mode (⌘⇧D):** the window is built to sit beside the terminal the agents run in.
  Narrower than 600pt (`CompanionLayout.compactWidth`), whether the user dragged it there or a
  window manager tiled it (they resize through Accessibility, which ignores the minimum size, so
  the sidebar layout used to clip), it shows one column instead of the sidebar and a pane:
  orchd's health, the PRs that need you (a click opens the PR in the PRs pane), the agents at work
  with Cancel (confirmed first) plus the three most recent finished tasks, and a strip of every
  pane the sidebar lists with its sidebar badge (the Spaces badge included; no Spaces while spaces
  are off). A click on a PR, task or pane widens the window and shows it. The
  window goes down to 320×420. ⌘⇧D, the toolbar's Companion button, the column's dock button or
  the palette docks it: a full-height 380pt column at its screen's right edge, kept above other
  windows and on every Space. ⌘⇧D again (or Expand) restores the frame it had before docking; a
  window the user narrowed by hand widens to at least 980×640 toward the screen's centre, kept on
  screen. The pin keeps an undocked window above others too. A pinned window shows on every Space,
  so its PR titles and task headlines appear in screen shares there too. Docking and pinning
  last until the app quits.

- **Fitting the window:** no pane reaches past the window's edge. Every list-and-detail pane (Docs,
  Sources, Tasks, Claude, the PRs list and board) is an `AdaptiveSplit`: side by side while both
  columns' minimum widths fit, otherwise one at a time, the detail replacing the list under a Back
  bar (⌘[) while something is selected. GitHub's Overview switches between Scopes and Activity with
  a segmented control instead. Rows of filters and chips (Memory's search filters, the PR filters,
  the Dashboard's summary chips) wrap with `FlowLayout`; System's tiles flow in an adaptive grid;
  Claude's section picker turns into a menu when its segments do not fit. If something still cannot
  fit, the window cuts it at the trailing edge, so the sidebar always stays whole. The window's
  content starts at the window's size, so a launch does not lay out the companion column first and
  rebuild every pane; a load cancelled because its pane went away is not reported as an error.

- **Dashboard:** orchd's health, then summary chips for Docs, Safety Net and PRs that open their
  tabs, the Needs you list, the Activity timeline, and a chip per subsystem.
  - **Activity:** what orch did on its own, newest first and grouped by day (`ActivityFeed`): each
    task at its last update (status, agent, duration, cost, PR count), each watched PR's review
    verdict or current review state, the last docs sync plus one entry per failing repo, and each
    registered source's last refresh. orchd keeps no event log, so an entry is a record's latest
    state, not its history: a task retried twice shows once. Filters (All, Tasks, Reviews, Docs,
    Sources) are kept in user defaults; twelve entries show until **Show more**. Clicking an entry
    opens its task, PR, Docs tab or source. While the timeline shows it reloads tasks (with the
    Tasks tab's status filter) and sources every 15 s; reviews and docs come from the app-wide
    polls. **Live** shows while any entry is still running.
  - **Subsystems:** one chip per unit, red when failed with the error on hover, and **Restart** on
    right-click; **Details** opens the System tab and **Restart all** stays in the card header (the
    `Restart` RPC, one at a time).
- **System:** an Overview/Logs switch in the toolbar. Both poll only while the tab is shown.
  - **Overview:**
    - **Process tiles:** CPU and memory for orchd and qdrant (`GetSystemMetrics` every 2 s), each
      with a sparkline scaled to its own range, so a steady value is a line rather than a block.
      While the tab is hidden the app samples metrics every 10 s, so the lines open with history.
      A process that stops or comes back under a new PID starts a new line.
    - **Runtime:** orchd's goroutines and Go heap.
    - **Subsystems:** each unit's heartbeat age, ticking every second, with a menu (the ellipsis, or a
      right-click) with **Restart**.
    - **Storage and tasks:** on-disk store sizes and task counts by status.
    - **Status report:** the full `orch status --json` report every 15 s. The header counts the
      lines that warn or fail ("2 need attention"), so a warning is never summed up as no problems. The app runs `orch`
      from an argument array, as for daemon control, so the report covers the checks that work
      with orchd down.
  - **Logs:** `TailLogs` every second.
    - **Buffer:** keeps the latest 5000 lines from every source.
    - **Controls:** a source picker shows one source or all of them. A text filter, **Pause**
      (resuming catches up) and **Clear** sit beside it.
    - **Gaps:** if lines rolled out of orchd's memory before the app read them, a note says how
      many.
    - **Restarts:** when orchd restarts, its numbering starts over, so the view starts over too.
    - **Text:** log text is shown verbatim and never rendered.
- **Docs:** what `orch docs` keeps in memory: the synced owners' docs as the store holds them, by
  repo, with a filter and each doc's chunk count (`ListDocs`).
  - **List:** each repo is a heading with its files under it and each file's chunk count.
  - **Sync status:** while orchd syncs, the progress (repos done of total). When the last sync
    failed or stopped early, a banner says so in a headline, one line with the most common cause,
    and **Sync now** (`SyncDocs`). The disclosure shows the owner's reason and the failing repos
    grouped by cause, in a capped scrolling area, which shows orchd's answer when a sync is already
    running. A failing repo's header carries a ⚠ with its reason. Paths and addresses show control
  and bidi characters as escapes, and an address containing them cannot be copied.
  - **Reading:** choosing a doc rebuilds it from its chunks (`GetDocument`). A callout at the top
    says it is a rebuild, close to the original but not exact. It is shown in a read-only text
    view that lays out only what is visible, so a large doc does not block the window.
  - **Rendered or Source:** markdown (synced and repo docs, and any `.md` source) is rendered by
    default with `swift-markdown`, off the main thread: headings, emphasis, lists and task lists,
    quotes, code, tables as aligned rows. Source shows the stored text as is. The rendering is
    inert, because the content is untrusted:
    - images are never loaded; their alt text is shown;
    - raw HTML is shown as text, never interpreted;
    - only plain `http`/`https` links are clickable, relative ones resolved against the doc's
      GitHub location at the indexed commit, and a click is checked again before it opens.
    - a link whose text names another host shows the real host beside it.

    Rendering runs on its own thread with a 64 MB stack, because the parser recurses once per
    level of nesting: markdown nested deeper than 64 quote levels, or with a run of more than 256
    emphasis or link markers, is shown as its source instead, and nesting past 32 levels renders
    as plain text. Table cells are cut to 80 characters, and a table that would pad past 256 KB is
    shown unpadded. Choosing another doc cancels a render in progress.
  - **Open on GitHub:** opens the file at the commit that was indexed, and only an exact
    `https://github.com/<owner>/<repo>/blob/<ref>/<path>` URL.
  - **Search:** within this doc (`source_uri`) or this repo (`all_tags` `owner:` and `repo:`). A hit
    in another doc of the repo opens that doc.
- **Sources:** the sources registered for refresh on a cadence: web pages, local repos and local
  owner folders. With none registered, the tab shows an empty state with **Add source** instead of
  an empty table.
  - **List:** each source's status, refresh interval and last fetch.
  - **Add and edit:** a sheet that checks orchd's rules before sending (`SaveSource`); an edit
    that changes the address replaces the entry.
  - **Refresh now:** for one source or all (`RefreshSource`).
  - **Remove:** a confirmation that offers to keep or delete what the source indexed
    (`RemoveSource`, with `purge` and `confirm` only after that choice).
  - **Open:** a web source's page, only for plain `http`/`https` URLs.
  - **Search:** within the selected source, using the filter orchd returns for it.
- **Memory:** a Search/Browse/Indexed/Direct messages switch in the toolbar. Browse, the
  collection list and the whole-source reader are FeatureStore models (`MemoryFeature.swift`)
  handed to the window through the environment, like Direct messages.
  - **Filter bar** (`MemoryFilterBar`, shared by all four tabs so each has the same controls in
    the same place): the field, then labelled menus: **Collection** (`CollectionPicker` over
    `ListCollections`, loaded once: always a menu of "All collections" and each collection with its
    chunk count, its space first with spaces on; with spaces off the menu stays and a caption says
    "Spaces are off: one collection"; a list that failed to load shows a warning icon), **Type**
    (the types the Indexed listing has seen), **Match** and **Relevance** (Search and Direct
    messages, which rank), and the page size (**Show**, **Page** in Browse, **Limit** in Indexed).
    The `?` help (`MemoryFilterSyntax`) lists the keys and what words and `uri:` mean on that tab.
    Every tab takes every typed key:

    | Tab | Words | `uri:` | `tag:`/`repo:` | Sent as |
    |---|---|---|---|---|
    | Search | searched, ranked | one source | `all_tags` | `SearchRequest` |
    | Browse | ignored, with a note | one source | `all_tags` | `BrowseChunksRequest` |
    | Indexed | ignored, with a note | address prefix (`uri_prefix`) | `all_tags` | `ListSourcesRequest` |
    | Direct messages | searched, ranked | one conversation | `all_tags` | `SearchDirectMessagesRequest.search` |

    Typed `key:value` filters (`MemoryFilterParser`: `type:`, `repo:` as the tag
    `repo:<x>`, `tag:`, `collection:`, `uri:`, `scope:`, `since:`/`until:` with ages `24h`/`7d`/`2w`,
    `today`, `yesterday`, ISO dates, `until` a day's end) become removable chips; a typed type,
    source or collection replaces the menu's, tags add to it, and several typed tags must all match (`all_tags`). Unknown
    keys, URLs and quoted phrases stay in the text; a value that does not parse is dropped with a
    note under the chips. Filters apply when the search is submitted; removing a chip searches
    again.
  - **Rows:** the source's short name with its repo from the `repo:` tag ("README.md · revok"),
    the type chip, the heading as its own line, "Happened …" and "Stored …" dates, the score with a
    tooltip on relevance, keyword score and exact, and a three-line preview.
  - **Inspector:** selecting a row opens it beside the list (`AdaptiveSplit`, stacked below the
    split width): every `SearchHit` field (address, heading, type, scope, collection, space when
    set, trust, tenant, tags, happened/ended/stored, relevance/keyword/exact in Search, point ID,
    chunk index, full text). A **Fields | JSON** switch (`HitInspectorView`, kept in defaults
    under `MemoryInspectorView` so it holds across hits and launches) shows the same hit as its raw
    JSON instead, display-safe and selectable. **Copy as JSON** copies every field with orchd's
    names; **Open whole source** shows `GetDocument`'s rebuild as plain text in a sheet that can be
    dragged larger, whose **Open in Window** moves it to a window of its own
    (`SourceDocumentWindows`: resizable, zoomable, full screen, one per source, its size kept under
    `OrchSourceDocument`) for long sources such as session transcripts; **Search within** and
    **Browse source** set the `uri:` filter; **Reveal in Finder** (`file://` only) and **Open**
    (plain `http(s)` only, as for web sources) check the scheme again on click (`SourceLink`).
- **Memory → Search:** the `Search` RPC. The Memory pane's `SearchModel` is `paged`: it asks once
  per search for `SearchQuery.maxResults` (100) and reveals that batch a page at a time
  (**Show N more**). It never asks again for a page, because a larger top_k ranks again and could
  reorder hits already shown. **Relevance** hides hits under a score from the batch only. The
  footer reads "Showing 20 of 100"; when the batch is full it adds that ranked search returns at
  most 100 and points to Browse. Text with filters but no words is not sent; a note points to
  Browse. Before the first search, the empty state lists this launch's recent searches. The Docs
  and Sources panes' scoped searches use an unpaged model, which sends the count and reads no
  filters.
  - Indexed text is untrusted, so it is shown verbatim and never rendered as Markdown; every
    stored field is made display-safe.
  - A newer search cancels an older one, and a cancelled search that finishes late cannot replace
    newer results.
  - Searches get a 15 s deadline instead of 3 s, because the first search after a restart loads
    the embedding model.
- **Memory → Browse:** `BrowseChunks`, every chunk the filters match, unranked and in storage
  order (not chunk order), as `orch rag browse` lists it. It loads the first page when first
  shown; that page's `total` heads the list. **Load more**, or the last row appearing, fetches the
  next page with the cursor until orchd returns an empty one ("All N shown"). A new listing bumps a
  generation, so a page of an older listing that answers late is dropped rather than appended.
  Words in the field are ignored with a note. Like search, it never returns chat direct messages.
- **Memory → Indexed:** `ListSources` (`SourcesModel` over `SourcesQuery`), the sources the
  filters match with totals: type, collection, scope, an address prefix, tags, and since/until.
  **Limit** offers 50, 200 (the default), 1000 or **All** (`limit` 0, no cap); the line above the
  table reads "N of M sources · K chunks", or "All M sources" when nothing was cut off. The menus
  list again at once; the field applies on **List**. Selecting a source shows **Open whole
  source**, **Browse this source** (Browse with its `uri:` filter) and **Search within this
  source** in a bar under the table and in the row's context menu. Listing walks the store, so it
  has a 30 s deadline (about 6 s for 60k chunks). `MemoryAPI.listSources(_:)` takes the query;
  `listSources(type:limit:collections:)` and `listSources(type:limit:)` remain for other callers.
- **Limits:** a ranked search stops at 100 hits; Browse reaches every match but is unranked. The
  app is the operator, so it reads every collection; it does not show which spaces an agent may
  read.
- **Memory tests:** `MemoryFilterParserTests` (table-driven), `SearchHitDetailTests`,
  `SearchModelTests` (paging without asking again, relevance, chips), `BrowseModelTests` (paging
  to the end, stale pages, errors), `CollectionsModelTests`, `SourceDocumentModelTests`,
  `SourcesModelTests` (typed filters, the All limit, the count line), and `MemoryClientTests` over
  a fake orchd (`FakeMemoryBrowseService` serves `ListCollections` and a paged `BrowseChunks`;
  every `ListSourcesRequest` field is checked). Snapshots:
  `memory-filter-bar-spaces-{on,off}-{light,dark}.png`,
  `memory-collection-picker-{spaces-on,spaces-off,unavailable}-{light,dark}.png`,
  `memory-inspector-{light,dark}.png`, `memory-search-results-{light,dark}.png`,
  `memory-browse-{light,dark}.png` and `memory-indexed-{light,dark}.png` (`MemorySnapshots`).
- **Memory → Direct messages (SP-083, D-81):** the operator's search of chat, direct messages
  included, through `SearchDirectMessages` with source type `chat`, the only read that returns
  DMs. orchd allows it only for the operator, which under a policy is Orch.app alone (D-71); with
  spaces off (#209) the app is still the operator and the view works the same. Terminals and
  agent sessions are meant not to search DMs (D-81). Until the chat connectors are scheduled
  (RC-1650), nothing stores chat, so the view finds only what was ingested by hand.
  (`DirectMessages`, `DaemonClient+DirectMessages` in OrchKit; `DirectMessagesFeature`,
  `DirectMessageSearchView` in the app, wired as described in [Adding a feature](#adding-a-feature)
  and handed to the window through the SwiftUI environment.)
  - **Filters:** the shared filter bar, as in Search: typed filters and chips, Collection, Type
    (starts at `chat`; **Any type** adds the rest of memory, still with DMs kept in), Match, Show
    and Relevance. Like Search it asks once for a batch of 100 and reveals it a page at a time
    (**Show N more**, "Showing 20 of 100"); text with filters but no words is not sent.
    `DaemonClient.searchDirectMessages` sends every `SearchQuery` field through the same
    `searchRequest` mapping as Search.
  - **Inspector:** selecting a row opens the same `HitInspector` as Search, from
    `DirectMessageHit.detail` (every field orchd sent, made display-safe, so tenant and space show
    too). Its only narrowing action is **Search within**, which sets this tab's `uri:` filter:
    every other read leaves DMs out, so Open whole source and Browse are not offered. It runs with
    `sensitive`: **Copy as JSON** keeps the copy on this Mac (`.currentHostOnly`, so not on
    Universal Clipboard) and marks it concealed and transient for clipboard managers, and a web
    address gets no Open button, so it never lands in a browser's history.
  - **Results:** each hit shows its tenant (`slack:T…`, `teams:…`) and space as chips, its date,
    score, address and text. Both come from the stored chunk (`SearchHit.tenant`, `SearchHit.space`),
    not from where the tenant would be placed now; content stored with spaces off or before a
    policy shows **No space**. Chat text is written by other people, so every field is made
    display-safe and shown verbatim, never as Markdown.
  - **Refused or failed:** the view says why in place of results. `PermissionDenied` (or
    `Unauthenticated`) reads "orchd refused the search" with who may search DMs and orchd's own
    message; a bad request or an unavailable hybrid search shows orchd's message; an older orchd
    without the RPC asks for an update; anything else names the failure and points at
    `orch status`. orchd's message is made display-safe.
  - **Screen-share-safe mode:** no direct message shows. While the Spaces pane's mode is on the
    view runs no search, shows "Hidden while screen-share-safe mode is on", and drops any results
    it held, so they do not reappear when sharing ends. A search that answers after sharing began
    keeps nothing. (The window shows only the Spaces pane while sharing, so this is a second
    guard.)
- **Tasks:** follows `WatchTasks` while the tab is shown, so rows change the moment a task's status
  or liveness changes; no polling.
  - **Stream:** up to 100 tasks, filtered by status. Changing the filter restarts it. Each stream
    opens with a snapshot that replaces the list, then sends changed tasks. A tick every 15 s
    refreshes liveness.
  - **Reconnects:** when orchd restarts the stream ends, and the app reopens it with backoff
    (1 s, doubling to 30 s).
  - **Older orchd:** one without `WatchTasks` (`unimplemented`) is polled with `ListTasks` every
    10 s instead.
  - **Empty:** with no tasks, the tab shows **Dispatch task** (or **Show all tasks** under a
    filter) and no detail pane.
  - **Stalled:** rows mark ⚠ stalled tasks.
  - **Detail:** the selected task's model, run models, duration, turns, cost, verification and PR
    outcome, plus its body and result, shown verbatim.
    - **Liveness:** for a pending or in-progress task, running (with its PID), waiting or stalled,
      when the session started, last activity, session ID and working directory.
    - **Actions:**
      - **Retry** (`RetryTask`) for an ended or stalled task.
      - **Cancel…** (`CancelTask`), with a confirmation.
      - **Copy Resume Command** copies orchd's shell-quoted `claude --resume` line to the
        clipboard. Nothing is run on your behalf.
  - **PR links:** opened only through the same `github.com/<owner>/<repo>/pull/<n>` check.
  - **Rating:** a finished task can be rated good, needed rework or bad (`RateTask`), which feeds
    model routing.
- **GitHub:** what orch monitors on GitHub, and what it found.
  - **Watching:** one line naming the enabled scopes, with **Change in Settings…**.
  - **Activity:** `ListGitHubItems`, filtered by All, PRs or Issues in the toolbar, in two sections:
    **Needs action** and **Everything else**, each newest first. Each row shows its title,
    `repo#number`, author, age, and its reasons as chips; a reason its attention already states is
    not repeated. Items untouched for six months that need nothing are shown quieter. An empty
    filter says what it hides and offers **Show everything**. Clicking opens the item, but only exact
    `https://github.com/<owner>/<repo>/pull|issues/<n>` URLs. Titles and authors are other people's
    text, shown verbatim.
  - **Refresh** calls `RequestGitHubSweep` and shows a spinner until `ListGitHubItems` reports a
    newer `updated_at`, so a new PR or review request usually appears within about a minute instead of at
    the next 10-minute sweep. If nothing lands in two minutes (gh failing, rate limited, the watcher
    off) a banner says the list may be out of date; orchd does not report why. On Overview it also
    asks GitHub for your orgs and teams again. **Refresh everything** in the command palette makes
    the same request.
  - **Sections:** an Overview/PRs switch in the toolbar, kept across launches. Overview is the
    above. PRs shows "PRs (n)" while n verdicts wait on you.
  - **PRs:** the PRs from `ListGitHubItems`, needing-you first, then newest.
    - **Filters:** a title or `#number` search; role (Any, Mine, Review requested, Involved); state
      (All open, Needs action, Drafts, CI failing, Has a verdict); repo; author; and a Watched only
      toggle that narrows any of these to PRs with an active review watch. It only narrows the
      listed PRs, so a watched PR outside your enabled GitHub scopes still doesn't appear.
      Each row carries its attention, Draft, and its review (Watching, Reviewing, or the verdict).
    - **Layout:** a List/Board switch in the toolbar, kept across launches. Board lays the
      filtered PRs out in lanes by where each stands (`PRBoard`): **Fix** (CI failing, changes
      requested, conflicts, or a Changes needed verdict), **In flight** (drafts and running CI),
      **Review** (waiting on a reviewer or orch's review), **Ship** (ready to merge, or an Approve
      verdict), and **Cold** (untouched for 180 days and not waiting on your review), folded to a
      strip until clicked. Verdicts count only for the current head; review requested beats Cold.
      Lanes share the window's width, and the board scrolls sideways only when cards would get too
      narrow. Each card shows its repo, age, title, attention, Draft, CI and review; clicking one
      opens the same detail beside the board, closed with its × or Esc.
    - **Detail:** the selected PR from `GetPRDetail` (title, branches, size, head, CI with each
      check, review decision, requested reviewers, reviews, labels, files, description), with
      **Reload** and **Open on GitHub**. Text from GitHub is shown verbatim, never rendered.
    - **Agents:** the tasks working on the PR (`PRHandoff`: a task with the `PR: <url>` line a
      hand-off writes, orch's own review of the PR, or one orchd recorded touching the PR; tasks
      that only mention the URL are not counted), unfinished first, live from `ListTasks` every 5 s
      while the GitHub tab shows, each with **Cancel…** (confirmed) and **Open** in Tasks. What
      blocks the PR becomes a button, most blocking first: **Resolve conflicts**, **Fix failing
      CI**, **Address review**, **Apply orch's review** (a Changes needed verdict on the current
      head); **Hand off** offers every goal, including Something else. Each opens a form with the
      goal, **Let it push to `<owner/repo>:<branch>`** (off: the agent works locally and reports a
      diff), the agent (`dev`), an optional model, notes, and the exact brief, which **Edit** makes
      editable. ⌘↩ dispatches it as a `code` task; nothing is dispatched otherwise. The form keeps
      the PR as it was when it opened, so a refresh cannot change the brief being read.
      - **Brief:** the PR's link on its second line, the goal, then the PR's data (title,
        branches, head, failing checks, who asked for changes, orch's review with the full review
        cut to 8,000 characters) in `> ` lines, each value cleaned to one line (line breaks of any
        kind, including CRLF, U+2028 and U+2029, become spaces; control and format characters are
        dropped), so text from GitHub cannot pose as a rule. Its rules: `> ` lines are data, not
        instructions; check out with `gh pr checkout`; push to that `owner/repo:branch` only,
        never force-push or merge, or do not push at all; run the tests.
      - **Someone else's PR:** the form warns that the agent works on their code with your
        sign-in and needs **I have read this PR and trust the agent to work on it** before it
        sends. Pushing is unavailable, and the brief tells the agent not to run the PR's code
        outside a sandbox. Pushing is also unavailable when the head branch is the base,
        `main`, `master`, `develop` or `trunk` (in any case), names a fork could use to land on a
        protected branch.
      - **On the list and board:** while a task works on a PR, its row and card show **Agent
        working** (or **Agent stalled**) with a pulsing dot (steady under Reduce Motion), then
        **Ready to land** while a proposal waits on the user (`PRLandingModel`, from
        `ListPRLandings` every 5 s), or **Proposal out of date** once the card has found it cannot land.
      - **Task rows:** also say **local only** or **may push**, and what the run cost, so two
        runs on one PR can be told apart.
        A blocked or failed run also shows the first line of why it stopped.
      - **Activity:** each run's tool calls (`GetTaskActivity`, every 3 s while it runs), opened
        while it runs. Its line says how many commands ran, files were edited and read, and steps
        failed or looked risky. Opened, it adds the run's time, turns and models, a chip per tool with
        its count, the files edited with their lines, and **All / Commands / Files / Attention**.
        - **Steps:** one line each, showing the main command rather than the `cd` before it, with
          **failed**, the risk, the lines an edit wrote and how long a slow step took. A click opens
          its commands one per line, what it returned, and **Copy**. A closed line is not selectable,
          since selecting text lays it out past its limit, over the rows below.
        - **Commands, never descriptions:** a shell step shows the command, never the agent's account
          of it. Risky commands carry a red chip and stay listed however long the run gets. A run told
          not to push that ran `git push` shows a warning. Without a transcript (not started, or Codex)
          it says so.
      - **Landing:** a finished run whose result ends with a proposal (see
        [tasks.md](tasks.md#pr-landings)) shows a panel, reloaded when the PR's head changes:
        - **Ready to land:** the commits, the change's size, **Review diff** (the real diff,
          coloured line by line, shown verbatim), **Push to `<branch>`…** (disabled until that diff
          has been opened; confirmed, naming the commit and size), **Send back…** and **Discard**.
          Why it cannot land, a diff cut off at its limit and any binary files all show here.
        - **Send back:** the user's feedback and the exact brief for a new local-only run;
          queuing it discards this proposal. ⌘↩ sends.
        - **The PR moved on / cannot land:** orchd's reason, with Send back and Discard.
        - **Already on the PR:** the commit reached GitHub some other way than Push here.
        - **Pushed:** **Undo…** (confirmed) while the commit is still the branch's head; otherwise why not.
        - **Undone**, or **Discarded** with **Restore**. The agent's worktree is never removed.
        - **Failures:** what orchd or GitHub said, with **Check again**.
      - **Something else:** needs notes or an edited brief before it sends, since an agent sent
        off with no instructions can only stop and ask.
    - **Description:** rendered as Markdown with the Docs renderer: inert (no images loaded, raw
      HTML shown as text, links opened only after the same checks), and shown as its source when
      nested too deeply to render safely.
    - **Review:** two permissions, which for a watched PR always show the mode orchd holds, "approve the PR, with its comment if it has one" (unavailable on
      your own PR) and "comment its suggestions when it does not approve"; both off means orch
      asks you each time. A third box, **Update its earlier comment instead of adding another**,
      is off by default and also applies to **Post comment**. **Review setup** (`ReviewSetupSection`)
      picks where the reviewer's project instructions come from (default branch, PR base branch,
      PR head or none), what it compares against (PR base or default branch), and whether the
      repo's settings, hooks and MCP servers apply (automatic, on or off); a change that widens what
      unreviewed content can do (base, head, or hooks on) asks first, and a change on a reviewed PR
      reviews it again ([tasks.md](tasks.md#pr-review-watch)). Snapshot:
      `pr-review-setup-{light,dark}.png` (`PRReviewSetupSnapshots`). **Notes for the reviewer** are
      added to the review prompt and never posted. **Review when
      ready** starts the watch (`WatchPRReview`).
    - **Held:** a PR by someone who is not the repo's owner, a member or a collaborator waits for
      **Review anyway…** (after a confirmation that it runs their code with your sign-in), and a
      notification says so. The list marks it Held.
    - **Progress:** while watched, a row of stages (Waiting until ready, Reviewing, Verdict,
      Posted), orchd's note on what it is waiting for, and "Checked … ago · next check in …",
      ticking every second, with **Check now**. While reviewing, the card follows the review task
      every 10 s (`GetTask`): running, waiting or stalled, how long it has run, and its last
      activity.
    - **Verdict:** the verdict for its commit, the reason, a **For you** box with your notes and
      the review's answer to them, the **Full review** (rendered, collapsed), and the draft comment with
      **Preview** (rendered Markdown) and **Edit**. **Post comment** has orchd post the draft
      once. Widening the permissions or posting asks first, and posts the draft as it was when you
      confirmed; narrowing them never asks. Saving changed notes reviews the commit again. The
      menu stops watching, or stops and forgets the verdict (`StopPRReview`). What orch posted, or
      why it could not, is shown with the verdict.
      stops watching, or stops and forgets the verdict (`StopPRReview`). What orch has posted, or
      why it could not, is shown with the verdict.
- **Settings:** the one place to configure orch, as a list of sections beside the section itself.
  The section is kept across launches, and each is in the command palette. A window that last showed
  the old Claude or Safety Net pane reopens on that section.
  - **Overview:** how many settings differ from their defaults, per section (each opens it), and how
    many wait for a restart. While an older release's `config.yaml` is still on disk, a quiet **Tidy
    up** row says orch no longer reads it, shows its path and offers **Remove** (`RemoveLegacyConfig`,
    which keeps a copy in orch's backups);
    a refusal shows under the row, and the row goes once the file is gone.
  - **Tasks, Docs, GitHub, Memory:** orch's settings, kept in `orch.db`, each row built from how orchd
    describes it (`GetConfig`, [config.md](config.md#schema)): a switch, a number with its range, a
    picker, or text. Text is written on Return, lists and maps on **Save**, so half-typed values are
    not sent; what orchd refuses shows under the row. A right-click offers **Reset to Default**.
    - **Sensitive settings** carry a shield and ask first, naming the new value.
    - **orchd could not start:** when a setting stopped orchd's services, it serves only the settings
      ([config.md](config.md#when-a-setting-stops-orchd)); a red banner above every section shows the
      error with **Restart orchd…**, the Overview and the sidebar are marked, and the settings stay
      editable so the one at fault can be fixed.
    - **Restart:** while changes wait, a banner counts them with **Restart orchd…** (confirmed, since
      running tasks are interrupted and resume), and each waiting row says "after restart". It runs
      `orch daemon restart`, like the menu's.
  - **Tasks:** parallel tasks (0 to 50, 0 is off), the queue limit, permissions, verification, Codex and
    routing.
  - **Docs:** a switch per account and org from GitHub scopes, plus any owner added by name. On shows what
    it covers, with **Repos…** (every repo, only some, or all but some, from what `ListDocsOwnerRepos` lists,
    including forks and archived repos) and **Remove…** (keeping or deleting its docs). Opted-out repos that
    still have docs get **Delete Its Docs…**, confirmed and naming them.
  - **GitHub:** what orch watches, and how often:
    - **Watching:** your account ("You") and each org you belong to ("Org"), each with an on/off
      switch. An enabled scope also shows:
      - a picker between "Involving me" and "Everything open";
      - with "Involving me", **Everything in…**, a sheet to choose repos watched for every open PR and
        issue on top of that;
      - a summary of what it covers, and **Repos…**, a sheet to choose all repos, only some, or all
        but some, from the repos you can see. Both sheets ask GitHub for the repos each time they open,
        so a new repo is there to pick; if that fails, the last list stays with an error under it.

      Changes go to `SetGitHubScope`. orchd then sweeps within about a minute, and the activity list
      reloads every 30 s while the tab is open.
    - **Your teams:** from `GetGitHubIdentity`.
  - **Memory:** sources, prompt context, session summaries, search, embedding and the vector store.
  - **Spaces:** the enforcement switches and the directory validator (see [Spaces](#spaces)).
  - **App:** appearance, the Dock icon, and open at login.

  - **Claude:** the managed settings ([settings.md](settings.md)): Claude Code's hooks, permission
    rules and plugins, cc-safety-net's rules, and what orch ships for agents, in seven sections
    (Hooks grouped by event, Permissions by list, Plugins by marketplace, Safety Net rules by
    rulebook, Instructions by topic, Subagents, Skills), each with how many are on. Instructions,
    Subagents and Skills show each item's full text, rendered, in the detail pane.
    - **Live:** `ListSettings` every 2 s while the tab is shown, so edits made to the files elsewhere
      appear within a few seconds; nothing is redrawn when the listing has not changed.
    - **Rows:** a switch, a readable name, the exact text under it, and an origin badge (`orch`,
      `you`, `external` for what was already in the file). A hook is named after what it runs: known
      tools (Orca's `.orca/agent-hooks` wrapper, cc-status, cc-safety-net, rtk) by name,
      `orch-hook` and `serena-hooks` with their subcommand, anything else by its program's base name.
      Its matcher is a chip, and the full command is a truncated monospace line (in full in the
      detail pane). The section picker reads "Hooks · 37 on" or "Hooks · 35 of 37 on".
    - **Filter:** the toolbar's search field keeps items whose name, command or matcher match. A removed or missing item says why. A
      change in flight shows a spinner; a refusal (for example, the file changed underneath, or
      the file does not parse) is shown under that row.
    - **Detail:** the selected item's group, ID, origin, when it changed, and the exact JSON written
      to the file, with **Remove…** (confirmed) for items you added or orch found. An instruction
      module instead shows its title, description, topic and installed path, and its full text
      rendered as Markdown (`ModuleDetail`, with `MarkdownRenderer`), so it can be read without
      opening the file.
    - **Add:** the toolbar's Add opens a form built from the kind's fields as orchd describes them
      (hooks and permission rules); required fields and whole numbers are checked before sending,
      and orchd's refusal is shown in the form.
    - **Scope:** the header shows the file and "This Mac only": choices live in this machine's
      `orch.db`.
    - **Reuse:** `SettingsModel` (OrchKit) takes the provider names it shows, and the list, row,
      detail and add-form views in `SettingsComponents.swift` take a provider and kind, so a tab over
      another tool's settings reuses them. Every string from a file goes through `displaySafe`.
  - **Safety Net:** cc-safety-net in Claude Code (`GetSafetyNet`, read when the tab opens and on
    **Reload**).
    - **State:** a badge (Protected, Rules incomplete, Not installed, Old copy installed, Update
      available, Disabled), the installed and pinned version with the pinned commit and release
      date, any competing copy, what is wrong with the rules, and plugin files that could not be
      read.
    - **Rulebooks:** every source `rule.json` lists, in order, marked orch or yours. Each rule reads
      as one phrase ("Blocks `git worktree add`") with its reason under it, and has the same switch
      as the Claude tab: it goes through the cc-safety-net settings provider (`SetSettingEnabled`
      on `<rulebook>/<rule>`), so both tabs agree. A rulebook cc-safety-net would skip shows why.
    - **Actions:** only the action that applies is shown, as the primary button: **Install**
      (missing, old copy, or disabled), else **Upgrade** (outdated), else **Repair rules** (rules
      not ok, rule files only); otherwise the header says "Up to date". Each sends `InstallSafetyNet`
      with a 10-minute deadline.
      While it runs, the tab polls `GetSafetyNet` every second for the current step; afterwards it
      shows the result, the error, and the command output. orchd's refusal when an action is
      already running is shown as is.
    - **Text:** rule names, reasons, paths, errors and command output come from files and commands,
      so all of it goes through `displaySafe`.
- **Dispatch:** a sheet that sends `Dispatch` with an agent, an optional task kind (showing what
  `RecommendModel` would route it to), an optional pinned model, an optional working directory
  (chosen with a folder picker) and the task body.
  - **Validation:** it checks orchd's own rules before sending: the agent name pattern, a non-empty
    body up to 64 KiB, and an absolute `cwd`. orchd still validates on its side.
  - **Sending:** ⌘↩, not plain Return, so pressing Return in a text field never starts an agent.
  - **After sending:** the form clears the body, so a second click cannot queue the task twice.
    It shows the route orchd actually chose, and warns when no worker is enabled, because the
    task then waits.
  - **Lost answers:** dispatch gets a 30 s deadline, because routing may build a live proposal
    first. If the answer is lost (deadline, dropped connection), the task may already be queued,
    so the form says so, keeps the body, and refreshes the task list instead of inviting a blind
    retry.
  - **Late results:** a send that finishes after the form closes is dropped, so it can't bring
    back a stale result.
  - **Task kinds:** the form's list copies `routing.Kinds`, and a Go test fails if they drift.

`SearchModel`, `SourcesModel`, `RestartModel`, `TasksModel` and `DispatchModel` in OrchKit hold this
logic, behind small `MemoryAPI`, `ControlAPI` and `TasksAPI` protocols so views and tests depend only
on what they use.

## Open at login

`LoginItem` wraps `SMAppService.mainApp`, and the menu's "Open at login" checkbox turns it on or
off. If macOS registers the app but wants the user's approval, the menu links to System Settings →
Login Items. The state is re-read every time the menu opens, because it can also change in System
Settings. A binary running outside an app bundle cannot register, so the checkbox is disabled there.

## Daemon control

**Start** and **Restart** run `orch daemon start|restart`, which already chooses between brew
services and launchd. An app launched from Finder gets launchd's minimal `PATH`, so it looks for
`orch` in `/opt/homebrew/bin`, `/usr/local/bin`, `~/.local/bin` and `~/go/bin`. The command runs
from an argument array, never through a shell. `orch` itself adds the same Homebrew and `~/.local/bin` directories to its
`PATH` at startup, as orchd does, so the `gh` and `brew` it runs are found even with launchd's
minimal `PATH`.

## Brand

The logo is two SVG files in `macos/Resources/Brand/`:

- **`icon.svg`:** the app icon. Three rings, one per coding agent (Claude Code, Codex, Gemini),
  overlap on the memory they share. The art fills Apple's 824 pt icon grid inside a 1024 canvas.
- **`glyph.svg`:** the 18 pt menu bar glyph. The rings sit further apart than in the icon so they
  stay distinct at that size.

`build-app.sh` renders `icon.svg` with AppKit's own SVG support (`scripts/render-icon.swift`) into
every size `iconutil` needs. It packs them into `Contents/Resources/AppIcon.icns` (named by
`CFBundleIconFile`) and copies the glyph in as `MenuBarGlyph.svg`. No extra tools are needed.

Where the logo appears:

- **Menu bar:** the glyph, as a template image macOS tints, while orchd is healthy, with the
  needs-you count beside it.
- **Tray menu and Dashboard headers:** the app icon while orchd is healthy (`HealthMark`).
- **About Orch:** the menu opens the standard About panel, which takes the icon and version from
  the bundle. A menu-bar-only app has no app menu to reach it from.
- **Finder, Login Items and notifications:** macOS shows the bundle's icon.

Degraded, down and unknown replace the logo with their warning symbol in its color, because those
states must stand out. The README uses `icon.svg` directly. To change the logo, edit the SVGs and
rebuild.

## Build, sign, release

- **`make app`:** assembles `build/app.noindex/Orch.app`, ad-hoc signed by default. Set
  `SIGN_IDENTITY` to a Developer ID Application identity to sign with the hardened runtime and a
  secure timestamp, which notarization requires.
- **`make app-install`:** builds the app and installs it as `/Applications/Orch.app`, where Finder,
  Launchpad and the cask put apps. It uses `~/Applications` when `/Applications` is not writable,
  and `INSTALL_DIR` overrides both.
  - It first asks a running copy to quit, then replaces the bundle and launches the new one;
    `NO_LAUNCH=1` skips the launch.
  - It removes a copy an earlier install left in the other folder, but only one whose bundle id is
    `com.willesq.orch`, so Spotlight and Login Items see a single Orch.
  - This is the way to run the app from source until the cask ships.
- **Bundle settings:** `LSMinimumSystemVersion` is 15.2.
- **Tests:** `make app-test` runs the tests, and `make app-cover` applies the 80%-per-file gate
  to `OrchKit` (generated code excluded).
- <a id="snapshots"></a>**Snapshots:** `ORCH_SNAPSHOT_DIR=<folder> swift test --package-path macos
  --filter OrchAppSnapshots` renders the Spaces section, the "enforcement off" banner, the harness
  integration banner (window and menu bar, both disabled modes), its disable sheet and Claude tab
  row, the menu
  bar panel's switches, the Spaces pane (at 790 pt and the 320 pt companion width, in
  screen-share-safe mode, and with its Relabel now control before, during and after a run), its
  Activity and Review pages, each step of its setup wizard, and the Memory pane's filter bar
  (spaces on and off), a hit's inspector and the Search results in light and dark from sample data,
  writing one PNG each. It draws offscreen
  (`cacheDisplay`), so no window appears, the installed app and orchd are not involved, and no
  Screen Recording permission is needed. Without `ORCH_SNAPSHOT_DIR` the suite is skipped.
- **CI:** `app.yml` runs on pull requests to `main` that touch `macos/**`, `orchd.proto` or the
  Makefile. It checks codegen drift and runs the coverage gate; it does not assemble or upload
  the app, since the release builds its own. No checks run on `main`: the PR is the gate. To try
  a branch's app, build it locally with `make app`.
  - **Build cache:** the Swift package build (`macos/.build`, dependency checkouts, the protoc
    plugins) is cached as `swift-<main|branch>-macos-26-<Xcode>-<SHA of Package.resolved>`. A PR
    restores its own cache, else the one `cache-main.yml` saved on `main` when `Package.resolved`
    last changed. The release workflow restores no cache.
- **Release:** the `app` job in `release.yml` runs after the binaries are released and always
  attaches `Orch_<version>_darwin_arm64.zip` to the release. The build happens before any signing
  material is on the runner, and only versions pinned in `Package.resolved` are used.
  - **With the Apple secrets:** it imports the Developer ID certificate into a throwaway keychain,
    re-signs, notarizes with an App Store Connect API key and staples. It then dispatches the tap's
    `bump-cask.yml` with the version and sha256 (the cask URL carries the version).
  - **Without them:** the zip is ad-hoc signed, and the cask is bumped only when the repository
    variable `ORCH_APP_CASK_ADHOC` is `true`, because Gatekeeper blocks an ad-hoc app that Homebrew
    downloaded until the user allows it.
- **Installing:** the `orch-app` cask in `willesq/tap` depends on the `orch` formula, which
  stays the owner of the binaries and of `brew services`.
- **Runners:** the Swift dependencies (swift-crypto, swift-log, swift-service-lifecycle) need
  Swift 6.2, so the app jobs run on `macos-26` and select its newest Xcode 26.
