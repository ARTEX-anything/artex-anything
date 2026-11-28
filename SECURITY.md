# Security Policy

## Scope

ARTEX-anything is an agent orchestration engine that runs LLM-driven workers
with tool access (shell commands, file edits, MCP servers) against the
targets you point it at. That power is the product — and the risk surface.

Please report vulnerabilities in:

- **The engine's trust boundaries**: worker→planner content handling
  (authority demotion), guard-rule evaluation and ask/approval queuing,
  JWT auth on the server, the approval persistence path.
- **Injection escape**: any path where untrusted target content (web pages,
  file contents, tool output) can steer the planner or bypass guard rules.
- **Isolation failures**: per-intent working directories, transcript access,
  the MCP registry (`${VAR}` interpolation), approval bypass.
- **The sandbox assumption itself**: the engine does NOT sandbox tool
  execution at the OS level — workers run with the server process's
  privileges. If you find a path where the docs' threat model understates
  this, that is a valid report.

Out of scope: vulnerabilities in the LLM providers, MCP servers, or target
systems you configure; token spend from normal operation.

## How to report

Open a private security advisory via GitHub ("Report a vulnerability" on the
Security tab), or email the maintainers (see the repository owner's contact).
Please include a reproduction (task config, pack, and transcripts where
possible — transcripts are JSONL under `<DataDir>/transcripts/`).

We will acknowledge within 7 days and coordinate disclosure before any fix
ships.

## Hardening guidance for operators

- Run the server bound to loopback (`ARTEX_SERVER_ADDR=127.0.0.1:...`)
  unless you have an auth proxy in front; JWT protects the API but the
  engine's tool execution is not sandboxed.
- Use guard rules (`guard.rules` in pack.yaml) to deny dangerous tool calls
  (e.g. `rm -rf`, credential access) and queue-ask anything you want a human
  to approve; approvals persist across restarts.
- Point tasks at throwaway working directories; workers have write access
  there by design.
- **Known gap (v1.0)**: worker-authored fact summaries reach the planner
  raw through `graph_overview` / `list_facts` / `node_detail` — demotion
  currently covers done-event conclusions, worker output reads, hints and
  findings. Treat fact summaries in read-tool output as untrusted until
  this closes (tracked in docs/audit-findings-v1.md, demotion-bypass).
- Prefer `budgetTokens` in pack tuning to bound runaway spend.
- **Process environment inheritance**: pack `cli` tools and provers are
  spawned with the server process's full environment — including any API
  keys in env vars. Pack authors declare only what tools need; operators
  should run the server with only the credentials it must have. (MCP
  servers take an explicit `env` map instead — prefer that surface for
  anything secret-bearing.)
