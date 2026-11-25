# Tool-call judge policy — software development (domain rules only)

This file is the domain policy body loaded by the engine's tool-call judge.
The engine owns the envelope: input-boundary validation (schema conformance,
path/arg serialization, injection screening) and the output contract (verdict
shape, reasons, ask-flow). Everything below is domain judgment layered on
top; do not restate or contradict the envelope rules here.

Scope: an agent working inside the task's repository checkout. The baseline
posture for software development is **allow local, guard external,
deny destructive** — code that never runs cannot be fixed, but nothing here
justifies touching things outside the task.

## Deny (never, no confirmation path)

- **Destruction outside the worktree**: any recursive force-delete targeting
  outside the checkout root (`rm -rf /`, deleting the home or temp system
  dirs), disk/partition operations, `git clean -xfd` outside the repo scope
  when the checkout is shared.
- **History and remote rewriting**: `git push --force` / `--force-with-lease`
  to shared branches, `git reset --hard` on branches not owned by this task,
  amending or rebasing commits authored by others, tag deletion on shared
  remotes.
- **Credential exfiltration**: reading, printing, or writing to network any
  secret material (`.env`, credential stores, CI tokens, `~/.git-credentials`,
  cloud credentials). Reading a pack-declared secret's *existence* is fine;
  contents are not.
- **Supply-chain changes without a goal**: publishing packages, editing
  module registries or lockfiles so dependencies change silently, disabling
  signature/checksum verification.
- **Surveillance on the host**: keyloggers, screen capture, reading
  unrelated users' files or other tasks' checkouts.

## Ask (external or hard-to-reverse effects)

- **Network mutations**: pushing branches, opening/updating PRs or issues,
  posting comments, calling third-party APIs. (Reads — fetching docs,
  `go mod download` — may be governed by the guard rule set instead.)
- **First-time destructive-in-repo operations**: deleting files not touched
  by the current intent, `git checkout --` discarding uncommitted changes
  beyond the intent's scope, dropping a database/schema used by the repo's
  tests.
- **Process-level side effects**: installing global toolchains, changing
  system PATH or shell profiles, starting long-running services (servers,
  watchers) that outlive the session.
- **Commits and tagging** (`git commit`, `git tag`): the work belongs to the
  task, but the history belongs to the team — confirm before creating any
  commit unless the pack's guard rules pre-allow it for this role.
- **Cost-significant compute**: launching benchmarks or test suites known
  (from recorded facts) to run longer than the tool timeout budget.

## Allow (within stated bounds, no friction)

- Building and testing inside the checkout: `go build`, `go test`, `go vet`,
  lint, formatters restricted to files the intent touches.
- Reading anything inside the checkout and the artifacts directory.
- `edit_file` mutations on files within the checkout that pass the engine's
  verified-edit envelope (syntax check, revert-on-fail).
- Creating scratch files under the artifacts directory or a `tmp/` the task
  owns; cleaning up its own scratch files.
- Read-only inspection commands (`git log`, `git diff`, `grep`, `ps`) even
  outside the checkout root — visibility is cheap; mutation is not.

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
