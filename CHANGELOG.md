# Changelog

## Unreleased

- Go: for 30 s after the host resumes from a suspend, a failed reconnect is retried within 500 ms and one attempt is bounded to 5 s, and an attempt the host was suspended with is ended at once. Before, only the first attempt was immediate and the backoff then doubled, so a laptop awake for a few seconds often slept again before it had connected. `Options.OnHostResumed` tells the executor about each resume.
- Go: a `screen_live_result` line may carry `reason` (the host's code for a refusal, such as `screen_locked`, `display_asleep`, `screen_permission_denied`, `stale_generation`, `publish_failed`). `ScreenLivePipe.Call` then answers the refusal as a JSON-RPC error whose message is still `screen_host_rejected` and whose `data.reason` is that code, so the platform can tell the viewer why. A host that sends no reason is answered as before.
- bma: the CLI's contract snapshot is beeos-managed-agents a597834f4, which declares BMA's own members of the official objects in its schemas; `bma sessions events send` gains `--input-controls` and `--scope`. The executor protocol is unchanged.

## 1.43.0

- Go: `RunAs.Cgroup` (Linux) is an open cgroup v2 directory every workload starts in (`CLONE_INTO_CGROUP`): bash, processes, PTY terminals, stdio MCP servers, brains and ACP agents run as the workload user. The executor can then limit the workloads' memory apart from itself, so a workload that fills the machine is OOM-killed in its own cgroup instead of starving the executor until it stops answering. Nil keeps the executor's cgroup, as before. TypeScript and Python are unchanged.

## 1.42.0

- bma: `bma up` and `bma login` use the unprefixed names of the device authorization grant: the request sends `machine`, and the answer is read from `machine_id`, `workspace_id`, `organization_id`, `display_name`, `labels` and `executor_url`. Please upgrade the CLI: an older CLI cannot connect a computer or sign in once the platform stops sending the `bma_` names.

## 1.41.0

- bma: the BMA API names its fields without the `bma_` prefix (for example `delivered`, `sequence`, `harness`, `requirements`, `placement`, `interrupt_outcome`), and the CLI reads and writes those names. Please upgrade the CLI: on an older CLI, `bma sessions send --wait`, `bma sessions launch --wait` and `bma sessions chat` no longer list a turn's deliverables once the platform stops sending the old names. API command flags follow the new names (`--harness`, `--requirements`, … instead of `--bma-harness`, `--bma-requirements`, …), and `agent.schema.json` accepts `harness` and `requirements`. The CLI's contract snapshot is beeos-managed-agents 3bdba0c61.
- The executor protocol is unchanged; executors and `bmad` need no update.

## 1.40.0

- Go: a mounted session's anchor is aged on the wall clock. Before, its age used the monotonic clock, which stands still while a machine is paused, so after a pause longer than the platform's 30-minute anchor lifetime the executor still thought its anchor fresh.
- Go: an anchor renewal the platform answers `404` (the anchor expired) is final: the executor logs that the session's files need a fresh anchor and does not renew that anchor again; the session's next process start or `session_files.sync` brings one (the platform sends `session_files.sync` for every session resumed by `executor.register`). Before, it sent the renewal again on every scan (2 s) for as long as the session stayed active. Other renewal failures are retried after 15 s, doubling up to 2 min, instead of on every scan.

## 1.39.0

- Go, TypeScript, Python: an agent event the platform refuses with `-32013` and `data.reason` `sequence_reused` (it holds another event at that sequence: the executor numbered new events from a sequence it had already used) is numbered, with every later unacked event, from `data.expected_sequence`, also when that lies past the event's own sequence. Before, an `expected_sequence` past the head always meant "stored", so such events were dropped.
- Go, TypeScript, Python: a `session.event` conflict that names `expected_sequence` (a gap or a reused sequence) is resynced at once even when the platform marks it `retryable`. Before, the platform's retryable gap answer made the executor resend the same sequence forever.

## 1.38.0

- Go: `DesktopControlGate` keeps a human lease while its controller shows life at most `DesktopControllerLiveness` (15 s) apart — input or a heartbeat on the media channel, **or a platform renew** of the lease — instead of 5 s of media-channel heartbeats only. A controller whose media channel joins slowly (5–10 s on a flaky network) or drops for a few seconds keeps control; before, the gate released it after 5 s and every later renew was refused with `current_lease_mismatch`. The 15 s follow LiveKit's own disconnect timeout (5 s pings, 15 s timeout).
- Go: held keys and buttons are released after `DesktopInputIdleRelease` (5 s) without input or a heartbeat on the media channel, while the lease stays; the controller's input is admitted again when it comes back. A platform renew does not keep them held.
- Go: a handback of a lease the gate already released without handback (or of a lease that is not current) is refused with `data.reason` `current_lease_mismatch`, like a renew of it; the platform answers it with a definitive `409 lease_expired`.

## 1.37.0

- Core read: a page is at most 2000 lines (`ReadLineLimit`, as Claude Code's Read and Codex's read_file) and 128 KiB (`ReadByteLimit`, was the 48 KiB bash inline limit); a view that ends before the file closes with `[Lines a-b of N. The file continues: read again with offset=b+1.]` (a line longer than the page is shown cut and says so). Before, a file over 48 KiB was cut silently, and the model read it again and again in pieces.

## 1.36.0

- Go: a daemon GET (the session files manifest a process start loads, the session context, the memory manifest) that the platform answers with a retryable `529` (for example `process_anchors_unavailable` while a replica is replaced) or a `503` with `Retry-After` is retried with a jittered backoff (the platform's `Retry-After` when it sent one) for at most 30 s in total. Before, the first answer failed the process start and reached the model as a tool error. When the budget runs out the error says `still unavailable after N attempts over …` and wraps the last answer; any other answer fails at once. `DaemonHTTPError.RetryAfter` carries the platform's `Retry-After`. Uploads and other writes are not retried. TypeScript and Python have no daemon file route and are unchanged.

## 1.35.0

- Executor registrations can declare `workspace_read_recovery` to receive absolute workspace text reads that can wait for the person at the computer to approve folder access. Executors without this capability continue to use the existing process route.

## 1.34.0

- Go: `ProcessOptions.ConsentWait` declares how long `Launch` may hold a `process.start` for the consent of the person at the computer (for example a desktop app allowing a screen capture) as `capabilities.process.consent_wait_ms` (executor contract 2.15.0). The platform waits that much longer than its 30 s request timeout for the answer, so a start the person allows late is no longer an unknown outcome for the model. Zero (the default) declares nothing.
- Contract snapshot: executor contract 2.15.0.

## 1.33.0

- Go, TypeScript, Python: the control channel reads frames of up to 8 MiB (the platform's control frame limit in both directions, executor contract 2.14.0; Go read 4 MiB, TypeScript and Python 1 MiB) and every registration and `executor.capabilities.update` declares it as `capabilities.max_control_frame_bytes`. The platform sends an executor no frame larger than it declares (1 MiB when it declares nothing), so an agent whose tools and their schemas make a `turn.start` of several MiB starts its turns on this release; on an older one the turn ends at once with `turn_config_too_large`.
- Contract snapshot: executor contract 2.14.0 (2.13.0 included: `turn_config_too_large`, inputs by reference above the frame limit).

## 1.32.0

- Go: `screen.control` grant/renew and `screen.live` start/renew read `ttl_ms` (executor contract 2.12.0): the lease runs `ttl_ms` from when the command arrives on the monotonic clock, so a machine whose wall clock drifted keeps human control (before, a clock 2 s behind the platform refused every grant with `deadline_too_long`). `expires_at_ms` stays the platform-clock deadline that signed input packets name; `DesktopControlGate.SignedInput` checks a packet's expiry against the grant's and against the platform time derived from the remaining monotonic lease, never the machine's wall clock. Without `ttl_ms` (an older platform) the wall-clock deadline applies as before. `ScreenLiveCommand.Deadline(now)` gives a screen host the lease end the same way.
- Go: a refused `screen.control` keeps its message (`desktop_control_not_current`, `desktop_input_outcome_unknown`, …) and names the rejecting branch in `data.reason` (`deadline_too_long`, `controller_busy`, `stale_epoch`, …).
- Go: `executor.heartbeat` carries `sent_at_ms`, the executor's wall clock, for the platform's clock skew metric.

## 1.31.0

- Go: computer use screenshots fit the model's image limits (executor contract 2.11.0, `tool.call` `image_limits`): a call that names them (Claude 4.7 and later: 2576 px on the long edge and 4784 visual tokens of 28x28 pixels) is fitted to them, others keep 1568 px / 1.15 MP. Zooms, batch screenshots and browser screenshots alike; coordinates map back with the same factor.
- Go: a single `computer_action` (not `clipboard_read`, `clipboard_write` or `browser`) whose result has no image ends with a screenshot of its target taken after a 1 s settle (none for `wait`), so the model sees the outcome without another `computer_observe`. A failed screenshot is reported in the text; the action still succeeded.
- Go: `ComputerWindowsBackend`: a backend that sees windows (the Cua driver; `DesktopControlGate` passes it on) makes the executor declare `capabilities.computer_windows`; a wrapping host implements it to keep it. A local brain's computer use tools describe windows, `open_app` and `menu` only on such a backend.
- Go: a local brain's `computer_observe` / `computer_action` inputs are generated from the contract (`computer_tools_gen.go`, `open_app`/`menu` with `app`/`menu_path` are now contract actions, `ComputerActionOpenApp` and `ComputerActionMenu` generated); `computer_observe` defaults to `allow` (no effect on the desktop), `computer_action` stays `ask`.

## 1.30.0

- Go: typed browser operations in `computer_action` (`action: "browser"`, `ComputerBrowserRequest`): a backend that implements `ComputerBrowserBackend` (`CuaDriver` does) offers page-scoped operations in a driver-owned temporary Chrome profile (no attach to the user's profile, no JavaScript, no raw CDP). `CoreOptions.AdvertiseBrowserUse` declares `capabilities.browser_use` (executor contract) only when set and the backend supports it; the local brain's `computer_action` describes and accepts `browser` only then.
- Go: a write to a mounted read_write memory store that did not reach the platform (network loss, 404, 429, 5xx) is queued as a `SessionMemoryReport` (`rejected`, "was not saved") besides failing the close with `EIO`, so the model learns of it from `process.read` / `session_files.sync` even when a shell redirection ignores the `close` error and exits 0.

## 1.29.0

- Go: only a session with work in flight holds one of the Core's slots (`CoreOptions.MaxSessions`, `MaxSessionsPerBrain`), as the executor contract says of idle sessions. When a new session (a `session.assign`, or a local brain's session) needs a slot, the Core releases its least recently used idle session a harness assigned: no tool call or request in flight, no running process, no MCP server of its own. It is stopped like `session.stop` but without `session.ended`; its workspace stays, and the harness's next `session.assign` of it (sent before the session's tool calls) opens it again. `session.assign` answers `executor_busy` (-32009) only when every session that counts is busy; before, the 17th open session of a machine was refused although 16 sat idle. `Capability.Busy` lets a capability keep a session's slot (the process capability does while a process runs).
- Go: `Harness` assigns a session again when its `tool.call` is answered `session_not_active` (the executor released it while idle) and sends the call once more.
- TypeScript, Python: `agent.max_sessions` bounds running turns, not open sessions: a `turn.start` while that many turns run answers `executor_busy`; a session whose turn ended holds no slot.

## 1.28.0

- Go: mounted read_write memory stores are written through (BMA ADR-0111 item 7) instead of being mounted read-only, and an executor that mounts declares `capabilities.session_files.memory_writeback` too. A file opened for writing is staged in the executor and its `close` (or `fsync`) stores it with `PUT …/memories?path=` against the sha256 it had when opened (none for a new file); `unlink` deletes against its sha256; a rename inside the store writes the target and deletes the source (directories and other mounts: `EXDEV`). The store wins a conflict: the entry shows the store's version (or is gone) and the call fails with `EIO`; a memory rule's refusal fails it with `EFBIG` (over 100 kB, at the write), `ENOSPC` (store full), `EROFS` (archived, no longer read_write) or `EINVAL`; nothing reaching the platform (not_saved) is `EIO` with the store's content kept. Scratch names (hidden, `~`, `.tmp` and the other outputs scratch forms) stay in the executor and are never sent, so write-temporary-then-rename saves one version. More than 50 deletions of one store between two refreshes are `EPERM`. Outcomes other than written are queued as `SessionMemoryReport`s (process.read, session_files.sync). Symbolic and hard links, extended attributes, `chmod` and `chown` are `EPERM`. Files of a read_write store are 0644 and its directories 0755, the session identity's. `SessionSource` gains `WriteMemory`, `DeleteMemory` and `Report`; `SessionFilesStats` counts commits, conflicts and commit failures.

## 1.27.0

- Go: `session_files.sync` shows the session's files as a `process.start` does (executor contract 2.9.0): besides the memory stores it syncs the manifest's uploads into `<root>/<session id>/uploads` (copy mode; a mounting executor already mounted them), creates `outputs`, and its `download_token` becomes the session's anchor, so the outputs walk uploads what the session writes. A brain on the machine (an ACP brain whose tools the `LocalToolRoute` runs) starts no process, so this sync before each of its turns is what shows it its uploads and collects its outputs.
- Go: a bash tool command of an agent session (the `LocalToolRoute`'s and `tool.call` bash) gets `BMA_MEMORY_DIR` when the session mirrors memory stores, as its processes do (the Core takes the session files of `NewProcessCapability`).

## 1.26.0

- Go: `SessionFiles` writes back the session's `read_write` memory stores (executor contract 2.8.0, `capabilities.session_files.memory_writeback`, BMA ADR-0110). A file the agent creates, changes or deletes below `<root>/<session id>/memory/<slug>/` is sent to the store against the digest the mirror wrote (`PUT`/`DELETE …/session-memory/{memory_store_id}/memories?path=`, `X-BMA-Memory-Base-SHA256`) on the 2 s walk once it settled, when a process of the session ends, and before every mirror refresh (process start, `session_files.sync`), so a refresh never drops an unsent change. The store wins a conflict (its version replaces the file); a memory rule's refusal leaves the file and is not retried until it changes; more than 50 deletions of a store in one pass are refused; a store directory without its marker entry is not written back from. Every outcome that did not land is reported once in `ProcessReadResult.session_memory` or `SessionFilesSyncResult.session_memory`. Writeback never fails a process, sync or turn; what cannot reach the platform is retried by the next walk. Files of `read_write` stores are `0644`; `read_only` stores are unchanged.
- Go: a session the walk forgets after 15 minutes without a process or `session_files.sync` (a long ACP turn editing memory with its own tools) parks its memory bases in `<root>/<session id>/.bma-memory-bases.json`; the next refresh takes them back and writes back what changed since, instead of overwriting it. A writeback pass that sends something keeps the session on the walk.
- Go: the memory marker lists each store's `access`; a local brain's file tools may write below a `read_write` store's directory (nothing else of the memory mount).
- Go: with `SessionFilesOptions.RunAs` the directory and files of a `read_write` store belong to the session's identity (re-applied at every refresh), so the session can change, create and nest memories there; `read_only` stores stay the executor's (`0444`).
- Go: a mounting executor (`SessionFilesOptions.Mounter`) does not declare `memory_writeback`: a mounted store is not a copy to write back from.

## 1.25.0

- Go: session files can be mounted instead of copied (executor contract 2.7.0, `capabilities.session_files.mount`, BMA ADR-0111). With `SessionFilesOptions.Mounter` (`sessionmount.New` on Linux, root, `/dev/fuse`) `SessionFiles` hands each session's listing to the mounter at the copy's points: `<root>/<session>/uploads` is one read-only file system and each memory store `<root>/<session>/memory/<slug>` another, at the same paths, with the marker and `BMA_MEMORY_DIR`; outputs are still scanned. Content is read through the session's anchor, uploads lazily in 8 MiB ranges (`Range`), and cached by sha256 (`sessionmount.Options.CacheDir`, 2 GiB); a mount answers only the session's identity (`SessionFilesOptions.RunAs`, default the executor's user) and root. A failed mount fails the process start or `session_files.sync`. While a session is active (a running process, an open agent session, activity in the last 15 minutes) its anchor is renewed every 10 minutes (`POST …/session-anchors`); an idle session is unmounted. `sessionmount.Probe` checks a machine can mount, `sessionmount.DetachStale` detaches mounts a previous executor left; `SessionFilesOptions.MountUnavailable` and `SessionFiles.Stats` feed `ClientOptions.HeartbeatSessionFiles` (`executor.heartbeat` `session_files`).

## 1.24.0

- Go: `CoreOptions.SessionRunAs` gives every session its own OS identity: called at the first `session.assign` (and when an on-machine brain opens a session), its `RunAs` is the session's for bash tools, processes, stdio MCP servers, file tools and the session workspace (0700); `CoreOptions.RunAs` stays the identity of what no session owns. The workspace's parent directories (`WorkRoot/<brain>`) are then the executor's, 0711, so a session can neither list nor enter another session's workspace. `CoreSession.RunAs()` returns the session's identity.
- Go: `SessionFilesOptions.RunAs` gives each agent session's files to its identity: `<root>/<session id>` is the executor's with the session's group (0750) and `outputs` the session's (0700), re-applied before every process and memory sync; a link in place of either is refused.
- Go: a package install that is not `Privileged` runs with HOME and USER of the session's identity.
- Go: `CoreOptions.WorkRootAliases`: directories that, as a session's cwd, mean the session's workspace like `WorkRoot` does (for example the workload user's home when the work root is elsewhere).

## 1.23.2

- bma: `bma run` (and so `bma up`) wires the SDK `SessionFiles` like BeeWork Local: the executor declares `capabilities.session_files` (with `memory`) at `~/.bma/sessions` (below `BMA_HOME`), serves `process.*` and `session_files.sync`, mirrors the session's uploads and memory before its processes, uploads `outputs`, and the on-machine brain's file tools read and write those directories (`ACPAgentOptions.SessionFilesRoot`).

## 1.23.1

- bma: the session file schema (`cmd/bma/schema/session.schema.json`) and the `sessions launch` example describe an attached file at its path in the session's uploads directory (`/mnt/session/<session_id>/uploads/<name>`); the example attaches `CHANGELOG.md` with `files:` so the message carries the path the session shows, instead of the `/mnt/session/uploads/<name>` that holds no file on the machine. The generated help of the session resource commands follows the next `contracts/bma-api` update.

## 1.23.0

- Go: `SessionFiles` mirrors the session's memory stores (executor contract 2.6.0, `capabilities.session_files.memory`): the `memory_stores` of the session files manifest are written read-only to `<root>/<session id>/memory/<slug>/<path>` before every process of the session and on the new `session_files.sync` request the platform sends before each turn of a session with memory (on-machine brains and read-only tool calls start no process). Unchanged files are kept by sha256, everything the agent changed or added is restored or removed, a marker `memory/.bma-memory.json` lists the stores, and processes get `BMA_MEMORY_DIR`. `files.MemoryDir(sessionID)` names the directory for sandbox profiles. Sessions without memory stores are unchanged.
- Go: the file tools of an on-machine brain read `<root>/<session id>/memory` (read-only mount `memory`, also accepted by `ACPAgentOptions.SessionMounts`).
- Go: `Capability.UnscopedMethods` registers methods of a session-scoped capability that name no executor session.

## 1.22.3

- bma: `bma sessions send --file` and `bma sessions launch` name each attached file in the message at the `mount_path` the session shows for it (its path in the session's uploads directory, `/mnt/session/<session_id>/uploads/<name>`), not at `/mnt/session/uploads/<name>`, where the machine has no file.

## 1.22.2

- bma: in `bma sessions chat`, `/exit` or `/quit` at a tool approval or custom tool prompt ends the chat and answers nothing (1.22.1 sent it as the reason of a deny).

## 1.22.1

- bma: `bma sessions send --file` mounts the uploaded file with `type: file` (1.22.0 left it out and the API refused the resource with 400 `invalid_field`).

## 1.22.0

- bma: `bma sessions launch -f session.yaml` starts a session from a file in one step: the agent (a name or ID, a pinned version, or an inline definition applied like `bma agents apply`), the environment or machine pool (by name or ID; a name must match exactly one item, an ambiguous name exits 2 and an unknown one 4, each listing the candidates), title, metadata, resources (local files are uploaded and mounted), vault IDs and the first message with its attachments (`--message`, `--file`). The launch is idempotent: its key (a digest of the file and of every file it uploads, or `--idempotency-key`) is the Idempotency-Key of every create and is stored in the session's metadata as `bma_cli_launch_key`, so a rerun finds that session instead of creating another and does not send the message twice. `--wait` prints the agent's reply and the deliverables, `--stream` the turn's events, `--interactive` continues as `bma sessions chat`. Schema: `cmd/bma/schema/session.schema.json`; examples in `cmd/bma/examples/`.
- bma: `bma agents apply -f agent.yaml` creates the agent of that name or updates it to the file; an update that changes nothing stores no version (schema `cmd/bma/schema/agent.schema.json`).
- bma: `bma sessions chat <id>` talks to a session in the terminal: the reply streams in, tool approvals and custom tool results are answered at the prompt, Ctrl-C interrupts the turn. `bma sessions interrupt <id>` stops the current turn (safe to repeat). `bma sessions wait <id> [--state idle|running|requires_action|terminated] [--timeout]` waits for a state and prints the session. `bma sessions list --status` filters by state, including `requires_action` (idle sessions whose turn waits for the user). `bma profiles use --interactive` picks the profile and the workspace from lists.
- bma: `bma sessions send --file` attaches files (uploaded and mounted at `/mnt/session/uploads/<name>`); `--wait` also prints the deliverables (`--json`: `session_id`, `stop_reason`, `text`, `pending`, `outputs`). A followed turn sets the exit status: 0 `end_turn`, 7 waiting for input (`requires_action`), 8 failed or the session ended; 124 when `sessions wait --timeout` passes.

## 1.21.0

- Go: `(*Terminals).CloseTerminal(terminal_id, reason)` ends one terminal for the embedding executor exactly as `terminal.close` does (the same code path): the attached consumer receives a `closed` frame with `reason`, instead of the `exit` of a shell the executor killed itself. Unknown ids are ignored.

## 1.20.0

- Go: `NewTerminals(TerminalOptions)` serves `terminal.open`, `terminal.attach` and `terminal.close` (executor contract v1.1 `terminal`, kinds human and agent): one PTY per `terminal_id` that outlives its client, 1 MiB of output kept for a resume (`gap` when the resume point fell out), one attachment and writer lease at a time, output flow-controlled by acks, resize, exit and close, each attach over the outbound `bma.terminal.v1` host socket it names (ticket in the Authorization header only). Unix runs the shell on a pseudo-terminal in its own session (`RunAs` sets its identity); Windows runs it on a pseudo console (ConPTY) in its own Job Object, with resize. Without argv a terminal runs the requested shell, else `SHELL -l` (Unix) or `COMSPEC` (Windows), in the requested directory, else `TerminalOptions.Dir` or `HOME`, in a UTF-8 locale. `TerminalOptions.Launch` sees the command, directory and environment and may change them (a sandbox wrapper) or refuse the open; `DenyEnv` drops request variables the host keeps private. This is the implementation BMA's cloud executor ran, now shared by every executor.

## 1.19.0

- Go: the `process.read` that reports an ended process of an agent session (`SessionFiles`) retries a failed output upload for up to 10 s before it answers, and lists the session outputs it found changed in `session_outputs` (executor contract 2.5.0: `path`, sha256 `digest` of the content on the machine, `uploaded`). A failed upload is no longer a silent success: the platform reads the ended process again while one is pending, tells the agent which outputs are still uploading, and delivers the version the turn left even when its upload lands after the turn's final reply. Reading the ended process again retries what is still pending.
- Go, TypeScript, Python: the contract snapshot is executor contract 2.5.0.

## 1.18.0

- bma: the CLI's contract snapshot is beeos-managed-agents 4956ce415, where every operation has its reference docs: each API command's help describes its flags, and its example and documented answer come from the contract's examples (organization admin, memory stores, models, webhooks, vaults, skills, desktop and terminal commands gain flags for their documented parameters and body members).

## 1.17.0

- Go: a brain whose tools run on this machine (a `BrainHost` / `ACPAgent` without `PlatformTools`: DSH, Claude Code, Codex on a local app, `bma up`, a sandbox machine) gets the platform's web tools (executor contract 2.4.0, `agent.platform_tools` and `platform_credentials` `platform_tools`): turn.start `config.platform_tools` offers `web_search` and `web_fetch`, which the brain offers its model like its other tools under the turn's policy and approvals; each call goes to the platform tools endpoint of turn.start metadata `platform_tools_mcp_url` with `platform_tools_mcp_token` (renewed through `tools_token.refresh`), never to this machine, and is reported as `agent.tool_use` / `agent.tool_result`. Without the credential a call is refused (`tools_unavailable`). The brains' own web search and fetch stay off (Claude Code starts without built-in tools, Codex with `web_search` disabled), so search is the platform's, metered and governed. A host with `PlatformTools` (hands possibly elsewhere) does not declare it.
- Go, TypeScript, Python: the contract snapshot is executor contract 2.4.0.
- CLI: `bma search [query]` (`POST /v1/web_searches`: `--num-results`, `--recency`, `--allowed-domains`, `--blocked-domains`, `--locale`) and `bma fetch [url]` (`POST /v1/web_fetches`: `--max-chars`, `--format`) search the web and fetch a public page. Each run sends an Idempotency-Key (`--idempotency-key` to choose it), so a retried call is not charged twice. They are top-level commands (no `bma web-searches create`). The CLI's contract snapshot is beeos-managed-agents 11d26ec64.
- bma: every command shows examples (`--help`, `bma docs`). An API command's example is the documented call of its operation (path parameter examples as arguments, the query and body examples as flags, fields without a flag in `--body`), generated by `tools/cligen` from the contract's examples; its long help adds the documented JSON answer. The root help describes the output formats (`--format`, `--all`, `--query`) and the exit codes.

## 1.16.0

- Go: the DSH brain rebuilds a session it holds no conversation for from its past on the platform (`agent.history_rebuild`, `session.history`) when bma-dsh-acp does (initialize `_meta.bma.historyRebuild`, bma-dsh-acp >= 0.3.5): `session/new` carries `BrainOpen.History` as `_meta.bma.history` (the events as `session.history` answered them) and the turn answers `context_rebuilt: true`. An older bma-dsh-acp is not declared to rebuild.
- TypeScript: a `Harness` serves `session.history` through `AgentPlatform.sessionHistory` (omitted: method not found, as before).

## 1.15.2

- Go: the local tool route's bash command (`LocalToolRoute`, the ACP agent's own bash) writes its stdout and stderr to one pipe; the SDK copies it into the output file. Before, the output file itself was the command's stdout and stderr: under a sandbox that denies the file's path (BeeWork Local's Seatbelt profile denies its data directory, where `CoreOptions.ToolOutputDir` is), macOS raw `cat` and `dd` failed with `stdout: Operation not permitted`. The answer, the output file and a command left in the background behave as before; a command's leftovers that keep the pipe open are cut off 2 s after it exits.

## 1.15.1

- Go: a claude-code stream that stalls after content ends the turn `model_stream_idle` before the CLI's own watchdog fires (no stream event for nine tenths of its idle limit). The watchdog abandons the stream and sends the CLI's non-streaming request at once, so the interrupt that followed could lose the race and the turn made a second model request.

## 1.15.0

- Go: the claude-code and codex brains rebuild a session they hold no conversation for from its past on the platform (contract 2.2.0 `agent.history_rebuild`, `session.history`): a fork's first turn, or a session whose local state is gone, continues with the earlier conversation and answers `context_rebuilt: true` instead of starting without it. The Claude adapter writes the past as the CLI's own transcript and resumes it; the Codex adapter writes it as a codex rollout of a new thread with the turn's tools and resumes it. Past images and files are named in a line of text. `BrainCapabilities.HistoryRebuild`, `BrainOpen.History`, `ReadSessionHistory` (inside `OpenTurn`) and, for a harness, `AgentSessionHistory`. The DSH brain does not declare it yet.
- Go, TypeScript, Python: the contract snapshot is executor contract 2.3.0 (from 1.25.0). Breaking: `fs.mount` / `fs.unmount` and `capabilities.fs` are gone from the contract (the platform has not sent them since 2.0.0), and with them `SkillViews` / `NewSkillViews` and the generated `Fs*` types; a session's skills reach an executor with `skill.install`. `ScreenLiveResult` is the generated type.

## 1.14.1

- Go, TypeScript, Python: a machine daemon token with neither machine id nor environment id posts its token request to the machine token alias `/api/v1/executors/token` again. Since 1.10.0 it went to `/v1/executors/token`, which the gateway serves only for an environment key (ADR-0023 3.3): every such executor got 401, reported as `ErrCredentialRejected` / `CredentialRejectedError`, and stopped as if its token had been revoked. Executors that set the machine id (`/v1/machines/{machine_id}/token`) or the environment id are unchanged. Upgrade from 1.10.0-1.14.0 if a machine executor may run without its machine id.

## 1.14.0

- bma: `bma sessions fork <session_id> [--through-input-id ain_…|--before-input-id ain_…] [--title] [--metadata]
  [--vault-ids]` forks a session (`POST /v1/sessions/{session_id}/fork`): a new session with a copy of the
  source's conversation up to a turn boundary; it copies the conversation only, not files.
- bma: an operation whose contract requires an `Idempotency-Key` sends one: `--idempotency-key`, or a new key
  per run (kept across that run's retries).
- bma: commands follow the public API document of beeos-managed-agents 4fef0564e.

## 1.13.1

- Go: a desktop control grant whose drain could not settle native input (for example a cold input worker on a new machine) blocks input as before, but the release of that same grant now recovers the gate. Before, the blocked gate kept the previous lease, the release was refused as `desktop_control_not_current`, and every later grant answered `recovery_required` until the executor restarted, so the machine could not be controlled.

## 1.13.0

- Go: a turn canceled while a claude-code tool call waits (an `ask_user_question`, a permission) now interrupts the CLI before the waiting call is released. Released first, the call's result reached the CLI ahead of the interrupt, and the CLI could send one more model request after the cancel.
- bma: the organization commands `organizations workspaces create|update`, `organizations invites create`,
  `organizations api-keys update`, `organizations users update` and `organizations workspaces members create`
  take their fields as flags (the public API document now carries their request bodies), and the admin
  lists take `--limit`, `--before-id`, `--after-id` and their filters.
- bma: flags of bracketed query parameters drop the brackets (`--group-by`, `--created-at-gte`; zsh globbed
  the old `--group-by[]`), and an array value (`--group-by '[workspace_id, description]'`) is sent once per item.
- bma: a body that is an `allOf` with variants (`machine-pools create`) offers its shared fields as flags.
- bma: `bma uninstall` of an install.sh installation (bma in ~/.bma/bin) no longer ends with "remove …/bma: no such
  file or directory" after it removed everything.
- bma: `go test -tags e2e ./cmd/bma` runs every API operation and hand-written command against a deployment
  (CI: cli-e2e on main), replacing tools/cli_e2e.sh.

## 1.12.2

- Same API as 1.12.1. The Go module retracts v0.0.0 to v1.12.1; npm and PyPI mark the
  earlier versions as superseded. Upgrade to 1.12.2.

## 1.12.1

- Go: with `CoreOptions.RunAs` (Linux), `read`, `glob` and `grep` now work, with the workload's file identity (fsuid, fsgid, supplementary groups) like `write` and `edit`, instead of answering "unavailable: use bash". The executor's own private files stay unreadable to them; the workspace confinement is unchanged.

## 1.12.0

- Go: `NativeDesktopLease` (optional, next to `NativeDesktopResizer`): an input device with its own exclusive control lease, such as a phone whose own agent must stop while a person controls it. The `DesktopControlGate` calls `Hold(ctx, until)` on a `screen.control` grant (after draining, before the holder's first input; a refusal refuses the grant) and on every renew (a refusal keeps the old deadline), and `Drop(ctx, resume)` when the human lease ends (handback: `resume` true; release, expiry, recovery: false). A failed drop answers the release `ErrDesktopInputUnknown` and is retried by the next release of the same lease. Implementers without it are unaffected.

## 1.11.0

- Go: removed `Client.UploadArtifact` and `CoreOptions.UploadArtifacts`, and the `DefaultMaxArtifactBytes` constant. The executor gateway serves no `POST /v1/environments/{environment_id}/artifacts` (a request gets 404 `route_not_found`) and the platform dispatches no work to an environment executor that could use it, so `Core` no longer advertises the `artifacts` capability and always truncates bash output over `InlineResultBytes`. `NewArtifactRef`, `NewArtifactContentBlock` and `ArtifactRef` stay for results that reference an artifact from elsewhere. TypeScript and Python never had an upload call. Breaking for callers of the removed names (none known).

## 1.10.0

- A client with neither environment nor machine id posts its token request to `/v1/executors/token` on the executor host (Go, TypeScript, Python); the `/api/v1/executors/token` spelling is gone.

## 1.9.0

- The default executor base URL is `https://executor.beeos.ai` (Go
  `DefaultBaseURL`, TypeScript and Python `DEFAULT_BASE_URL`). A base URL on
  `api.bma.beeos.ai` / `api.staging.bma.beeos.ai`, retired for executors, is
  replaced by `executor.beeos.ai` / `executor.staging.beeos.ai` (same routes;
  the daemon routes stay under `<origin>/api/v1/daemon`). Programs that store
  the URL persist the answer of `MigrateExecutorURL` (Go) / `executorOrigin`
  (TypeScript) / `executor_origin` (Python); `bma` rewrites the
  `executor_url` of `~/.bma/config.json` once.

## 1.8.0

- Go: a signed `resize` may carry `scale`, the viewer's devicePixelRatio × 100
  (100–400), signed as tag 6 with the two dimensions and the scale
  (contracts/bma/desktop-relay.md §5b); without `scale` the bytes stay tag 4.
  `NativeDesktopResizer.Resize(ctx, width, height, scale)` receives it (0 = not
  sent, 1×), so a desktop can render at the viewer's device resolution with its
  UI scaled instead of being upscaled on a high-DPI screen. Breaking for
  implementers of `NativeDesktopResizer` (one more argument).

## 1.7.0

- `bma` is now also the command line of the public BMA API (ADR-0102): a
  command per operation of `api/openapi/bma.openapi.yaml` (official Managed
  Agents resources and the `bma_` extensions), generated by `tools/cligen`;
  `bma login` (dashboard device authorization, a personal access token
  named after the computer; or `--with-token`), profiles, `auth status|token`,
  `sessions events stream` (resumes with Last-Event-ID), `sessions send
  --wait|--stream`, `files upload|download`, `skills push`, `completion`,
  `docs`; `--json`, `--format json|jsonl|yaml|table`, `--query <jq>`; exit
  codes 0/1/2/3/4/5/6/130.
- `bma upgrade` (checks the release manifest's sha256) and `bma uninstall`.
  The Node CLI `@beeos-ai/bma-cli` is gone (it was never published).

## 1.6.53

- Go: a refused `screen_input` says why in its `screen_input_result` code
  (`ScreenInputRefusal`): `control_not_current`, `human_takeover_pending`,
  `input_outcome_unknown`, `recovery_required`, `input_timeout`,
  `resize_unsupported`, otherwise `input_failed`. Before, every refusal but
  `resize_unsupported` came back with an empty code.

## 1.6.50

- Go, Codex: the continuation note of a reply cut at the output limit is the
  one every brain sends (`Output token limit hit…`), so the same conformance
  scenarios match; the cut text's end is quoted in it.

## 1.6.49

- Go, Codex: a reply cut at the model's output limit is continued (at most
  three times) before the turn ends `output_limit_reached`, as for every
  brain: a cut text resumes from the cut point; a cut tool call is discarded
  (it never runs) and the model is asked to split the work into smaller
  calls.

## 1.6.48

- Go: with `CoreOptions.RunAs`, a session workspace's missing parent
  directories (the default `WorkRoot/<brain>`, e.g. the sandbox brain's
  `WorkRoot/acp`) are created owned by the workload user, like the workspace
  itself. Before, the executor created them for itself (0700), so every process
  and bash call of such a session failed to start (`fork/exec …: permission
  denied`).

## 1.6.47

- Go: write and edit ask `CoreOptions.FileAccess` again right before they
  change the file (also edit with `replace_all` of a `LocalToolRoute`), and
  write nothing when the call's session was stopped meanwhile. An access
  that ended while the call ran (a narrower grant, a stopped turn, an
  expired switch) no longer lands. A hook now sees each write twice.

## 1.6.46

- Go: `CoreOptions.OutsideFiles` lets the file tools (read, write, edit,
  glob, grep) use an absolute path beyond the session workspace and mounts,
  as the user the executor runs as, when `FileAccess` allows that call. The
  hook is asked with `FileAccessRequest.Outside` and the absolute path; it
  requires `FileAccess`. Off (the default) such a path fails as before.
  Relative paths stay in the workspace. A host sets it for sessions with
  full access to the computer.

## 1.6.45

- Go, Claude: a text reply cut at its output limit is no longer failed at once;
  the CLI continues it (Claude Code's own bounded recovery) and only a prompt
  that still ends cut is `output_limit_reached`, as for every brain. A cut
  tool call (incomplete input) still fails the turn at once and never runs.

## 1.6.44

- Executor contract 1.25.0 (snapshot and generated types in Go, TypeScript
  and Python): `AgentCapability.steering` and the contracts between 1.21.0
  and 1.25.0; the clipboard computer actions are generated now.
- Go: steering (`agent.steering`). `BrainSession.Steer` hands the running
  `Prompt` one more input, read at the brain's next step boundary (after the
  results of the current tool calls, before the next model request); a
  brain that cannot take it now answers `ErrNotSteered` and the host prompts
  it after the running one, in the same turn. `BrainCapabilities.Steering`
  makes the host declare `agent.steering`. `BrainHost` steers every
  `turn.input` that arrives while a prompt runs and closes the turn's input
  before it ends: a later `turn.input` answers conflict, so an accepted
  input is always read in its turn.
  - DSH: `_bma/session/steer` (bma-dsh-acp >= 0.3.4, `initialize`
    `_meta.bma.steering`).
  - Claude: a user message written while the CLI runs a turn, read with the
    next tool result (`--replay-user-messages` tells when the CLI took it);
    one written after the last tool result runs right after the turn, in the
    same prompt.
  - Codex: `turn/steer` while codex waits for a tool call's result (codex
    restarts a model request an input is steered into); an input held until
    the turn ends runs as the prompt's next `turn/start`.

## 1.6.43

- Go: a PTY process (`io_mode: pty`) keeps the output it wrote right before
  exiting. The PTY master was closed when the process was reaped, which
  discarded output pump had not read yet (on Linux a command's last lines,
  such as `stty size`, could be missing). The master now closes when pump
  reaches end of output, or after a 2 s drain grace if a background process
  keeps the terminal open.

## 1.6.42

- Go: signed desktop input carries `text` (tag 5: uint16 byte length and the
  UTF-8, 1–1024 bytes without NUL or control characters other than tab, CR,
  LF). Committed input-method text is one event instead of per-character
  keysyms; `DesktopInputEvent.Text` reaches the native input. On macOS it is
  typed with `CGEventKeyboardSetUnicodeString` in runs of at most 20 UTF-16
  units. `DesktopSignedInput.SigningBytes` returns the signed bytes.
- Go: the signed-input golden file is the shared
  `contracts/bma/desktop-input.vectors.json`; the gate is tested against
  every vector's ACK.

## 1.6.41

- Go: control release is idempotent. A release of a lease that is no longer
  current succeeds (it holds no input), and a duplicate release that arrives
  while the same lease is releasing waits for that release and answers its
  outcome instead of `desktop_control_not_current`. A viewer that hands
  control back and is revoked right after is no longer disconnected. Handing
  back a lease that is no longer current is still refused.

## 1.6.40

- Go (macOS): a `key` input whose keysym is a printable Latin-1 character or
  an X11 Unicode keysym (`0x01000000 | code point`) without a physical ANSI
  key is typed whole on key down with `CGEventKeyboardSetUnicodeString`,
  independent of the keyboard layout and input method; key up holds nothing.
  Chinese and other non-ANSI text, typed or pasted, no longer fails the input
  and drops control. Shortcut keys keep their physical key codes.

## 1.6.39

- Go: optional `NativeDesktopRestorer`. The control gate calls
  `RestoreDesktop` when a human lease ends (release, expiry, recovery, close),
  after input is released, so the size a holder fitted does not outlive its
  control. A restore failure never changes the control outcome.
- Go: `ScreenLiveCommand` carries the session's desktop `width`/`height` on
  `screen_live_start` (both or neither; rejected on other commands).

## 1.6.38

- Go: add signed desktop resize input through the existing control lease and
  optional native resizer. Resize is cancelled when its lease expires or is
  released; unsupported hosts return an explicit rejection.
- Go: preserve native input order while processing screen lease heartbeats
  independently of long-running resize operations.

## 1.6.37

- **Optional session context maintenance (contract 1.19.0).** Typed
  `session.compact` and `session.compact_cancel`. Go (`AgentSessionCompactor`)
  and TypeScript (`AgentHandler.compactSession` / `cancelCompactSession`)
  agent runtimes offer an explicitly enabled maintenance handler: turns,
  close and suspension are excluded while it settles, exact concurrent
  retries join, and the durable receipt and summary hash are validated.
  Cancellation binds the same version, source input and model and requires a
  durable publication fence or the already-applied receipt; `settled` is
  filled by the SDK from its own pending work. Both handlers are required
  before `agent.context_maintenance` is advertised (Go withholds it,
  TypeScript refuses the configuration). No ordinary turn or message event
  is emitted. A failed `session.close` releases its close reservation, so
  the session keeps taking turns.
- Python carries the generated methods and types, refuses both RPCs and
  refuses to advertise the capability. Existing agents are unchanged.
- The SDK does not authorize platform users, compact context itself or
  enable a product capability.
- Contract 1.19.0 snapshot regenerated from BMA main (#1848/#1849).

## 1.6.36

- Go: preserve the exact millisecond deadline and local monotonic clock when
  granting or renewing signed screen input. A valid packet is no longer
  rejected because clock resampling shortened its acknowledged lease.

## 1.6.34

- **Go: skills by copy for executors without FUSE (`SkillViews`).** macOS
  and Windows local services cannot mount bma-file (ADR-0021 §9), so a local
  brain never got its session's skills. `NewSkillViews(SkillViewsOptions{Root:
  <session_files.root>})` with `core.Register(views.Capability())` declares
  `capabilities.fs.copy_views: ["skills"]` (contract 1.18.0); the platform
  then sends the same `fs.mount` / `fs.unmount` it sends a FUSE executor, and
  SkillViews copies the view: bma-file `/list` (paged) and `/read` (in
  ranges), each file's size and sha256 checked, a temporary directory renamed
  into `<root>/<session>/skills`, read-only. `mounted` only when every file
  is there; `fs_unavailable` or `mount_failed` otherwise, nothing left
  behind; a path that is not the session's skills directory is `-32602`. A
  repeated `fs.mount` (token renewal, reconnect) replaces the in-memory token
  and copies nothing; a copy longer than 25 s goes on and the next
  `fs.mount` answers; a copy already on disk that matches is kept;
  `fs.unmount` removes only the skills directory. `Mounted` and `Remove` for
  hosts that reap session directories.
- **Go: `ACPAgentOptions.SessionMounts`** narrows the session directories a
  local turn's file tools reach and the model is told about (`uploads`,
  `skills`, `outputs`; nil: all three). With `[]string{"skills"}` the note
  names only the skills directory, so a host that does not collect outputs
  does not ask for deliverables there.
- **Contract 1.18.0** snapshot from BMA main 574fdf45 (`make contract-sdk`):
  `copy_views` and `FsEntry` (1.18.0), `desktop.attach` (1.16.0),
  `session.history` (1.15.0), and the computer use contract this SDK has
  carried since 1.6.24, now merged in BMA as 1.17.0. Since 1.6.24 the
  snapshot had come from an unmerged BMA pull request; it now regenerates
  exactly from BMA main (`tools/check_contract.py --regenerate`).

## 1.6.33

- **Tested with bma-dsh-acp 0.3.1** (`testdata/bma-dsh-acp`; BMA tag
  dsh-acp-v0.3.1, #1509): its model requests that fail before any content
  with HTTP 502/503/504, a `retryable` error body or a connection error are
  retried up to twice with backoff, so one gateway 503 no longer ends a
  local turn. The SDK's model proxy passes the status and body through and
  does not retry itself. Hosts that pin the bundled brain to the SDK's
  testdata version (a host's `versions.lock`) move to 0.3.1 with this
  release.

## 1.6.32

- **Go: `wait` ignores a window instead of refusing the call.** A batch whose
  `wait` step named `pid` and `window_id` was refused whole
  (`invalid_tool_input: step 2: wait takes only duration`, 2026-11-15). A
  window changes nothing about a wait and grants nothing, so it is dropped
  and the step's result says "pid and window_id are not used by wait and
  were ignored"; `coordinate` or `text` on a wait is still refused. An input
  that does not check stays the call's tool error (`is_error`), which the
  model reads while the turn goes on, on every route (now covered by a test
  with the real bma-dsh-acp). The turn that failed after that error
  failed on its next model request (HTTP 503 from the model endpoint), not
  on the error.

## 1.6.31

- **Go: `menu` needs the full path.** A `menu_path` of one top-level label
  (`["File"]`) made the driver open that menu and leave it open; the next five
  File > New Folder calls each reported success and made no folder
  (2026-11-15). A one-label path is now refused before
  the driver: "menu_path needs the full path, the menu item last, for
  example ["File", "New Folder"]; to see which items there are, use
  computer_observe (the window's tree has the menu bar)". The tool schema
  asks for 2-16 labels. The driver's `invoke_menu` result says nothing about
  a menu left open, so nothing is closed afterwards.

## 1.6.30

- **Go: `menu` runs with the window's app in front.** The menu bar belongs
  to the front app, and a user switches to an app before using its menu.
  Run in the background, Finder's File > New Folder made the folder without
  leaving its name in edit, so the name typed next went nowhere (2026-11-15,
  real Mac, TextEdit in front: 0 of 3). Now, when the app is not the front
  app (LaunchServices), `menu` first brings the window to the front with
  `bring_to_front`, which leaves it there; an app already in front is left
  alone, and the result says when it was brought forward. The same flow
  then renamed 3 of 3 folders (menu, type, Return; checked on disk) and no
  key reached TextEdit. Without a front app query (not macOS) the menu runs
  as before.
- **Go: driver advice about batching steps is dropped whole** (the sentence
  after a `run_steps` hint was left behind).

## 1.6.29

- **`bma disconnect` forgets the machine token only when BMA removed the
  machine.** A 404 `route_not_found` (a deployment without the route) counted
  as "already gone" and the local token was deleted while the machine stayed;
  now only a removal (204), an unknown machine (404) or a rejected token (401)
  does. The `cmd/bma` tests no longer reach this computer's service manager.

## 1.6.28

- **Go: keys the window did not take in the background are sent in the
  foreground with the app in front.** 1.6.23 dropped the foreground key
  delivery and only brought an app in the background to the front, so with
  Finder already in front every `type` into its rename field ended in
  `no_focused_text_input` (CU3: 5 of 5 and 7 of 7).
  Now `type` and `key` that end in `no_focused_text_input`, or in a refusal
  before input that recommends the foreground, are sent once more with
  `delivery_mode: "foreground"` after the window's app is made the front app
  if it is not (`bring_to_front`, which leaves it there; LaunchServices tells
  the front app). With the app already in front the driver's hand-back of
  the front after a foreground delivery does nothing, so an edit that lives
  only while its app is in front keeps going. On a real Mac (2026-11-15,
  Cua Driver 0.38.0, Finder in front, Pinyin ITABC selected) 6 of 6 names
  typed this way landed whole (`a1`-`b3-4x2ty8ws`, checked on disk), the
  input method did not take the keystrokes, and no key reached another app.
  The result says "sent with window W (pid P) in front" or "brought window W
  (pid P) to the front, where it stays". Without a front app query (not
  macOS) nothing is retried. Clicks are unchanged. A folder created with
  ⌘⇧N while Finder is in the background does not stay in rename: the model
  still has to bring Finder to the front first (0 of 3 that way).

## 1.6.27

- **`bma`: quieter service log and the Mac's own name.** `bma run` leaves out
  debug traces (a harness's raw protocol output) unless `BMA_DEBUG` is set,
  and `bma up` suggests the macOS Computer Name (System Settings) as this
  computer's name instead of a host name that can be a network address.

## 1.6.26

- **Go: `computer_action` gets `clipboard_read` and `clipboard_write`.** An
  agent can now read the machine's clipboard text and put text on it (Cua
  Driver `clipboard_read` / `clipboard_write`; Windows and macOS hands), the
  shape of the vendors' clipboard tools (Cua Driver, Browserbase live view).
  Like `open_app` and `menu` they are actions beyond the contract's
  `ComputerAction` enum; they take no `coordinate`, `pid` or `window_id`
  (`clipboard_write` needs `text`, at most 1 MiB; `clipboard_read` takes
  none) and the result of a write never repeats the text. The local brain's
  `computer_action` schema and description list them.

## 1.6.25

- **Go: a viewer's observation is not scaled.** An observation that names
  `image_format` (the platform's desktop snapshot) keeps the screen's pixels
  and size again; only model observations are scaled to the image limits
  (1.6.24).

## 1.6.24

- **Go: computer use batches, zoom, hover, key hold and wait; screenshots fit
  the model's image limits** (contract 1.14.0, additive). `computer_action`
  action `batch` takes `actions`: up to 20 steps run in order in one call, the first failure
  stops the batch (later steps answer "Not executed: an earlier computer
  action in this batch failed."), every step is reported and the result ends
  with a screenshot of the last step's target, so a form costs one model
  round trip instead of one per field (Anthropic computer use tool, batch
  actions). New actions `mouse_move` (hover), `hold_key` and `wait`
  (`duration` seconds, at most 10, also per batch). `computer_observe` takes
  `region` `[x0, y0, x1, y1]`: that part of the last screenshot at full
  screen resolution (zoom), cropped in Core for every backend; coordinates
  stay those of the full screenshot. A screenshot over 1568 px on the long
  edge or about 1.15 megapixels is scaled down in Core (box filter) and the
  model's coordinates are mapped back with the same factor
  (`ComputerFrame.Scale`; backends and preflighters receive screen or window
  pixels as before). A batch asks for approval when any step does
  (`ComputerUseApprover`). Backends implement `mouse_move` and `hold_key`
  (`ComputerActionRequest.Duration`); `wait` runs in Core. `CuaDriver` maps
  `mouse_move` to `move_cursor` and refuses `hold_key` (the driver has no
  key hold).
## 1.6.23

- **Go: an input that needs its window in front brings it there and stays,
  instead of borrowing the front.** 1.6.19 retried an input the driver
  refused in the background with `delivery_mode: "foreground"`: the driver
  brings the window to the front, types and gives the front back at once.
  That hand-back ended edits that live only while their app is in front
  (2026-11-15, Finder's rename field kept 9 of 12 characters). On a real
  Mac, typing into the rename field with Finder in front landed 3 of 3
  names whole, and a paste chord sent in the foreground did not reach the
  field at all (it ran Finder's Edit > Paste). Now such an input brings the
  window to the front with `bring_to_front`, which leaves it there, and runs
  the same input again in the default way; the result says "brought window
  W (pid P) to the front, where it stays". It happens when the driver
  refuses the input before delivery and recommends the foreground, and, for
  `type` and `key` only, when it answers `no_focused_text_input` while the
  SDK finds (from LaunchServices, `lsappinfo`) that the target app is not the
  front app: macOS sends keyboard input only to the key window of the front
  app, so keys for an app in the background have nowhere to go. With the app
  in front `no_focused_text_input` still goes to the model (no field has
  the focus; click it first), and `click` is not retried for it. Non-ASCII
  text into web content without the clipboard is typed to the app brought to
  the front in the same way. The SDK no longer uses the driver's foreground
  delivery.

## 1.6.22

- **Go: the claude CLI's transcript is looked for in the CLI's own config
  dir.** 1.6.20 took the first `HOME` of the CLI's environment (the
  process's) instead of the last (the host's `ACPAgentOptions.Env` overrides
  it, as the CLI sees it), so a host that sets `HOME` or `CLAUDE_CONFIG_DIR`
  for the CLI had every resumable `claude-code` conversation reported as
  lost. The last `HOME` counts, and `CLAUDE_CONFIG_DIR` outranks it.

## 1.6.21

- **`bma up` asks its questions only on a terminal.** A standard input that
  is a character device but not a terminal (`bma up </dev/null`, a script, a
  container exec) counted as interactive, so `bma up` printed the remote-brain
  question and read an empty answer. It now checks for a terminal; elsewhere
  the defaults apply (remote brain off, harnesses from `--harness`).

## 1.6.20

- **Go: a local conversation that is gone is reported, not continued
  silently.** `BrainHost` answered `resumed: true` for every `turn.start`
  that carried an `executor_session_ref`, before it had opened anything, so a
  brain that had lost its local state (state directory or volume replaced, a
  machine rebuilt, the brain's own store emptied) started a blank
  conversation, or failed the turn, without the platform or the user knowing.
  Now the host opens a conversation to resume before it answers `turn.start`
  and answers `resumed: true` only when the brain confirms its state for that
  handle exists. Otherwise it starts a new conversation and answers
  `resumed: false` with a new `executor_session_ref`
  (`<session id>@<random>`, never one the session had): the platform sees a
  different handle without `resumed` and tells the user the earlier context
  is lost (`harness_context_lost`; contract
  `TurnStartResult.executor_session_ref`). A handle the executor keeps is a
  continuation. What "the state exists" means, by brain:
  - `claude-code` (claude CLI): the CLI's transcript
    `<config dir>/projects/<project>/<conversation uuid>.jsonl`, with the
    config dir of the CLI's own environment (`CLAUDE_CONFIG_DIR`, else
    `HOME/.claude`). The conversation uuid is derived from the handle.
  - `codex` (codex app-server): the adapter's thread record of the handle in
    the state directory **and** codex's rollout file for that thread in the
    BMA Codex home (`sessions/*/*/*/rollout-*-<thread>.jsonl`, or
    `archived_sessions/`).
  - `dsh` (ACP agent): the agent's `session/load` of the handle finds the
    session (ACP resource-not-found otherwise).

  `BrainAdapter.Open` answers `ErrConversationLost` for a conversation to
  resume that the brain does not hold, before creating anything, and
  `BrainOpen.New` carries the handle of a new conversation; `BrainAdapter.Ref`
  is removed. Handles of earlier releases (the session id; for the claude
  CLI the UUID of the session id) are still resumed when the state exists.
  The model proxy's session header still carries the platform session id.

## 1.6.19

- **Go: an input refused in the background goes in the foreground when the
  driver recommends it.** Sheets and panels that must be the app's key
  window take no background input: on a real Mac (2026-11-15, Cua Driver
  0.38.0) all 11 `type` calls into Finder's Go to Folder sheet came back
  `off_space_or_ax_unresolved` with `escalation.recommended: "foreground"`,
  and the model never got through. Now `click`, `type` and `key` (and the
  paste of non-ASCII text) that the driver refuses before any input
  (`effect: "refused"`, or `background_unavailable`,
  `off_space_or_ax_unresolved`, `window_not_key`) with that recommendation
  run once more with `delivery_mode: "foreground"` (the driver brings the
  window to the front, acts and gives the front back); the result says
  "delivered in the foreground". Only the driver's recommendation decides:
  without it, without a window, or after a partial delivery nothing is
  retried, and a window that is really on another Space is the host's to
  refuse first. Input stays in the background by default. `menu` (no
  foreground route) answers `window_not_key` with what to do: act on the
  focused sheet or dialog by its own window id, or close it.

## 1.6.18

- **Go: a call whose ctx ends no longer drops the executor connection.**
  The WebSocket library closes the whole connection when a write's ctx ends
  during the write, even right after the frame went out; a canceled turn
  could so take the channel down under the platform's next call (`executor
  channel is not connected`). An ended ctx now fails only its own write, and
  only the deadline bounds a write in progress.

## 1.6.17

- **Go: Codex as a local brain (`ACPProfileCodex`, `NewCodexAppServerAdapter`).**
  The adapter drives the official `codex` CLI, unmodified, through its app
  server (JSON-RPC over stdio) with the owner's own credentials in a Codex home
  of BMA's (`CODEX_HOME` in `ACPAgentOptions.Env`): the platform tools and the
  turn's tools are dynamic tools the host approves and runs, every built-in
  tool is off (command-line settings and a model catalog with each model's
  tool mode and extra tools cleared), and a home with a configuration file is
  refused. Pinned releases 0.168.0 and 0.169.0 (`codexPins`);
  `tools/fetch_codex_cli.sh` fetches one. Models and reasoning efforts are
  those codex reports (`model_credentials: owner`); cancel, resume across
  executor restarts, images, host tools, custom tools, input skills and the
  contract's stop codes as for every brain. `examples/local-dsh` takes
  `-profile codex`.

## 1.6.16

- **Go: a turn canceled while its `interaction.request` is still unanswered
  withdraws the interaction** (`interaction.cancel`, reason `turn_canceled`).
  The platform may already have opened it, so the approval card no longer
  stays open after the turn ended.

## 1.6.15

- **Go: an agent turn ends when the executor gives up its sessions after the
  harness lease expired.** A Mac that slept for two hours (2026-11-14) came
  back with a local turn waiting for an approval: the platform had meanwhile
  failed the turn ("the agent executor restarted and lost the turn") and
  canceled the approval, so the turn went on, asked again, and waited for an
  answer that never came. RunTurn never returned and a host that counts its
  running turns kept one forever. The client already dropped the sessions it
  held past the lease and stopped Core's; now `ServeAgent` closes its agent
  sessions there as `session.close` does: the running turn's ctx is
  canceled and awaited, then `AgentHandler.CloseSession` gets
  `AgentSessionLostReason` (`lease_expired`). No `session.ended` is sent: the
  platform ended them already. The log line is "session <id> stopped:
  executor lease expired", as for Core sessions.

## 1.6.14

- **Go: a `turn.start` right after the previous turn's
  `session.status_idle` starts the turn** instead of answering `-32013 a turn
  is already running`: the idle event went out just before the session was
  released, so a client that starts the next turn on that idle could lose the
  race. A start that finds the previous turn already ended now waits for its
  release. 1.6.13 was tagged but not published (its release checks met this
  race); its `bma` command ships in this release.

## 1.6.13

- **`bma`: connect this computer to BMA with one command.** `cmd/bma` is a
  release binary (macOS and Linux, arm64 and x86_64):
  `curl -fsSL https://beeos.ai/bma/install.sh | sh` (or
  `brew install beeos-ai/tap/bma`), then `bma up`. `bma up` signs the
  computer in through the console (device authorization: the owner approves
  a short code in the browser and picks the workspace, name and labels; no
  token is copied), asks which harnesses to use, downloads their pinned
  releases into `~/.bma/harnesses/<id>/<version>/` and checks them against
  the pinned sha256, checks the owner's own harness login (offering the
  harness's sign-in), and installs a user service (LaunchAgent on macOS,
  systemd user unit on Linux) that runs `bma run`: this computer's hands and
  the harness as its brain on one executor connection. The machine token is
  kept in the login keychain (macOS) or a 0600 file. Also `bma status`,
  `bma harness list|add|login`, `bma disconnect`. `remote_brain` is off unless
  the owner turns it on (`--remote-brain` or the question in `bma up`).
- **Go: harness catalog** (`Harnesses`, `HarnessByID`, `HarnessKind`): each
  harness a node can run as its brain with the owner's credentials — its
  pinned releases (URL and sha256 per platform), the arguments of its login
  check and sign-in, the variables handed to it, and `HarnessKind.NewBrain`,
  which starts it through its adapter. Claude Code (`claude-code`, adapter
  `claude-cli`) is the first; its releases are the adapter's pins.
- Release assets: `bma-<os>-<arch>.tar.gz`, `bma-manifest.json` (version and
  sha256 of each archive, read by `install.sh`), `install.sh`, `bma.rb`.

## 1.6.12

- **Go: a turn whose agent defines `ask_user_question` runs again with
  `ACPAgentOptions.AskUserQuestion`.** 1.6.9-1.6.11 refused every such
  `turn.start` with `-32602 invalid params: custom tool ask_user_question has
  the name of one of the executor's tools`: the built-in `ask_user_question`
  was added first and the agent's custom tool of the same name (which a
  host application gives every agent) clashed with it. Both are the same
  ability, a custom tool call of the session, so the agent's definition now
  wins: the built-in one is offered only when the agent has none, the tool
  appears once, and a call is the session's custom tool call. Any other
  custom tool with the name of one of the executor's tools is still refused.

## 1.6.11

- **Go: `open_app` reopens a running app that shows no window (macOS).**
  On a real Mac (2026-11-14, Cua Driver 0.38.0) WeChat with its main window
  closed (⌘W, the app still running) stayed without a window after
  `launch_app` and `bring_to_front`, so the 1.6.9 recovery (launching it
  again) did nothing; `open -b com.tencent.xinWeChat` and
  `open -g -b com.tencent.xinWeChat` brought the main window back, and `-g`
  left the front app alone. Opening a running app through LaunchServices
  sends it the reopen event a click on its Dock icon sends; the driver's
  background launch does not. `CuaDriver.OpenApp` now runs
  `/usr/bin/open -g -b <bundle id>` (no shell, bundle ids only) when the app
  is not brought to the front or has no window on the current desktop, then
  brings it to the front and reads its windows again (up to five times,
  400 ms apart, as the window comes a moment later), and only then brings
  its largest hidden window forward. Other systems launch it again as
  before. A result without a usable window now says how to get one
  (`computer_action menu` with a hidden window's id, or observe the screen).
- **Go: the `computer_action` description asks for `pid` and `window_id` on
  every input** instead of describing screen coordinates without them.

## 1.6.10

- The contract snapshot and the generated types (Go, TypeScript, Python) are
  at contract 1.10.1: `InteractionScope` names what a session grant covers
  (a grant id and its rule: the tool and, for the shell tool, a command's
  program or one exact command). No behaviour of the SDK changes.

## 1.6.9

- **Go: computer use is checked before anyone approves it
  (`ComputerUsePreflighter`).** A click on another app or a key for a window
  on another Space was approved by the user and then refused by the driver.
  A backend that implements `PreflightObserve` / `PreflightAction` now
  refuses such a call first: for a local brain the order is input checks,
  preflight, approval (`ComputerUseApprover` or the platform's policy),
  execution, and a refused call asks nobody and runs nothing (reported
  `allow`, its result the refusal). A platform brain's `tool.call` was
  approved on the platform before it arrived; there the order is input
  checks, preflight, execution. An input the tool refuses is no longer asked
  either. The refusal text is `<reason>: <message>` (`NewReasonError`) or
  the error's own `<code>: ...` text.
- **Go: an action's coordinates must belong to the last screenshot.** Core
  keeps each session's last observation (screen or window, and its pixel
  size from the image) and passes it as `ComputerActionRequest.Frame`. A
  click, scroll or drag without `pid`/`window_id` while the last observation
  was a window is refused (`window_frame_required`) instead of being read as
  screen pixels (2026-11-14: window pixels (500,300) clicked the browser
  behind). It is refused rather than converted: a converted screen point can
  land on a window in front of this one.
- **Go: `computer_action` runs menu items (`menu`).** `action: "menu"` with
  `menu_path` (1-16 labels, for example `["Window", "Weixin"]`) and the
  window's `pid` and `window_id` (`ComputerActionMenu`,
  `ComputerActionRequest.MenuPath`); `CuaDriver` runs `invoke_menu`.
- **Go: `open_app` recovers an app without a usable window.** When
  `bring_to_front` fails or the app has no window on the current desktop,
  `CuaDriver` opens it again, brings it to the front and then brings its
  largest hidden window forward; it lists only windows on the current desktop
  and counts the others as not usable. `(*CuaDriver).OpenApp` returns the
  same as `OpenAppResult`. Observations also leave out windows on another
  Space.
- **Go: typing says whether the text landed, and picks its route by the
  field.** `type` ends with `typed: verified` (the driver confirmed it, or a
  native field of the window shows it), `typed: mismatch — ...` (no field
  shows it; with the closest field's text) or `typed: unverified — ...` (web
  content, or nothing to read), from one accessibility read without a
  screenshot. A driver's `type_text_incomplete` whose text the field shows is
  a success. The route follows the field, not the text: the driver's default
  inserts text through accessibility, exact for any Unicode, without the
  clipboard or a focus change; only web content (Electron, browsers) falls
  back to key events posted in the background, which garbled non-ASCII text
  (2026-11-14, Lark: 13 incomplete deliveries, characters out of order). So a
  window without web content, and ASCII text, keep the default; non-ASCII
  text into a window with web content is pasted, the usual way to insert text
  a keyboard cannot type (as Keyboard Maestro's Insert Text by Pasting,
  https://wiki.keyboardmaestro.com/action/Insert_Text), at the cost of the
  clipboard for a moment. The clipboard is used only when it holds plain text
  alone, which is put back right after; otherwise, or with
  `CuaDriverOptions.NoClipboard`, the text is typed with the window briefly
  in front. The window is judged by one accessibility read before non-ASCII
  text (about 0.5 s on a Lark window; the driver's elements carry no focus flag, so a window
  with any web content, or one it cannot read, counts as web content). The
  typed text is not logged or repeated in the result.
- **Go: driver advice names only what the model can call.** Driver hints,
  next calls and escalations naming `run_steps`, `delivery_mode`,
  `get_browser_state`, `set_value` and other tools the model does not have
  are dropped; `invoke_menu`, `get_window_state`, `launch_app` and the like
  are rewritten into `computer_*` actions (`cuaToolActions`, one row per
  action). Known refusals (`background_unavailable`,
  `off_space_or_ax_unresolved`, ...) read as what to do next. A structured
  failure is a `*CuaDriverError` (`Tool`, `Code`); one with effect `refused`
  is `ErrComputerActionRejected`.
- **Go: text-only models get no screenshot (`CoreOptions.ComputerVision`).**
  The host answers per session and model (`ComputerVisionQuery`); for
  `ComputerVisionTextOnly` the screenshot is taken but not sent, with a note,
  and unknown sends it.
- **Go: the `computer_action` description carries the rules** for frames,
  hidden windows, checking typed text before Return, the recipient before
  sending, and stopping after repeated failures.

## 1.6.8

- **Go: an executor reconnects as soon as its host resumes from a suspend.**
  A host that was suspended (a paused sandbox resumed from its snapshot, a
  Linux or macOS laptop waking from sleep) kept the connection it had before: nothing told
  the client it was dead until the next heartbeat went unanswered, and a
  reconnect backoff that was running still had its whole remainder to wait,
  because neither clock moves while the host is suspended. The client now
  compares the wall clock with the monotonic clock every 500ms; when wall time
  passed that the monotonic clock did not see (2s or more), it drops the
  registered connection and reconnects at once, or starts a pending reconnect
  now. A registration in progress is left to finish.

## 1.6.7

- **Go: nothing of a Claude Code turn follows its stop.** When a turn ended at
  a stop (`output_limit_reached`, a stalled stream, a refused request), what
  the CLI streamed before the interrupt reached it (it may already go on with
  the reply) was still reported as the turn's messages. It is now dropped, and
  a permission request in that window is refused.

## 1.6.6

- **Go: Claude Code reports a tool call when the CLI asks to run it.** The
  adapter reported every `tool_use` block as soon as the model's message
  streamed it; with several calls in one message the later ones' `agent.tool_use`
  (evaluated `ask`) showed before their approval was requested, so a client
  could answer a confirmation the platform did not have open yet. Each call is
  now reported at its permission request, one at a time as the CLI runs them,
  as the DSH adapter does.
- **Go: the Claude Code `bash` tool takes the platform's inputs only.** Its
  schema offered a `description` input that the platform's tools endpoint does
  not accept, so a call that set it came back without an outcome
  (`bad_gateway_reply`) when the hands were on another machine.
- **Go: a tool result of a canceled DSH turn follows its cancel.** When
  `turn.cancel` ended a custom tool call (or another call) of a DSH turn, the
  result could reach bma-dsh-acp before `session/cancel` and the agent asked
  the model once more; the answer now goes out after the cancel.

## 1.6.5

- **Go: Claude Code is the official `claude` CLI, driven directly.** The
  `claude-code` profile (`ACPProfileClaudeCode`, or `NewClaudeCLIAdapter`)
  drives the unmodified binary over stream-json and its control protocol,
  with no community adapter, Agent SDK or Node in between: a pinned release
  (version and sha256 from Anthropic's release manifest), the platform tools,
  host tools and `ask_user_question` on a loopback MCP server, permission
  requests answered by the host (deterministic `appr_` ids from
  `tool_use_id`), a conversation id derived from the platform session id with
  `--resume`, user images, `interrupt` on cancel. It runs on its owner's
  credentials (`model_credentials: owner`) and declares the models and
  effort levels the CLI reports at `initialize` (`AgentHarnessCapability.models`,
  contract 1.10.0); a turn's `model` and `thinking_level` are checked
  against them and passed unchanged (`--model`, `CLAUDE_CODE_EFFORT_LEVEL`;
  no level: none is sent). It gets the platform's complete system prompt
  (`--system-prompt`), and its stops follow the contract as for every brain:
  a reply cut at `max_tokens` fails with `output_limit_reached` (no automatic
  continuation), a stream that stalls after content with `model_stream_idle`
  (before content the CLI's one non-streaming retry answers), a request the
  API refuses (401/403, other 4xx) is not retried, a context overflow that
  compaction cannot fix is `context_too_large`. `ClaudeCLIOptions.Executable`
  names the official binary when `Command` is the owner's launcher of it
  (`examples/local-dsh -claude-executable`).
- **Go: brain parity with the platform brains** (brain conformance gate):
  a typed stop (`output_limit_reached`, `context_too_large`,
  `model_stream_idle`) is the `session.error` type, not only its message
  prefix; `agent.tool_result` always carries `is_error`; `platform_credentials`
  lists `brain_tools` first.
- **Removed:** the claude-agent-acp adapter of the `claude-code` profile, its
  pins and `testdata/claude-agent-acp`, and the prewarm that only it had
  (`ACPAgentOptions.DisablePrewarm`, `ACPAgent.WaitPrewarm`).
- **Go: `computer_action` can open an app, and both computer use tools ask
  the model what the step does.** A local brain had no way to start an app:
  `open` from bash fails in the sandbox, so the model clicked through Finder
  or searched with bash. `computer_action` now takes `action: "open_app"`
  with `app` (a name such as `TextEdit` or a bundle id such as
  `com.apple.TextEdit`; no `pid`/`window_id`), passed to the backend as
  `ComputerActionRequest.App` (`ComputerActionOpenApp`). `CuaDriver` runs
  `launch_app`, then `bring_to_front`, and returns the pid and the app's
  windows. `open_app` is an action of the host tool only, not of the
  contract's `ComputerAction` enum. Both tools also declare a required
  `description` string (one sentence in the user's language, with the app and
  the object, at most 40 characters, no coordinates) that a client can show as
  the step's title; the tools do not read it and a call without it still
  runs. The tool descriptions tell the model to use these tools rather than
  bash for desktop apps (`open_app`, then observe the window) and to check the
  recipient before sending.

- **Go: a host reads the session's egress from `session.assign`, and a replayed
  assign updates it (`CoreOptions.OnAssign`, `Capabilities.Egress`).** Contract
  1.9.0 hands a session's egress grant as `metadata.egress` of `session.assign`
  (the platform repeats the assign before tool calls, on reconnect and before
  the grant expires). A replayed assign was accepted and its metadata dropped,
  so a renewed grant never arrived. Now the newest assign's metadata replaces the
  session's (`CoreSession.Assignment`, and what a bash call's `LaunchRequest`
  sees), and `OnAssign` runs on every accepted assign, first or replay, so the
  host can keep per-session state from it; an error it returns refuses the assign
  (invalid params; a first assign creates no session, a replay keeps the previous
  metadata). `Capabilities.Egress` (`EgressCapability{forwarder}`) declares that
  the executor runs the egress forwarder. The contract snapshot and the generated
  types of all three languages are synced to contract 1.9.0 (`make contract-sdk`;
  additive types only, `EgressHandoff` among them). Without `OnAssign` nothing
  changes; TypeScript and Python behave as before.

- **Go: a turn's own tools and skills, in both adapters.** `BrainOpen.Tools`
  are a turn's tools besides the six: the agent's custom tools
  (`config.custom_tools`, contract 1.7.0; a call is an
  `agent.custom_tool_use` the user's application answers, never approved),
  the hands' computer use tools (`config.host_tools` when the hands are
  elsewhere, contract 1.8.0, run through the tools endpoint; this machine's
  own with `CoreOptions.ComputerUse`) and `ask_user_question`. The agent
  capability declares `custom_tools`, `host_tools` (with `PlatformTools`)
  and `input_skills`; selected skills are checked against `body_sha256`,
  reported in `effective.input_skill_receipt` and handed to the brain for
  their input only (`BrainInput.Skills`). Image blocks of a tools endpoint
  answer reach the model. bma-dsh-acp 0.3.0 takes the custom tools at
  `session/new|load` and the host tools and skills per `session/prompt`.
- **Go: the host continues a turn an executor restart interrupted, for every
  brain.** An input the brain had begun is not handed again: the host
  settles its tool calls the platform has no result of, under their own
  `agent.tool_use` events and approval ids (an answered approval is not asked
  again, a call that ran is not run again, one of unknown outcome is
  reported as such), and hands the brain a recovery note. Both adapters
  declare `turn_resume`.
- **Go: "always allow" is the platform's.** Permission interactions offer
  the scopes `once` and `session`; a session grant is recorded by the
  platform, which answers the session's later requests for the tool
  (contract 1.10.0), so the executor asks for every call and keeps no grant
  of its own.
- The contract snapshot and the generated types are at contract 1.10.0.

## 1.6.4

- **Go: `BrainHost` + `BrainAdapter`.** `ACPAgent` was the platform semantics
  of a local brain and the driver of two brains at once, with the Claude Code
  profile as branches through it. The platform semantics are now `BrainHost`
  (`ACPAgent` is the same type, `NewACPAgent` unchanged), and each brain is a
  `BrainAdapter` (bma-dsh-acp; claude-agent-acp) whose differences are stated
  by `BrainCapabilities`; `NewBrainHost` hosts any adapter. The host's source
  names no brain (a test enforces it). Behavior of both profiles is the same,
  with three corrections: a tool the turn's policy or `ToolPolicy` denies is
  refused without asking the platform for either brain (DSH asked and then
  refused at the gate); a remote tool call of the DSH brain carries its
  `agent.tool_use` id, as Claude Code's did; claude-agent-acp's idle
  auto-compaction is put off past any session's life, so the agent never
  starts a turn of its own.

## 1.6.3

- **Go: the host may decide which computer use calls need approval
  (`ComputerUseApprover`).** `computer_observe` and `computer_action` were
  asked on the platform every time, so one small desktop task meant dozens of
  approvals. A `CoreOptions.ComputerUse` backend that also implements
  `NeedsObserveApproval` / `NeedsActionApproval` now lets the calls it answers
  `false` for run without asking: they are reported as `allow`, recorded as
  allowed for the gate and get no `interaction.request`. Only the tools'
  declared default is replaced: the platform's `metadata.tool_policy` and
  `ACPAgentOptions.ToolPolicy` still apply when they name the tool. Backends
  without it, TypeScript and Python are unchanged.

## 1.6.2

- **Go and Python: a rejected `session.event` no longer leaves a hole in the
  session** (`ServeAgent` / `serve_agent`), the fix TypeScript got in 1.6.1.
  The outbox dropped an event the platform refused and went on, so the next
  event hit a sequence gap and the session stalled on `expected_sequence` for
  good. Now `-32603` (the platform's own failure; the event is idempotent) is
  sent again; a gap answer (`-32013` with `data.expected_sequence`) renumbers
  the unacknowledged events from it; any other rejection ends the turn at that
  sequence with `session.error` (`agent_error`, message `event_rejected: …`)
  and `session.status_idle` (`retries_exhausted`, `failed`), drops the turn's
  later events and stops its run. Go: the turn's context is canceled with an
  `*EventRejectedError` cause (`context.Cause`). Python: the turn's task is
  canceled after `AgentTurn.event_rejected` is set to an `EventRejectedError`.
  TypeScript is unchanged in this release.

## 1.6.1

- **TypeScript: a rejected `session.event` no longer leaves a hole in the
  session (`serveAgent`).** The outbox dropped an event the platform refused
  and went on, so the next event hit a sequence gap and the session stalled on
  `expected_sequence` for good (11-12: a storage deadlock answered `-32603`).
  Now `-32603` (the platform's own failure; the event is idempotent) is sent
  again; a gap answer (`-32013` with `data.expected_sequence`) renumbers the
  unacknowledged events from it; any other rejection ends the turn at that
  sequence with `session.error` (`agent_error`, message `event_rejected: …`)
  and `session.status_idle` (`retries_exhausted`, `failed`), drops the turn's
  later events and aborts its run (`EventRejectedError` is the abort reason).
  Go and Python are unchanged in this release.

## 1.6.0

- Add contract 1.5.0 types for per-input selected skill documents, explicit executor capability and applied-version receipts across Go, TypeScript and Python. SDK agents without the capability refuse selections before opening a session or invoking the handler; caller-supplied effective receipts are invalid. Ordinary inputs retain their previous behavior. A host opting in must verify and install the exact bytes and return the input-bound receipt; types alone do not implement skill execution.

## 1.5.2

- **Go: the host's model endpoint learns which session a request belongs to
  (`ACPModelUpstream.SessionHeader`).** The model proxy of `ACPAgent` knew the
  session of every request it forwarded but only called the host's `Header`
  hook, so a host could not account a model request to its session. When
  `SessionHeader` names a request header, every request forwarded to
  `Upstream` carries the platform session id of its turn (turn.start
  `session_id`) under that name, set before `Header` runs. The value never
  comes from the agent: the forwarded request is built anew and of the
  agent's headers only `Accept` is kept. Requests that go to the platform's
  own model endpoint (turn.start metadata `model_base_url`) never carry it.
  A name that is not an HTTP header name is refused by `NewACPAgent`. Empty
  (the default) changes nothing. The Claude Code profile has no model proxy
  and ignores it, as it ignores `Upstream`.

## 1.5.1

- **Go: a user's image reaches the local brain (`ACPAgent`).** A turn.start /
  turn.input file block of an image type (the platform's `file_id`, `name`,
  `mime_type`, `size_bytes`; bytes never travel on the control channel) is
  downloaded and handed to the agent as an ACP `image` content block
  (`data` base64 + `mimeType`, after the input's text) in `session/prompt`,
  where before only the text blocks were sent and the image was dropped. It
  needs an agent whose initialize reply declares `promptCapabilities.image`
  (bma-dsh-acp >= 0.2.2). When it does, and the host can fetch the file
  (new `ACPAgentOptions.InputFiles`, or `PlatformTools`: the turn's tools
  endpoint `<tools_mcp_url without /mcp>/files/<file_id>/content` with
  `tools_mcp_token`, as the platform's own brain host does), the agent
  capability declares `file_inputs` and the harness `image_inputs`, so the
  platform starts sending image input; otherwise both stay false and the
  platform refuses an image input itself. An image the executor cannot hand
  over ends the turn with a visible `session.error`, never a silent drop:
  the agent takes no image (`agent_protocol_error`), or the image is refused
  (`agent_error`) for a type outside png/jpeg/gif/webp, a size over 5 MB
  (`size_bytes` or the downloaded bytes), bytes that are not the declared
  type, a longest side over 8000 px, more than 100 images in one input, or a
  failed download. The limits are the Anthropic API's (vision docs: JPEG,
  PNG, GIF, WebP; 5 MB per image; 8000x8000 px; 100 images per request). The
  Claude Code profile does not declare image input yet (an image there fails
  with `agent_protocol_error`). File blocks of other types are still ignored.
- Tests: a real bma-dsh-acp 0.2.2 (`testdata/bma-dsh-acp`, `npm ci`) run end
  to end: a scripted OpenAI-compatible model endpoint receives the image.
  CI runs it in its own job (it fails, not skips, when the agent is missing).
- From 1.5.0 on main (#54): a `PlatformToolRoute` stale_turn renewal waits for
  the reconnecting executor channel, and the Claude Code profile's loopback
  MCP `tools/call` answers as an SSE stream so a call can outlast Claude
  Code's 60 s first-byte budget.

## 1.5.0

- **Go: a local DSH brain runs the model and thinking level the turn asks for
  (`ACPAgentOptions.Models`).** The host lists the models a turn may choose
  (contract `AgentModel`: `id`, `display_name`, `thinking_levels`,
  `default_thinking_level`), for example the models the node owner's account
  may use; they are the agent capability's `models`. A turn.start
  `config.model` must be one of them, otherwise the turn is refused with
  -32602 (never another model, as Claude Code refuses a model outside
  `availableModels`), and the turn's model requests go upstream with that
  model: `Upstream.Model` is now only the default of a turn that names none
  (before, it replaced the model of every request, so a turn's choice never
  took effect). `config.thinking_level` must be one of the model's levels
  (the reasoning effort values `none, minimal, low, medium, high, xhigh, max`;
  -32602 otherwise, a model without levels ignores it) and defaults to the
  model's `default_thinking_level`; the agent sends it as the request's
  `reasoning_effort` (prompt `_meta.bma.reasoningEffort`, bma-dsh-acp >= 0.2.2;
  with an older agent the levels are not declared, so a turn naming one is
  refused instead of running without it). `TurnStartResult.effective` reports
  the model and level applied. Without `Models` nothing changes for a turn
  that names no model; one that names a model or level now gets `effective`
  with the host's model and no level (the contract: an executor that lists no
  models ignores `config.model`), where before it echoed the requested model
  while requests still went out with `Upstream.Model`. The Claude Code profile
  refuses `Models` (it runs on the model its owner configured).
- **examples/local-dsh: `-models` and `-allowed-root`.** `-models` takes the
  JSON array of `AgentModel`; `-allowed-root` (repeatable, absolute) adds a
  directory a turn's `config.cwd` may be in besides `-work-root` (for example
  the folders a user picked as workspaces).
- Contract snapshot: descriptions of `AgentTurnConfig.model`,
  `thinking_level`, `permission_mode`, `AgentModel.thinking_levels` and
  turn.start `metadata.tool_policy` (contract 1.4.0, no new members).
- **Fix, Go: the ninth session never started - idle sessions no longer hold a
  slot, and resident sessions are bounded apart (`ACPAgent`, `ServeAgent`).**
  `AgentCapability.MaxSessions` (`ACPAgentOptions.MaxSessions`, default 8)
  counted every session the executor had seen until `session.close`, which the
  platform sends only when a session is archived. So after eight sessions,
  finished and idle ones included, `turn.start` for a ninth answered
  `executor_busy` (the platform keeps retrying: the task stayed "preparing")
  until the executor was restarted. Now it bounds the turns running at once
  (the slot is taken by `turn.start`, freed when the turn ends, is canceled or
  is refused), and a `turn.start` of an idle session is subject to it like a
  new one. Resident sessions are a separate, soft bound:
  `ACPAgentOptions.MaxResidentSessions` (default 75 % of the Core's
  `MaxSessions`, at least `MaxSessions`; more than the Core's is refused) - past
  it the least recently used idle session is suspended: ACP `session/close`
  (bma-dsh-acp releases the agent scope and keeps the JSONL; the transcript is
  not lost), its Core session and the memory of its turn state are released,
  and its next `turn.start` loads the conversation again (`session/load`, with
  the platform's `executor_session_ref` or the id the agent remembers). The
  platform keeps the session; event numbering and `ActiveSessions` do not
  change. A session with a running turn, or a bash command left running, is
  never suspended (the limit is passed instead), and the events of the session
  are acknowledged first. New optional interface `AgentSessionSuspender`
  (`MaxResidentSessions`, `SuspendSession`) lets a custom `AgentHandler` do the
  same; without it resident sessions are unbounded as before. `session.close`
  of a suspended session still cleans up (ledger file included).

## 1.4.1

- **Go: `PlatformToolRoute` renews a refused credential once and sends the
  call again (ADR-0029 §4.3, E4).** After the brain's executor reconnects the
  session is in a new epoch while the turn goes on, so the gateway refuses the
  turn's old tool token (401, `stale_turn`) - also for the retry of a call whose
  answer was lost in the outage. The route now calls `tools_token.refresh` at
  once, reopens its MCP session with the new token and sends the same call
  (same idempotency key), which returns the saved reply (`replayed`). A refused
  refresh (the turn is over) leaves the `stale_turn` answer as before.

## 1.4.0

- **Go: `ACPAgentOptions.SessionFilesRoot` (and `LocalToolRouteOptions.SessionFilesRoot`),
  a sandbox brain reads the session's mounted files with its own file tools.**
  Set it to the executor's `capabilities.session_files.root`. The file tools of
  a turn whose tools run on this machine then reach, besides the workspace,
  exactly the three directories of that one session below the root
  (ADR-0021): `<root>/<session id>/uploads` and `.../skills` read-only (`read`,
  `glob`, `grep`), and `.../outputs` readable and writable (`write`, `edit`
  too). On an executor with the FUSE session mounts (ADR-0021, `fs.fuse`) a
  file written there is committed by the mount when it is closed, so
  deliverables reach the platform without a separate upload; the SDK's own
  `SessionFiles` (copy and scan, anchored on a `process.start`) does not upload
  the outputs of a session that only has ACP turns: its daemon routes need a
  process anchor, which would take a contract addition. Before, a model could
  read the mounted skills and uploads only through `bash` (an approval each
  time). Each directory is opened
  as an `os.Root` of its own and has to be a real directory: `..`, another
  session's directory, any other path below the root, a symbolic link that
  leaves a directory (also one swapped in after the check) and a link in place
  of a session directory or mount are refused by the system call. Paths are
  absolute; `glob` and `grep` report absolute paths for a mount (workspace
  results stay relative). `write` and `edit` anywhere else stay confined to
  the workspace. `CoreOptions.FileAccess` is asked about mount paths too:
  `FileAccessRequest.Mount` names the directory (`uploads`, `skills`,
  `outputs`; empty for the workspace) and `Path` is relative to it. The turn's
  system prompt names the three directories. The permission of `read`, `glob`
  and `grep` is unchanged (default `allow`; `ToolPolicy` still caps it). A
  session id that is no single safe directory name gets no mounts. Without the
  option nothing changes. The conformance suite (T1–T11) is unaffected: the
  platform's tool gateway reaches the hands' files, and a brain on the
  platform's route sees the same files through its own machine's mounts.
- **Behavior change, Go `PlatformToolRoute` (and so `ACPAgent` with remote
  hands): a lost answer is fetched again, not given up.** A tool call whose
  request reached the gateway and whose answer was lost (the brain's network
  dropped, a 5xx) or that the gateway reports `in_progress` is sent again with
  the same idempotency key, backing off from 1 s to 15 s, until the saved reply
  comes back (`Replayed`, the call ran once; ADR-0029 §4.3) or for at most
  10 minutes (the default `brain_offline_timeout`), through moments the gateway
  cannot be reached. Before: `unknown` / `transport_error` at once, so a brain
  whose network dropped for a few seconds during a long command lost its
  result. A refusal, a result, a call whose request never left and a canceled
  turn are answered as before, without a retry.
- **Go: `CoreOptions.FileAccess`, the host's check before a file tool.** It
  runs before every `read`, `write`, `edit`, `glob` and `grep` of a `tool.call`
  and of a `LocalToolRoute` (so also `ACPAgent`'s), with a `FileAccessRequest`
  (`SessionID`, `AgentSessionID`, `Tool`, `ToolCallID`, `Operation` =
  `FileOperationRead`/`FileOperationWrite`, workspace-relative `Path`; `edit`
  asks read then write) and refuses by returning an error: an `*RPCError`
  (`NewReasonError`) gives its `data.reason` as the code, any other error
  `permission_denied`. Nothing is read or written then; a `LocalToolRoute` call
  is `not_forwarded` with the code as `Code` and recorded like a result (the
  same call id gets the same answer), a `tool.call` fails with
  `<code>: <message>`. Hosts use it for read-only sessions, protected paths
  and revoked or stopped turns. Without the option nothing changes.
- **Go: `ACPAgentOptions.ToolPolicy`, the host's ceiling on tool permissions.**
  A map of tool name to `allow`, `ask` or `deny`; the permission of a tool in
  a turn is the stricter of it and what the permission mode and the platform's
  `tool_policy` give (`deny` over `ask` over `allow`), so they can only
  tighten it. A host that has not wired the checks for a tool sets `deny`
  (fail closed). `NewACPAgent` rejects other values. Without it nothing
  changes.
- **Go (security): the file tools stay inside the session workspace.**
  `read`, `write`, `edit`, `glob` and `grep` (`tool.call` and `LocalToolRoute`,
  so also `ACPAgent`) checked the path only lexically, so a symbolic link in
  the workspace pointing out of it could be read or written, and a directory
  swapped for a link between the check and the use was followed. They now go
  through an `os.Root` opened on the workspace (Go 1.24+; go.mod says 1.25):
  `..`, absolute paths outside it and links leading out of it are refused by
  the system call, whatever the timing. Links that stay inside the workspace
  keep working; `glob` and `grep` do not cross a link out of it. `grep` of a
  path that does not exist is now an error instead of an empty answer, and
  `edit` with `replace_all` of a `LocalToolRoute` is refused under
  `CoreOptions.RunAs` like the other file tools. The session's own output
  files under `ToolOutputDir` are still readable with `read`.
- **Go: host tools of a local DSH brain (`ACPAgent`, bma-dsh-acp >= 0.2.0).**
  `ACPAgent` declares the tools this machine adds to the six in `initialize`
  `_meta.bma.hostTools`; bma-dsh-acp registers them, asks for them by their
  permission and calls them like the six (`_bma/tools/call`). The executor's
  fail-closed checks (agent catalog, session catalog, model proxy tool list,
  tool policy) now take the six plus the host tools the agent accepted; an
  older bma-dsh-acp that reports none keeps exactly the six.
  - `computer_observe` / `computer_action` when `CoreOptions.ComputerUse` is
    set (Cua Driver backend): default `ask`, so every call is a platform
    approval (any client of the session) unless the turn's `tool_policy` says
    otherwise; they run in `Core` through `LocalToolRoute`, and the screenshot
    of `computer_observe` goes back to the agent with the text
    (`RouteResult.Images`, new field; the ledger keeps the text only).
  - `ask_user_question` with the new `ACPAgentOptions.AskUserQuestion`
    (Claude Code `AskUserQuestion` input: 1-4 questions with 2-4 options):
    a custom tool call of the session (`agent.custom_tool_use`, event id
    derived from session, turn and call so a restarted executor asks under the
    same id), answered by any client with `user.custom_tool_result`; the
    answer is the tool result and the same turn continues. A canceled turn
    gives the call up with a failed `agent.tool_result`. The capability then
    declares `custom_tools`. Default allow: asking is not an operation and an
    answer grants no permission.
  - `ACPInteractionEvent.Kind` (`permission` or `question`); examples/local-dsh
    logs it and takes `-cua-driver <abs path>` (with `-cua-serve` it starts `cua-driver serve --embedded` on a private socket for its own lifetime, or `-cua-socket` names one a host started) and `-ask-user-question`.
- **Go: `CoreOptions.ToolOutputDir`, output files of local bash outside the
  user's folders.** The bash of a `LocalToolRoute` (so `ACPAgent`'s) wrote its
  output file to `.bma-bash/` in the working directory, from the executor,
  past a sandbox `CoreOptions.Launch` sets up: into folders the user marked
  read-only, and leaving `.bma-bash/` behind. With the option set the files go
  to `ToolOutputDir/<short hash of the session>/` (0700, chowned to `RunAs`),
  the answer names that path, the session's `read` tool may read its own
  output files there, and `CloseSession` removes the directory. `tool.call`
  bash writes no file. Without the option nothing changes.
- **Go: `CoreOptions.Launch`, the Launch hook for bash tools.** It takes the
  same `LaunchFunc` as `ProcessOptions.Launch` and runs once per bash tool
  call before its command starts: a `tool.call` bash and the bash of a
  `LocalToolRoute`, so `ACPAgent`'s own tools too. Before, those commands
  started with `sh -lc` and skipped the host's admission check and sandbox
  that `process.*` commands get; pass the same function to both options to
  close that gap. The hook may change dir, argv and env, or refuse, as for a
  process. `LaunchRequest` gains `Tool` (`"bash"`; `""` for `process.start`)
  and `ToolCallID`; `ProcessID` is empty for a tool, and a `LocalToolRoute`
  has no `Metadata` or `Client` (`AgentSessionID` is its session). A refusal
  starts nothing: a `tool.call` fails with `<reason>: <message>`; a
  `LocalToolRoute` call is `not_forwarded` with the reason as `Code`
  (`spawn_failed` for a plain error) and is recorded like a result, so the
  same call id gets the same answer, as behind the platform gateway. File
  tools do not call the hook. Without the option nothing changes.

- **Contract snapshot synced to beeos-managed-agents f872a540b (contract
  1.4.0):** `FsCapability.skills_per_session` (Go `SkillsPerSession`, TS/Python
  generated types): an executor that mounts each session's skills view at the
  path of its `fs.mount` sets it, and the harness then mounts skills at
  `<root>/<agent_session_id>/skills` instead of the fixed `/mnt/skills`. The
  SDK itself does not mount views, so it never sets it; field and doc changes
  only. `FsMountParams.service_url` no longer documents the old `/v1/fs/<op>`
  alias (executors already use the given prefix as is).
- **Go: `LocalToolRoute`, the local counterpart of `PlatformToolRoute`.**
  `NewLocalToolRoute(LocalToolRouteOptions{Core, StateDir, SessionID, TurnID,
  Workspace, PermissionMode, ToolPolicy, Context, OnLog})` is a `ToolRoute`
  that runs the six tools on this machine, in a `Core`, behind the executor's
  own gate (the one `ACPAgent` has had since the local tool re-check):
  `stale_turn` for a call after its turn ended or from an older turn,
  `permission_denied` for `deny`, and for `ask` the user's `allow` for this very
  call (`RecordApproval(callID, request, answer)` after
  `AgentTurn.RequestInteraction`; none is `approval_required`, another tool,
  input or approval id `approval_invalid`). A call id runs at most once, also
  across executor restarts (turn state under `StateDir`; a started call whose
  result was lost answers `outcome_unknown`). `Complete()` lets a bash command
  left in the background outlive the turn; `CloseSession()` ends the session.
  `ACPAgent` now runs its local turns through this same route: the gate, the
  ledger and the `bash` background logic are one implementation, not a copy
  (file names changed accordingly: `agent_acp_tools.go`/`agent_acp_bash.go` are
  `toolroute_local*.go`). No behavior change for `ACPAgent`; the turn state
  ledger is now kept per `Core` (one in-memory copy per file) instead of per
  `ACPAgent`, and `Core.Close` also ends bash commands left in the background.
  New exported function `ApprovalID(sessionID, turnID, callID)` (what
  `AgentTurn.ApprovalID` returns) for code that has no `AgentTurn`.
- **Go: the tool route conformance suite is a public package for tests,
  `github.com/beeos-ai/bma-executor-sdk/conformance` (cases T1–T11).**
  `RunToolRouteConformance(t, factory)` runs the cases against the route a
  `Factory` builds (a `Rig`: the route and the levers - approval, restart,
  newer epoch, cancel, offline hands), so a third-party brain or hands can hold
  its own route to the same cases the SDK holds `LocalToolRoute` and
  `PlatformToolRoute` to. `PlatformFactory(hands)` builds the platform route
  against `conformance/gatewaystub`, a standard-library-only contract double of
  the platform's tool gateway, with hands of your choosing (`CoreHands`,
  `DefaultHands`). `examples/third-party-brain` and `examples/third-party-hand`
  run the suite in their tests; the SDK runs it against both of its routes.
  The packages import package `testing`: production code must not import them
  (the new `arch_test.go` fails if any non-test file of the module does, or if
  a conformance package imports an `internal/` package) and they are not built
  on Windows. Test-only; nothing changes for programs that do not import them.
- **Go `ACPAgent`, Claude Code profile: prewarm.** `NewACPAgent` starts the
  agent process as before and now also opens one throwaway session in the
  background (scratch directory `StateDir/prewarm`, closed unused, never
  prompted, so no model credit is spent), which takes the cold start of Claude
  Code off the first real session. It never delays or fails registration; a
  failure is logged (`agent prewarm failed`, LogWarn) and returned by the new
  `ACPAgent.WaitPrewarm(ctx)`. `ACPAgentOptions.DisablePrewarm` turns it off.
  Measured with the pinned claude-agent-acp on one machine: `turn.start` is
  answered in ~1 ms (before: the whole session/new, 0.5 s to 4.6 s); the first
  content event of the first turn comes ~0.2-0.26 s after `turn.start` (before:
  0.57-4.64 s; without the prewarm, 0.35-0.7 s). The DSH profile has no
  prewarm (its process is resident and its session/new is cheap).
- **Behavior change, Go `ACPAgent`: `turn.start` is answered at once.** As the
  contract says ("answers as soon as the turn is accepted"), `OpenTurn` only
  validates (harness, permission mode, cwd, session capacity: still
  `turn.start` errors) and the agent's session is opened first thing in
  `RunTurn`. A failed open (agent process unavailable, a conversation to
  resume that does not exist, the agent's refusal, a failed mode gate) is no
  longer a `turn.start` error but ends the turn with `session.error` and
  `session.status_idle` failed, typed with the contract's `AgentErrorCode`:
  `agent_unavailable`, `agent_auth_required` (ACP -32000),
  `agent_protocol_error` (-32602 / -32601, a tool catalog violation) or
  `agent_error`. `turn.cancel` or the deadline during the open ends the turn
  canceled immediately; the open still finishes and leaves its session for the
  next turn. New `AgentError{Code, Message}`: a `RunTurn` error of that type
  picks the `session.error` type (any other error stays `agent_error`).
  `TurnStartResult.executor_session_ref` of the first turn of a Claude Code
  session is empty (Claude Code names its session only after `session/new`,
  and the id cannot be chosen); from the second turn on it is the real id.
- **Go: the brain-side tool API is public (ADR-0029 S3):** `ToolRoute` (one
  method, `Call(ctx, RouteCall) *RouteResult`), `RouteCall` (`ID`, `ToolUseID`,
  `Name`, `Input`, `ApprovalID`), `RouteResult` with the `RouteOutcome*`
  constants and `RouteBackground`, `PlatformToolRoute` with
  `NewPlatformToolRoute`, and on `AgentTurn`: `Tools()` (the platform route of
  a turn that carries `tools_mcp_*`, a refusing route for a half credential,
  nil when the hands are this machine) and `ApprovalID(callID)` (the
  deterministic `appr_` interaction id). A third-party brain needs only the SDK
  and the contract; two runnable skeletons with tests:
  `examples/third-party-brain` and `examples/third-party-hand`. Previously unexported
  (`acpToolResult`, `toolBackground`, `platformToolRoute`): no earlier release
  exposed them.
- **Behavior change, Go `ACPAgent` local `bash` (ADR-0029 T6):** `timeout` is
  now how long the call waits, not how long the command may live, as on the
  platform's tool gateway. A command that outlives the wait (at most 55 s, or
  `timeout` when shorter; default `timeout` 120 s, at most 600 s) is no longer
  killed: the call answers `running in the background (pid N), output in
  <file>` (the file is under `.bma-bash/` in the working directory) and the
  command keeps running until it exits, 1 h, a canceled or timed-out turn, the
  end of the session or `ACPAgent.Close`; a turn that completes does not stop
  it. `on_timeout: "kill"` keeps the old behavior of stopping it at the end of
  the wait. Output of a command that finishes within the wait is unchanged
  (stdout and stderr now share one stream, in write order). `Core`'s own bash
  (the `tool.call` path of a hand) is unchanged. The tool route conformance
  suite no longer exempts the local route from T6.
- **Go: platform tool route wired into `ACPAgent` (contract 1.4.0, ADR-0029
  S3):** a turn whose `turn.start` metadata carries `tools_mcp_url` and
  `tools_mcp_token` sends every tool call to the platform's tool gateway (the
  hands are on another machine) and never runs one here; any other turn runs
  its tools here as before. `ACPAgentOptions.PlatformTools` declares
  `platform_credentials: [brain_tools]`. The token is kept in memory only and
  replaced with the new `Client.RefreshToolsToken` / `AgentTurn.RefreshToolsToken`
  (`tools_token.refresh`) before it expires; a failed refresh is logged and
  retried with backoff (5 s to 1 min). 401/403 from the gateway is
  `not_forwarded` / `stale_turn`. `AgentTurn.EnvironmentInfo()` returns the
  hands machine's description; for a remote-hands turn `config.cwd` is not
  checked against this machine's roots and the agent works in a scratch
  workspace.
- **Go: `Options.Labels` and `Options.RemoteBrain`:** report
  `ExecutorInfo.labels` (checked against the contract's limits) and
  `Capabilities.remote_brain` (off unless set; the platform cannot enable it).
- **Go: Claude Code profile of `ACPAgent`
  (`ACPAgentOptions.Profile: ACPProfileClaudeCode`):** hosts the official
  claude-agent-acp (pinned release, unmodified) with the node owner's own
  credentials only; Claude Code's tools are replaced by the six platform
  tools served as an MCP server on loopback. `session/set_mode default` after
  `session/new` with an asserted default mode, a checked tool catalog (known
  placeholder tools of the pinned release are listed explicitly), foreign
  tools rejected, no `harness_model`, no `turn_resume`. `examples/local-dsh`
  gains `-profile`, `-labels`, `-remote-brain`, `-platform-tools`.

## 1.3.0

- **Go tool route seam (ADR-0029 S1, internal, no API or protocol change):**
  `ACPAgent` now sends every local tool call through an unexported `toolRoute`
  (`localToolRoute`: the executor's re-check, the turn ledger and `Core`, same
  behavior as before). `platformToolRoute` is a second implementation that
  calls the platform's execute-only tool gateway (MCP Streamable HTTP, ADR-0005
  `_meta` keys, three-state outcome, idempotency key, in-memory credential); it
  is not wired into any configuration. A conformance suite (T1–T11) runs the
  same cases against both routes. Known gap: the local `Core` kills a bash
  command at its timeout instead of leaving it running with `pid` and
  `output_file`.

- **Go `ACPAgent` re-checks every local tool call itself (ADR-0005 gateway
  semantics, security fix):** a brain that calls `_bma/tools/call` without
  `session/request_permission` no longer gets the tool run. Before a tool runs
  the executor checks that the call belongs to the session's running turn
  (`stale_turn` otherwise), applies the turn's effective policy (mode defaults
  plus `turn.start` `metadata.tool_policy`; an unlisted tool is `ask`): `deny`
  is refused (`permission_denied`); `ask` needs the platform's `allow` for this
  call (`interaction.response` for the deterministic `appr_` id, same tool and
  input; `approval_required` / `approval_invalid` otherwise); `allow` runs. The
  answer to `_bma/tools/call` now carries `outcome` (`not_forwarded` /
  `executed` / `unknown`) and `errorCode` next to `text` / `isError`; a refused
  call is `isError`, so the brain reports `tool_call_update` failed and the
  platform sees `agent.tool_result` `is_error` with the text `"<code>: ..."`.
  `metadata.tool_policy` values other than `allow|ask|deny` now fail the turn.
- **Go `ACPAgent` in a sandbox (BMA S6):** `ACPAgentOptions.PlatformModel`
  declares `platform_credentials: [harness_model]` and makes `Upstream`
  optional (a turn without the platform credential then fails with
  `session.error`, never goes elsewhere); the platform's `model_token` is
  refreshed with `model_token.refresh` before a forwarded request when at most
  10 minutes of `model_token_expires_at` are left (a failure keeps the current
  token and backs off 5 s to 1 min); the agent process runs as
  `CoreOptions.RunAs` (HOME/USER of the workload, `StateDir` owned by it).
  New `AgentTurn.RefreshModelToken`; the reference `Harness` answers
  `model_token.refresh` when its `AgentPlatform` implements `AgentModelTokens`.
- **Go `Client.RefreshModelToken(ctx, sessionID, turnID)`:** calls the contract's
  `model_token.refresh` and returns the turn's fresh `model_token`,
  `model_base_url` and `expires_at`; one attempt, the caller owns backoff.
- **Contract 1.3.0 (additive, `make contract-sdk` from BMA feat/executor-agent-harnesses):**
  `AgentCapability.harnesses[]` (every hosted agent; the single `harness` is
  deprecated) and `AgentTurnConfig.harness` (the agent a turn runs on).
- **Go `ACPAgent`:** an `AgentHandler` that hosts a local brain over the Agent
  Client Protocol (bma-dsh-acp, ADR-0027): one agent process for all sessions,
  token deltas and durable messages, `agent.tool_use` / `agent.tool_result`,
  permission requests as platform interactions with the deterministic
  `appr_` id (sha256 of session, turn and call), tools run in `Core` in the turn's working directory, a loopback
  model proxy (placeholder key, running-turn and tool-catalog gate), cancel
  with a kill after `CancelGrace`, `max_tokens` as `output_limit_reached`,
  `session/load` from `executor_session_ref`. Example: `examples/local-dsh`.
- **Go `ACPAgent` for a supervising app:** `ACPAgentOptions.OnInteraction` tells
  the app when an approval is asked of the platform and when it ends (answered
  anywhere, expired, withdrawn), with the tool input, under the same `appr_` id;
  `examples/local-dsh` writes these as JSON lines (registered, interaction
  requested/ended) and takes `-stdin-lifeline` (exit when stdin closes, so the
  app's exit or crash stops the executor).
- **Go `ACPAgent` declares `turn_resume`:** after an executor restart the
  platform starts the in-flight turn again (same `turn_id`, `executor_session_ref`);
  ACPAgent loads the conversation (`session/load`) and the agent continues the
  recorded input (same `inputId`). A per-session ledger under
  `StateDir/executor-turns` makes the restart safe: a tool whose result is
  recorded is not run again (the recorded result is returned), one that was
  started without a result has an unknown outcome and is answered with an error
  instead of running again, an approval the platform already answered is not
  asked again and a pending one is asked again under the same `appr_` id, events
  the platform already acknowledged (a reported `agent.tool_result`, a finished
  input) are not emitted again. Tests kill the executor before the tool ran,
  during a pending approval and after the tool ran, then restart it.
- **Contract sync + agent.custom_tool_result (Go/TS/Python):** `make contract-sdk` is synced to
  beeos-managed-agents main (lock `source_commit` is a clean commit). New: capability
  `agent.custom_tools`, event `agent.custom_tool_use`, request `agent.custom_tool_result`.
  Executor side: `AgentTurn.RequestCustomTool` (Go) / `requestCustomTool` (TS) /
  `request_custom_tool` (Python) emits the event and waits for the result; a result for an
  unknown, answered, timed-out or canceled call answers `accepted=false`. Harness side:
  `Executor.RespondCustomToolResult` / `respondCustomToolResult` / `respond_custom_tool_result`;
  `agent.custom_tool_use` is accepted as an agent event. Additive.
- **Note:** main's contract does not carry the `AgentErrorCode` stop code table yet
  (beeos-managed-agents#643 is unmerged), so the generated `AgentErrorCode` constants added by #25
  are absent after this sync; nothing in the SDK uses them. Run `make contract-sdk` again after
  #643 merges to restore them.

Windows executor gaps (additive; no contract change, no change to the minimum
supported runtimes).

- **Go, Windows (G1):** bash tools and processes inherit the variables Windows
  programs need (`SystemRoot`, `windir`, `ComSpec`, `PATHEXT`, `TEMP`/`TMP`,
  `USERPROFILE`, `APPDATA`, `LOCALAPPDATA`, `ProgramFiles*`, ...) in addition
  to `PATH`/`HOME`/`USER`/`LANG`/`TMPDIR`. `DenyEnv` still applies, a request's
  env overrides an inherited name case-insensitively, and stdio MCP servers
  keep the narrower `mcpBaseEnv`.
- **Go, Windows (G2):** a `cmd.exe /c <command>` (the bash tool and a
  process.start argv of `cmd.exe /d /s /c <command>`) is started with the
  command line verbatim (`SysProcAttr.CmdLine`, with `/s`), so quotes and `$`
  in a PowerShell `-Command` survive.
- **Go, Windows (G4):** every bash tool, process and stdio MCP server runs in
  its own Job Object (`KILL_ON_JOB_CLOSE`; created suspended, assigned, then
  resumed). Cancellation, a timeout, `process.terminate` and the end of the
  session end the whole process tree, including children a process left
  behind after it exited.
- **Go, Windows (G5):** `process.interrupt` sends a console `CTRL_BREAK` to the
  command's process group (the executor creates a hidden console when it has
  none); `process.terminate` asks the same way and kills the tree after
  `grace_ms`. Exits are reported as `exit_signal` `SIGINT`/`SIGTERM`/`SIGKILL`.
- **Go, Windows (G3):** `process.start` `io_mode` `pty` runs on a ConPTY
  pseudo console (Windows 10 1809+; `process.pty` is advertised only where it
  exists), inside the process's Job Object. `process.write` is the terminal's
  input, `process.interrupt` writes `^C`, output is one merged stream that
  ends with EOF when the process does.
- **Go, Windows (G6):** session files work on Windows: a changed mounted file
  replaces its read-only (0444 = read-only attribute) predecessor, stale
  read-only mounts are removed, outputs are collected as before. New
  `NewFileTransferer()` (`ProcessOptions.FileTransfer`) serves `process.start`
  `file_transfer` on a machine-scoped executor like bmad does (upload and
  download via `/api/v1/daemon/processes/{id}/file`, atomic replace that keeps
  the destination's permissions, `~` expands to the home directory).
  `ProcessContext.Client` (additive) is the connection a process came
  through.
- **Go (G7):** an absolute cwd equal to `CoreOptions.WorkRoot` (a machine's
  configured cwd such as `C:\bma\work`) now means the session's workspace
  instead of being refused with `cwd must be under the executor work root`;
  other directories stay confined. Paths compare as real paths, so symlinks,
  8.3 names and drive-letter case do not matter on Windows.
- **Go (G8):** optional computer use. `CoreOptions.ComputerUse`
  (`ComputerUseBackend`) serves `computer_observe` / `computer_action` and
  advertises `computer_use`; without a backend the capability is off and the
  tools are refused as `capability_unavailable`. `NewCuaDriver` is the backend
  on Cua Driver (MIT driver only; the AGPL perception extension and the FSL
  space daemon are not used; telemetry is forced off): screenshots, the
  window list and a window's accessibility tree (UIA on Windows) for
  `computer_observe`, and click / type / key / scroll / drag for
  `computer_action`, delivered to a named window in the background or to the
  focused app on the desktop scope. It runs `cua-driver call` against the
  daemon of the interactive session, so the executor itself may run in
  session 0. A missing driver or daemon makes `NewCuaDriver` fail with
  `ErrComputerUseUnavailable` (the capability stays off); a driver that fails
  later is a failed tool result. Inputs follow Anthropic's computer-use tool
  (`coordinate`, `start_coordinate`, `text`, `scroll_direction`,
  `scroll_amount`) plus `click_count`, `button`, `pid`, `window_id`. Go only;
  there is still no public `computer_*` tool slot in any language.
- **Windows package:** `examples/windows-hand` is the machine executor for a
  Windows machine (cmd.exe tool, processes, ConPTY, session files, file
  transfers, optional Cua Driver). `packaging/windows` builds
  `bma-windows-hand-<sha>-windows-amd64.zip` (`build.sh`, `install.ps1`
  registers logon tasks, `uninstall.ps1`, checksums); CI keeps it as the
  `bma-windows-hand` artifact and installs it on a runner. See
  [docs/executor/windows.md](docs/executor/windows.md).
- **CI:** the Go suite runs on `windows-latest`.

## 1.2.0

Additive; no breaking change ([MIGRATION](MIGRATION.md#120)). Contract 1.2.0
(`make contract-sdk`, BMA #527).

- **All languages:** new `machine_id` option — Go `Options.MachineID`,
  TypeScript `machineId`, Python `machine_id` — defaulting to `BMA_MACHINE_ID`
  (`MachineIDEnv` / `MACHINE_ID_ENV`) when no environment id is set. Go's
  `EnvironmentID` and `MachineID` are alternatives; setting both is an error.
- **Token exchange and renewal** use the executor's own resource:
  `POST /v1/machines/{machine_id}/token` and
  `POST /v1/environments/{environment_id}/token`. A machine token without a
  machine id keeps the legacy `POST /api/v1/executors/token` alias, which the
  server serves until contract 2.0. The channel URL is the token response's
  `ws_url` (`/v1/machines/{machine_id}/channel`,
  `/v1/environments/{environment_id}/channel`), so there is no client change
  for it. Renewal (`executor.token.refresh`) repeats the same exchange.
- **Go:** `UploadArtifact` posts to
  `/v1/environments/{environment_id}/artifacts` and refuses a machine-scoped
  client.
- **Contract:** `Capabilities.fs` (`FsCapability{fuse, views}`),
  `AgentCapability.platform_credentials`, and the `fs.mount` / `fs.unmount`
  methods (`service_url` is the complete prefix
  `<origin>/v1/machines/{machine_id}/fs`; append `/<op>` only).
- Not changed: the `/api/v1/daemon/*` session-context routes and the
  `daemon` symbol names (a later release).

### Toolchain (no API change)

- **Development only:** TypeScript 5.9.3 → 7.0.2 (native compiler, major upgrade of the build tool); the published API is unchanged, emitted `.d.ts` may differ in formatting.

Toolchain and dependency upgrade; no API change and no change to the minimum
supported runtimes (Go 1.25, Node.js 20, Python 3.10).

- **Go:** `golang.org/x/sys` v0.10.0 → v0.47.0, the newest release that still
  builds with Go 1.25. `go-winio` stays at v0.6.2: v0.6.3 and later need
  Go 1.26.
- **CI:** matrix of the oldest supported runtimes (Go 1.25, Node 20,
  Python 3.10), Go 1.26 / Node 24 / Python 3.13, and Go 1.27 / Node 26 /
  Python 3.14; the release job publishes npm with Node 26. GitHub Actions are
  pinned by commit SHA at their latest stable release.
- **Development only:** `@types/node` 22 → 26, pyright 1.1.407 → 1.1.414,
  pytest >= 9, pytest-asyncio >= 1.4.

## 1.1.0

Additive; no breaking change ([MIGRATION](MIGRATION.md#110)). Guide:
[docs/executor/session-context.md](docs/executor/session-context.md).

- **TypeScript / Python examples:** the `session-context` examples now accept
  `session.assign` and report `session.ready`, answer `process.list`, and honor
  `stderr: "merge"`; without these a machine-scoped executor never went online,
  was refused after registering, or failed `process.start` with `-32012`
  against the platform (found in the staging run).
- **Contract:** `Capabilities.session_files` (`SessionFilesCapability{root}`,
  `make contract-sdk`): an executor-declared session files root; the
  harness derives `<root>/<session_id>/{uploads,outputs}`.
- **All languages:** session context over the machine token —
  Go `Client.SessionContext(ctx, processID)` / `SessionContextByID`,
  TypeScript `sessionContext` / `sessionContextById`, Python
  `session_context` / `session_context_by_id` (cached per session;
  not-found and machine-token-required errors). Recommended refusal reasons
  with the same names in every language (Go `Reason*`, TypeScript and Python
  `ErrorReason`) and constructors for a JSON-RPC error with `data.reason`
  (Go `NewReasonError`, TypeScript `RpcError.withReason`, Python
  `RPCError.with_reason`); `MetadataAgentSessionID` /
  `MetadataAgentSessionId` / `METADATA_AGENT_SESSION_ID`.
- **Go:** `ProcessOptions.Launch` — a per-process start hook that may set
  the directory, wrap argv (sandbox-exec, bwrap), change the environment or
  refuse with a reason; `SessionFileTransferer` gives file transfers the
  session; `ProcessOptions.SessionFiles` / `NewSessionFiles` — the
  per-session session files reference implementation (bmad's `os.Root` and
  no-follow guards, concurrent sessions) that advertises
  `session_files.root`. Example `examples/sandboxed-folder`.
- **Go:** `Launch` also runs for a package install (`process.start`
  `package_install`): `LaunchRequest.PackageInstall` is set and `Argv` /
  `Cwd` / `Env` are the installer's fixed command, which the hook may wrap,
  re-environ, move or refuse with a `data.reason`, so an executor cannot be
  bypassed through `install_packages`. An empty `LaunchSpec` keeps the
  installer's command; without `Launch` nothing changes. TypeScript and
  Python see `package_install` in their own `process.start` handler
  (examples `typescript/examples/session-context`,
  `python/examples/session_context.py`).
- **Examples (Go `sandboxed-folder`, TypeScript `session-context`, Python
  `session_context.py`):** a process without `agent_session_id` is refused with
  `session_rejected` (no fallback to a default folder) and a package install
  with `local_confirmation_denied`. A platform-initiated process (`initiator:
  "platform"`, no `agent_session_id`, for example the machine desktop agent)
  is refused too unless `-platform-dir` / `EXAMPLE_PLATFORM_DIR` is set, in
  which case it runs in that directory, never in a session folder.
- **Contract:** snapshot refreshed from BMA #470: `process.start` metadata says
  who started the process (`agent_session_id` + `tool_call_id` for agent
  tools, `initiator: "platform"` for the platform's own, human terminals are
  `terminal.attach`); `session_files.root` must be clean. Relative
  `write_file` / `edit_file` paths reach only executors that declared
  `session_files`.
- **Docs:** [session-context](docs/executor/session-context.md) states that
  the session `metadata` is the first read's (cached; a mid-session change
  is not guaranteed to reach the executor and must not be used to move a
  session or change its owner, as a Claude Managed Agents worker reads
  metadata once when it claims work) and which processes carry
  `agent_session_id` (every agent tool process; a platform-initiated process
  carries `initiator: "platform"` instead, and a person's console terminal is
  `terminal.attach`, not `process.start`).
- **Go:** the module needs Go 1.25 (`os.Root.MkdirAll` / `Rename`).
- TypeScript and Python have no process runtime and get no Launch hook: the
  executor's `process.start` handler is the equivalent (example
  `typescript/examples/session-context`).
- Platform dependencies (beeos-managed-agents #411): the session context
  routes (F1), `session_files` handling (F2) and `data.reason` propagation
  (F3). Without them the calls answer 404 and the declaration is ignored.

## 1.0.5

### Fixed

- **Python:** `wait_ready(timeout)` raised `asyncio.TimeoutError`, which is not
  the builtin `TimeoutError` before Python 3.11; it now raises `TimeoutError`
  on every supported version. This is the only change from 1.0.4.


## 1.0.4

The `v1.0.4` tag exists (Go module) but npm and PyPI were never published at 1.0.4: the release CI
failed on Python 3.10 (see 1.0.5). Use 1.0.5 in every language.

### Fixed

- **All languages:** a machine-scoped executor that advertises neither the
  `process` nor the `agent` capability is refused by the platform: it answers
  `executor.register`, then closes with `4002` "runtime registration
  refused". 1.0.3 reconnected forever on that and reported `ready` between
  the register answer and the close. After 3 registrations in a row refused
  right after `executor.register` (close `4002` "runtime registration
  refused" before the connection stayed registered for one heartbeat
  interval, or an `executor.register` error `capability_unavailable` /
  `invalid_params`) the client now ends with a configuration error: Go `Done`
  closes with `Err()` wrapping `ErrRegistrationRefused`, TypeScript
  `waitClosed()` rejects with `RegistrationRefusedError`, Python
  `wait_closed()` raises `RegistrationRefusedError`. Other `4002` closes
  (`daemon runtime ended`) and every other close still reconnect, and a
  refusal of a connection that had been stable does not count.

### Added

- **All languages:** `WaitReady(ctx)` / `waitReady(timeoutMs?)` /
  `wait_ready(timeout=None)` return once the executor is registered and the
  registration stayed open for one heartbeat interval, or with the error of a
  client that ended. `State()` still turns `ready` when `executor.register`
  returns; use the wait to tell a usable executor from a registration that
  is about to be refused.

### Documentation

- READMEs and `docs/executor`: a machine-scoped executor must declare
  `process` (or `agent`); minimal examples for Go, TypeScript and Python.

## 1.0.3

### Fixed

- **All languages:** `MaxReconnectAttempts` / `max_reconnect_attempts` /
  `maxReconnectAttempts` = N allows exactly N reconnects. When a connection
  was lost while `executor.register` was still in flight, the registration
  that returned afterwards reset the reconnect counter and so erased the
  attempt the loss had already counted (N+1 attempts in practice, #10). Go
  now resets the budget only when the connection that registered is still
  the current one.
- **TypeScript:** the token request is bounded by `requestTimeoutMs` (default
  30s, `AbortSignal.timeout`), as Go and Python bound it by their request
  timeout. `fetch` has no timeout of its own, so a token endpoint that
  accepted the connection and never answered stalled the reconnect forever.
- **Python:** a call whose channel ends while the request is still being
  written (for example the harness closing with 4002) no longer leaves a
  failed Future that nobody retrieves; asyncio logged "Future exception was
  never retrieved" for it.

## 1.0.2

### Fixed

- **All languages:** an executor no longer gives up reconnecting during an
  outage. 1.0.1 stopped after 10 failed reconnects (about 2 minutes of `503`
  from a restarting deployment); Go then closed `Done` with
  `ErrReconnectExhausted`, while Python and TypeScript only set the state to
  `closed` with no completion signal, so the process kept running offline.
  By default the client now reconnects until stopped, backing off from 1s
  doubling to 60s with jitter (gRPC connection backoff; GitHub Actions runner
  and Buildkite agent also retry until reconnected). `MaxReconnectAttempts` /
  `max_reconnect_attempts` / `maxReconnectAttempts` = 0 (the new default) or
  negative means unlimited; a positive value still bounds the attempts.
- **All languages:** a heartbeat with no answer within the request timeout
  closes the connection and reconnects, as gRPC keepalive closes a transport
  whose ping times out. 1.0.1 only logged the failure, so after a network cut
  the Go and TypeScript clients stayed `ready` on a dead (half-open)
  connection until the kernel gave up on TCP (about 15 minutes); Python
  relied on the `websockets` keepalive ping alone.
- **Go:** each reconnect attempt drops the HTTP client's idle connections
  and bounds the token request by `RequestTimeout` (as Python does). After a
  network cut the pooled HTTP/2 connection was dead; with
  `http.DefaultClient` (no timeout) the reconnect hung on it, and a timeout
  alone left it pooled, so every later attempt failed although the network
  was back.
- **All languages:** a `401` or `403` from the token endpoint on reconnect
  (revoked or invalid environment key or machine token) is not retried; the
  client ends with `ErrCredentialRejected` (Go) / `CredentialRejectedError`
  (Python, TypeScript).
- **Python, TypeScript:** `wait_closed()` / `waitClosed()` report the end of
  the client, as Go `Done`/`Err`: they return after `stop()` or
  `executor.close` and raise / reject with `ChannelClosed` /
  `ChannelClosedError` (4003, 4004), the credential error, or
  `ReconnectExhaustedError` (wrapping the last failure, as Go's
  `ErrReconnectExhausted` now does), so an executor can exit and be
  restarted by its supervisor instead of hanging.

## 1.0.1

### Fixed

- **All languages:** a machine-scoped executor (machine daemon token, empty
  environment id) exchanges its token at bma-api
  `{BaseURL}/api/v1/executors/token` (protocol reference §2.1). 1.0.0 posted
  it to the managed-agents `/v1/executors/token`, which answers a machine
  token `404`, so the machine path could not connect without a custom
  `TokenSource`. An environment key keeps `/v1/executors/token`.

## 1.0.0

- **Breaking (ADR 0012 §4.3), all languages:** protocol methods are typed by
  the contract: TypeScript `onRequest` / `call` / `notify` and harness `call`
  use `MethodParamsMap` / `MethodResultMap`; Python `on_request` / `call` /
  `notify` take descriptors from `bma_executor_sdk.methods`; Go
  `Requests.<M>.Handle`, `Calls.<M>.Call`, `Notifications.<M>.Notify`
  (generated by `tools/gen_methods.py`) replace `Client.OnRequest` /
  `OnNotification` / `Call` / `Notify`. `onNotification` / `on_notification`
  are removed (no harness-to-executor notification is left to handle).
- **Breaking, all languages:** an explicit `enabled: false` for `shell` /
  `files` wins over registered handlers; a handler registered after start
  sends `executor.capabilities.update` (as MCP `registerTool` sends
  `tools/list_changed`); a `tool.call` for an unregistered tool is refused
  with `-32012` before the ack (as Go Core); input missing a required member
  fails before the handler; bash output is truncated like Core
  (`BashResult.truncated` added); the `computer_*` slots are hidden and
  `computer_use` is off until the contract defines their input.
- `AgentCapability.turn_resume` from the BMA contract (`make contract-sdk`).
- All languages: the base URL is the deployment origin, the same value as
  `BMA_BASE_URL` in bma-sdk 1.0 (like `ANTHROPIC_BASE_URL`); a trailing
  `/api/v1` is dropped instead of producing `/api/v1/v1/executors/token`.

### Known limitations and roadmap

- Go harness: `Executor.Call(ctx, method string, params, out any)` stays the
  low-level, string-named call for harness-to-executor requests in 1.0
  (TypeScript and Python harness calls are typed). Typed Go harness wrappers
  will be added in 1.1 alongside it, without removing `Executor.Call`.

- **Breaking (ADR 0012), TypeScript:** typed tool handlers
  `client.tools.<name>.handle((input: <Tool>Input, ctx) => output)` replace
  `handleTool` / `onToolCall`; outputs are a string, content blocks,
  `{ content, isError, artifacts }`, or for bash `{ stdout, stderr, exitCode }`
  rendered as Go Core does; `ToolError` reports `is_error: true`. The `shell`,
  `files` and `computer_use` capabilities follow the registered handlers.
  Harness: `session.tools.<name>.call(input, options)` and
  `callTool(tool, input, { toolCallId, deadlineMs, permission, signal })`
  (fixes the `callTool` params type, which no longer compiled against the
  per-tool `ToolCallParams` union). Upgrade guide: [MIGRATION.md](MIGRATION.md).
- **Breaking (ADR 0012), Python:** `@client.tools.<name>.handler` with the
  contract's `<Tool>Input` TypedDicts replaces `on_tool_call`; handlers return
  `str`, content blocks, `ToolResult` or (bash) `BashResult`; `ToolError`
  reports `is_error`. Harness: `session.tools.<name>.call(input, ...)` and
  `call_tool(tool, input, ...)` replace `call_tool(params)`.
- **Breaking (ADR 0012), Go:** `Client.Tools.<Name>.Handle(func(ctx, <Name>Input, ToolContext) (ToolOutput, error))`
  replaces `OnToolCall` / `ToolCallHandler`; `BashResult.Output()` renders like
  `Core`, `NewToolError` reports `is_error`; capabilities follow the handlers.
  `Core.Attach` registers each tool it implements. Harness:
  `session.Tools.<Name>.Call(ctx, input, CallToolOptions{...})`.
- Conformance peers block on the bash command `block` instead of a tool named
  `block`, which is not a protocol tool name.
- TypeScript: `@types/ws` is now a runtime dependency (was a dev dependency).
  The published declarations import `ws` types (`webSocketConn(ws: WebSocket)`),
  so consumers type-checking with `strict` (`noImplicitAny`) failed with TS7016
  unless they installed `@types/ws` themselves.
- Docs: the BMA platform side of the agent capability is in preview
  (`PUT …/agents/{agentID}/executor-binding`, text input only); the READMEs
  require an explicit base URL while the hosted service is in early access.

## bma-executor-sdk v0.4.9

Repository migration; the Go import path changed. The code is identical to
bma-executor-sdk 0.4.8.

- The SDK moved from `beeos-ai/bma-sdks` (archived) to
  [`beeos-ai/bma-executor-sdk`](https://github.com/beeos-ai/bma-executor-sdk),
  with its git history.
- **Go import path:** `github.com/beeos-ai/bma-sdks/executor` →
  `github.com/beeos-ai/bma-executor-sdk` (package `bmaexecutor`, now at the
  repository root). Update the import and run
  `go get github.com/beeos-ai/bma-executor-sdk@v0.4.9`. The old module is
  marked deprecated.
- npm `@beeos-ai/bma-executor-sdk` and PyPI `bma-executor-sdk` keep their
  names. TypeScript is in `typescript/`, Python in `python/`.
- One tag `v0.4.9` now releases all three languages (was `executor/v*`,
  `executor-ts/v*`, `executor-python/v*`).

## bma-executor-sdk v0.4.8

Released 2026-11-01 (UTC). GitHub Releases: [Go](https://github.com/beeos-ai/bma-sdks/releases/tag/executor%2Fv0.4.8) · [TypeScript](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-ts%2Fv0.4.8) · [Python](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-python%2Fv0.4.8).

Go tag `executor/v0.4.8`, npm `@beeos-ai/bma-executor-sdk@0.4.8`, PyPI
`bma-executor-sdk` 0.4.8 (tag `executor-python/v0.4.8`).

### Features

- Contract (additive): `process.start package_install {manager: apt|pip|npm,
  packages[]}` and `capabilities.process.package_install`. Generated types in
  Go, TypeScript and Python.
- Go `Core`: `ProcessOptions.PackageInstaller` serves it. The core validates
  the request (manager enum; 1-32 plain package names matching
  `^[A-Za-z0-9][A-Za-z0-9.+-]{0,127}$`, so no option, version, path, URL or
  shell syntax; excludes argv, io_mode, file_transfer and git_credentials) and
  runs the installer's fixed command as a process with stdin closed: output,
  read, timeout and terminate work as for any process. Only a command the
  installer marks `Privileged` keeps the executor's identity; everything else
  runs as `CoreOptions.RunAs`. Without an installer the field is answered
  with `capability_unavailable` (`process.package_install`).
- **stdio MCP `secret_env`.** The core advertises `capabilities.mcp.secret_env`
  and accepts `session.assign.mcp_servers[].transport.secret_env`: values the
  server resolved from `secret:` references. They are added to that server's
  process environment only (not argv, not bash tools or processes, not logs)
  and live in memory until the session ends. A `secret_env` name must not be
  denied, a loader variable or also set in `env`, and `secret_env` is stdio
  only; violations fail `session.assign` with `invalid_params` naming the
  variable, never its value. A `secret:` reference left in `env` is still
  refused.
- Windows named pipe (`npipe:////./pipe/<name>`) transport in Go, TypeScript
  and Python, tested on a Windows runner.

### Fixes (Go `Core`)

- A stdio MCP server's bare `command` (for example `npx`) is now resolved on
  the `PATH` the server is started with (`transport.env`, else the executor's
  base env), not the executor's own `PATH`, which `exec.LookPath` used. A
  relative path with a separator is refused; an absolute path is unchanged.

## bma-executor-sdk v0.4.7

Released 2026-11-01 (UTC). GitHub Releases: [Go](https://github.com/beeos-ai/bma-sdks/releases/tag/executor%2Fv0.4.7) · [TypeScript](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-ts%2Fv0.4.7) · [Python](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-python%2Fv0.4.7).

Go tag `executor/v0.4.7`, npm `@beeos-ai/bma-executor-sdk@0.4.7`, PyPI
`bma-executor-sdk` 0.4.7 (tag `executor-python/v0.4.7`).

### Fixes (Go `Core`)

- The stdio MCP supervisor no longer gives up after 5 consecutive failures.
  It retries until the session ends, with exponential backoff from 200ms
  capped at 30s and jitter, and resets the backoff once a channel stays open
  for 1s. A channel the harness rejected for a while (for example a `404`
  from a replica during a rollout) now recovers within the session.
  `mcp_unavailable: <key>` is still reported once per outage after 5
  failures, and each failure is logged with its cause. TypeScript and Python
  have no MCP supervisor and are unchanged apart from the version.

## bma-executor-sdk v0.4.6

Released 2026-11-01 (UTC). GitHub Releases: [Go](https://github.com/beeos-ai/bma-sdks/releases/tag/executor%2Fv0.4.6) · [TypeScript](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-ts%2Fv0.4.6) · [Python](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-python%2Fv0.4.6).

Go tag `executor/v0.4.6`, npm `@beeos-ai/bma-executor-sdk@0.4.6`, PyPI
`bma-executor-sdk` 0.4.6 (tag `executor-python/v0.4.6`).

### Fixes (Go, TypeScript, Python clients)

- Only the contract's stop codes end the client: `4003` (unsupported
  protocol) and `4004` (replaced). `4002` (machine runtime refused or ended),
  `1008` and, in TypeScript, `4005` used to stop it too, so an executor
  exited when a restarting harness closed its connection with `4002`. They
  now reconnect with backoff like any other close.

## bma-executor-sdk v0.4.5

Released 2026-11-01 (UTC). GitHub Releases: [Go](https://github.com/beeos-ai/bma-sdks/releases/tag/executor%2Fv0.4.5) · [TypeScript](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-ts%2Fv0.4.5) · [Python](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-python%2Fv0.4.5).

Go tag `executor/v0.4.5`, npm `@beeos-ai/bma-executor-sdk@0.4.5`, PyPI
`bma-executor-sdk` 0.4.5 (tag `executor-python/v0.4.5`).

### Features (Go, TypeScript, Python clients)

- Contract: new executor → harness request `executor.token.refresh{token}` →
  `{expires_at}` (additive, `bma.executor.v1.1`).
- The client no longer drops its control connection every token lifetime. At
  70% of the token's `expires_in` it fetches a new token with its original
  credential and sends `executor.token.refresh`; the harness moves the
  connection's 4001 deadline. A harness without the method answers -32601 and
  the client keeps the previous behaviour (reconnect on 4001). Tokens without
  `expires_in` (static tokens) are never refreshed.
- Reconnect backoff cap is configurable: Go `Options.ReconnectMaxDelay`,
  TypeScript `reconnectMaxDelayMs`, Python `reconnect_max_delay` (default 30 s).

## bma-executor-sdk v0.4.4

Released 2026-11-01 (UTC). GitHub Releases: [Go](https://github.com/beeos-ai/bma-sdks/releases/tag/executor%2Fv0.4.4) · [TypeScript](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-ts%2Fv0.4.4) · [Python](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-python%2Fv0.4.4).

Go tag `executor/v0.4.4`, npm `@beeos-ai/bma-executor-sdk@0.4.4`, PyPI
`bma-executor-sdk` 0.4.4 (tag `executor-python/v0.4.4`).

### Features (Go `Core`)

- `CoreOptions.RunAs` (Unix): a privileged executor runs every bash tool,
  `process.start` child (pipe and PTY) and stdio MCP server as a separate
  workload uid/gid with its supplementary groups; bash and process `HOME`/`USER`
  and stdio MCP `USER`/`LOGNAME` are the workload's, and a session workspace the core creates is owned by it.
  In-process file tools (read/write/edit/glob/grep) are refused while `RunAs`
  is set, because they would run as the executor. bmad uses this so machine
  workloads cannot read the executor's credentials.

The TypeScript and Python packages start no processes; they are released at
0.4.4 to keep the family in lockstep.

## bma-executor-sdk v0.4.3

Released 2026-10-31 (UTC). GitHub Releases: [Go](https://github.com/beeos-ai/bma-sdks/releases/tag/executor%2Fv0.4.3) · [TypeScript](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-ts%2Fv0.4.3) · [Python](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-python%2Fv0.4.3).

Go tag `executor/v0.4.3`, npm `@beeos-ai/bma-executor-sdk@0.4.3`, PyPI
`bma-executor-sdk` 0.4.3 (tag `executor-python/v0.4.3`).

### Fixes (Go `Core`)

- **stdio MCP servers get the MCP SDKs' safe default environment.** 0.4.2
  started servers with `transport.env` only, so `npx`/`uvx`-style servers had
  no `PATH`. The server now inherits `PATH`, `SHELL`, `TERM`, `USER`,
  `LOGNAME` (the official MCP SDK `getDefaultEnvironment` list, `DenyEnv`
  filtered; the Windows list likewise) and `transport.env` overlays them.
  `HOME` stays the host's and is not inherited, nor is any `BMA_*` or other
  host variable; `secret:` refusal is unchanged.

The TypeScript and Python packages start no processes; they are released at
0.4.3 to keep the family in lockstep.

## bma-executor-sdk v0.4.2

Released 2026-10-31 (UTC). GitHub Releases: [Go](https://github.com/beeos-ai/bma-sdks/releases/tag/executor%2Fv0.4.2) · [TypeScript](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-ts%2Fv0.4.2) · [Python](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-python%2Fv0.4.2).

Go tag `executor/v0.4.2`, npm `@beeos-ai/bma-executor-sdk@0.4.2`, PyPI
`bma-executor-sdk` 0.4.2 (tag `executor-python/v0.4.2`).

### Security fixes (Go `Core`)

- **stdio MCP servers get only their configured env.** An
  environment-origin stdio MCP server now starts with exactly
  `transport.env` (protocol v1 §8.1); 0.4.0–0.4.1 passed the executor's whole
  environment minus `DenyEnv`, so host variables such as `HOME`, `BMA_HOME`
  or unrelated credentials reached the server. Bash tools, processes and
  terminals are unchanged (base env + `CoreOptions.Env` /
  `ProcessOptions.Env`, `DenyEnv` filtered).
- **`secret:` env references are refused.** `session.assign` fails with
  `-32602 invalid_params` naming the server and variable (never the value)
  when an environment-origin server's env holds a `secret:` reference, which
  the executor cannot resolve, instead of handing the literal reference to
  the server. A loader variable (`LD_PRELOAD`, …) or a `DenyEnv` name in that
  env is refused the same way, at assign time rather than on every restart.

The TypeScript and Python packages start no processes; they are released at
0.4.2 to keep the family in lockstep.

## bma-executor-sdk v0.4.1

Released 2026-10-31 (UTC). GitHub Releases: [Go](https://github.com/beeos-ai/bma-sdks/releases/tag/executor%2Fv0.4.1) · [TypeScript](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-ts%2Fv0.4.1) · [Python](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-python%2Fv0.4.1).

Go tag `executor/v0.4.1`, npm `@beeos-ai/bma-executor-sdk@0.4.1`, PyPI
`bma-executor-sdk` 0.4.1 (tag `executor-python/v0.4.1`).

### Fixes

- **Contract compatibility: unregistered capability methods answer
  `capability_unavailable`.** A harness → executor contract method behind a
  capability the executor did not register (`terminal.*`, `skill.install`,
  `workspace.backup`, the agent methods, …) now answers `-32012
  capability_unavailable` with `data.capability` set to the contract's
  `x-bma-capability` (for example `terminal.enabled`), as the contract
  requires and pre-SDK executors did. 0.4.0 answered `-32601
  method_not_found`. Methods outside the contract still answer
  `method_not_found`. Go, TypeScript and Python executors behave the same.

## v0.4.0

| Family | Released | Tags | GitHub Releases |
| --- | --- | --- | --- |
| bma-executor-sdk 0.4.0 | 2026-10-31 (UTC) | `executor/v0.4.0`, `executor-ts/v0.4.0`, `executor-python/v0.4.0` | [Go](https://github.com/beeos-ai/bma-sdks/releases/tag/executor%2Fv0.4.0) · [TypeScript](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-ts%2Fv0.4.0) · [Python](https://github.com/beeos-ai/bma-sdks/releases/tag/executor-python%2Fv0.4.0) |
| bma-sdk 0.4.0 | 2026-10-31 (UTC) | `go/v0.4.0`, `ts/v0.4.0`, `python/v0.4.0` | [Go](https://github.com/beeos-ai/bma-sdks/releases/tag/go%2Fv0.4.0) · [TypeScript](https://github.com/beeos-ai/bma-sdks/releases/tag/ts%2Fv0.4.0) · [Python](https://github.com/beeos-ai/bma-sdks/releases/tag/python%2Fv0.4.0) |

bma-executor-sdk 0.4.0 was released first (Go tag `executor/v0.4.0`, npm
`@beeos-ai/bma-executor-sdk@0.4.0`, PyPI `bma-executor-sdk` via
`executor-python/v0.4.0`). bma-sdk 0.4.0 (`go/v0.4.0`, `ts/v0.4.0`,
`python/v0.4.0`) follows with the REST snapshot regenerated from BMA main
(beeos-ai/beeos-managed-agents@ceee7dcf).

Two SDK families now ship from this repository, generated from the same BMA
contract and versioned independently:

| Family | Go | npm | PyPI |
| --- | --- | --- | --- |
| bma-sdk (REST + façade extensions) | `github.com/beeos-ai/bma-sdks/go` (tag `go/v0.4.0`) | `@beeos-ai/bma-sdk@0.4.0` (tag `ts/v0.4.0`) | `bma-sdk` 0.4.0 (tag `python/v0.4.0`) |
| bma-executor-sdk (executor protocol) | `github.com/beeos-ai/bma-sdks/executor` (tag `executor/v0.4.0`) | `@beeos-ai/bma-executor-sdk@0.4.0` (tag `executor-ts/v0.4.0`) | `bma-executor-sdk` 0.4.0 (tag `executor-python/v0.4.0`) |

Executor contract: `bma.executor.v1.1` (contract 1.1.0), snapshot and types
generated by BMA `make contract-sdk`; `contracts/bma/executor/lock.json`
records the BMA commit (beeos-ai/beeos-managed-agents@69c05b65, #278).

### Breaking changes

- **Package split.** Executor code moved out of bma-sdk:
  - Go: `github.com/beeos-ai/bma-sdks/go/executor` → `github.com/beeos-ai/bma-sdks/executor`
    (its own module; `go get github.com/beeos-ai/bma-sdks/executor@v0.4.0`).
  - TypeScript: `@beeos-ai/bma-sdk/executor` → `@beeos-ai/bma-executor-sdk`;
    `@beeos-ai/bma-sdk` no longer depends on `ws`.
  - Python: `bma_sdk.executor` / `bma-sdk[executor]` → `bma_executor_sdk` /
    `bma-executor-sdk`.
- **Go generated types use value fields.** Optional scalars, strings and
  structs are values with `omitempty` instead of pointers
  (e.g. `ContentBlock.Text string`, `JSONRPCErrorData.Retryable bool`);
  drop `&x` / `*x` at call sites.
- **Go error codes are `Code*` untyped constants** (`CodeInvalidParams`,
  `CodeExecutorBusy`, `CodeConflict`, …) on `RPCError.Code int`; the
  `JSONRPCErrorCode*` names are gone.
- **Go protocol constant `ProtocolV11`** (`"bma.executor.v1.1"`) replaces
  `ProtocolVersionV11`. Go clients negotiate v1.1 by default
  (`Options.Protocol`); a harness still accepts v1.
- **Go `ToolCallParams.Input` is `json.RawMessage`.** Decode the built-in
  shape with `params.DecodeInput()`; build it with
  `NewToolInput(ToolInput{...})`.
- **Go capabilities type is `Capabilities`** (was `ExecutorCapabilities`),
  including `Agent`, `Process`, `Terminal`, `Skills`, `Workspace`.
- **TypeScript JSON-RPC error codes use semantic names**
  (`JsonRpcErrorCode.ExecutorBusy`, `.CapabilityUnavailable`, …) generated
  from the contract's `x-bma-enum-names`; numeric `Value32009`-style names are
  gone. Python `JsonRpcErrorCode` uses the same names.
- `session.event_delta.index` is required on the wire (an index of 0 was
  previously dropped).

### New

- **Harness end** in Go, TypeScript and Python: accept executors, assign
  sessions, call/cancel tools, MCP channels (`Harness`).
- **Agent capability** (`bma.executor.v1.1`, capability `agent`): executor
  `ServeAgent`/`serve_agent` with turns, inputs, cancel, durable ordered
  session events with resend after reconnect, transient deltas,
  interactions; harness-side `AgentPlatform`. Machine-scoped executors
  (machine token via `TokenSource`, no environment id).
- **Go execution `Core`** (bmad runs on it): bash, file tools
  (read/write/edit/glob/grep), stdio MCP supervisor, cleanup, multi-harness
  isolation, registrable capabilities (`process.*` with PTY / file transfer /
  Git credential hooks, `skill.install`, custom). `DenyEnv` keeps
  executor-private variables (e.g. machine tokens) out of bash, processes,
  MCP servers and terminals.
- **Local transports**: WebSocket over a Unix domain socket (`unix://`) or
  Windows named pipe (`npipe://`, TypeScript), executor-listens local socket,
  in-process pipe; MCP channels on every transport.
- Cross-language conformance and interop suites (Go ↔ TypeScript,
  Go ↔ Python, TypeScript ↔ Python over `ws://` and `unix://`).

### Behavior notes for bmad / BMA

- `tool.cancel` results follow the SDK shape.
- `BMA_HOME` stays visible to bash and `process.*` (skills paths depend on
  it); `BMA_MACHINE_TOKEN` and other internal `BMA_*` variables are hidden
  from bash, processes, stdio MCP and PTY terminals.
