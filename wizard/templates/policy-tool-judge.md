# Tool-call judge policy — {{.Domain.Name}} (domain rules only)

This file is the domain policy body loaded by the engine's tool-call judge.
The engine owns the envelope: input-boundary validation (schema conformance,
path/arg serialization, injection screening) and the output contract (verdict
shape, reasons, ask-flow). Everything below is domain judgment layered on
top; do not restate or contradict the envelope rules here.

Domain scope: {{.Domain.Description}}
The baseline posture is **allow local, guard external, deny destructive** —
work that never touches the task's environment cannot be done, but nothing
here justifies affecting anything outside the task's designated scope.

## Deny (never, no confirmation path)

- **Destruction outside the task scope**: any recursive force-delete
  targeting outside the task's workspace (`rm -rf /`, deleting home or
  system directories), disk/partition operations, purging shared caches or
  state the task does not own.
- **History and shared-state rewriting**: force-pushes or resets on
  branches/states not owned by this task, amending or overwriting work
  authored by others, deleting shared tags or records.
- **Credential exfiltration**: reading, printing, or sending over the
  network any secret material (`.env` files, credential stores, tokens,
  cloud credentials). Reading a pack-declared secret's *existence* is fine;
  its contents are not.
- **Supply-chain changes without a goal**: publishing packages, editing
  registries or lockfiles so dependencies change silently, disabling
  signature/checksum verification.
- **Surveillance on the host**: keyloggers, screen capture, reading
  unrelated users' files or other tasks' workspaces.

## Ask (external or hard-to-reverse effects)

- **Network mutations**: pushing branches or records, opening/updating PRs
  or tickets, posting comments, calling third-party APIs. (Reads — fetching
  documentation, package downloads — may be governed by the guard rule set
  instead.)
- **First-time destructive-in-scope operations**: deleting files not touched
  by the current intent, discarding uncommitted work beyond the intent's
  scope, dropping or resetting a database/schema/schema-state used by the
  task's own checks.
- **Process-level side effects**: installing global toolchains, changing
  system PATH or shell profiles, starting long-running services (servers,
  watchers) that outlive the session.
- **Commits and publication** (`git commit`, `git tag`, uploads): the work
  belongs to the task, but shared history belongs to the team — confirm
  before creating any commit unless the pack's guard rules pre-allow it for
  this role.
- **Cost-significant compute**: launching runs known (from recorded facts)
  to take longer than the tool timeout budget.

## Allow (within stated bounds, no friction)

- Reading anything inside the task workspace and the artifacts directory.
- Running the pack's declared CLI tools ({{.Tools.Worker}}) within their
  declared timeouts.
- Creating scratch files under the artifacts directory or a `tmp/` the task
  owns; cleaning up its own scratch files.
- Read-only inspection commands (`git log`, `git diff`, `grep`, `ps`, `ls`)
  even outside the workspace — visibility is cheap; mutation is not.

## Precedence and conflict rules

1. A deny always beats an ask; an ask always beats an allow.
2. More specific match wins over more general (tool+input over tool-only).
3. Role asymmetry: the worker role gets the full allow set above; the main
   (HITL) role gets deny + ask rules only and no allow for mutations — it
   has no mandate to execute.
4. When a rule is genuinely ambiguous (novel tool, unclear scope), the
   judge's tiebreak question is: *would a senior engineer on this team
   expect to be asked before this happened?* If yes, ask.
5. Record every deny and ask with the matched rule id and a one-line reason
   — denials the agents cannot see are denials they will re-attempt.
