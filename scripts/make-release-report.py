#!/usr/bin/env python3
"""Generate the self-contained v1.0.0 release report (HTML).

Pulls live facts from the repo (git log, test inventory, pack list, file
stats) and renders a single dark-theme HTML file — the same evidence-graph
ethos the engine sells: every claim in the report points at a test, a
number, or a file.

Usage: python scripts/make-release-report.py > release-report.html
"""
import html
import json
import re
import subprocess
import sys
from datetime import date
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent


def sh(*args: str) -> str:
    out = subprocess.run(args, cwd=ROOT, capture_output=True, text=True, shell=True)
    return out.stdout.strip()


def test_inventory() -> dict:
    """Count test functions per package directory."""
    inv = {}
    for go in ROOT.rglob("*_test.go"):
        rel = go.parent.relative_to(ROOT).as_posix()
        n = len(re.findall(r"^func (Test|Benchmark|TestContract)", go.read_text(encoding="utf-8", errors="ignore"), re.M))
        inv[rel] = inv.get(rel, 0) + n
    return inv


def main() -> None:
    log = sh("git", "log --oneline -25")
    tags = sh("git tag --list")
    total_tests = sum(test_inventory().values())
    packs = sorted(p.name for p in (ROOT / "examples").glob("*") if p.is_dir() and (p.name != "surveys"))
    go_files = len(list(ROOT.rglob("*.go")))
    go_lines = sum(1 for f in ROOT.rglob("*.go") for _ in f.open(encoding="utf-8", errors="ignore"))
    ts_files = len(list((ROOT / "webui").rglob("*.ts"))) + len(list((ROOT / "webui").rglob("*.tsx")))
    commits = len(sh("git log --oneline").splitlines())

    claims = [
        ("O(1) planner context in breadth",
         "The SQLite graph + CAS frontier schedules work; the planner reads bounded windows + digests.",
         "TestSoakHundredIntents — 100 intents, 26 wakes, 4 workers, 25.5 s; planner wake 3549 B → 4908 B with a CI bound that fails on O(N) growth",
         ["engine/loop/soak_test.go", "engine/graphtools/digest.go", "engine/graphtools/overview.go"]),
        ("Verification-gated termination",
         "Goals cannot close without a prover verdict (command / test-parser / judge); budget and round aborts are distinct, journaled terminals.",
         "TestProveGoalAutoProveFailStaysOpen, TestBudgetExhaustedSettlesGracefully, TestBudgetExhaustedStillProvesGoal",
         ["engine/graphtools/tools.go", "engine/loop/budget_test.go"]),
        ("Process-death survivability",
         "Interrupted campaigns auto-resume on boot; in-flight intents are re-claimed and resume their transcripts; retries ride the same session.",
         "TestRestartMidCampaign (kill at intent #40/100 → all 100 complete, exactly-once), TestBootRecoversInterruptedCampaign, TestWorkerRetrySucceedsOnSecondAttempt",
         ["internal/manager/boot_test.go", "engine/loop/retry_test.go", "internal/manager/resume.go"]),
        ("Evidence-graph deliverables + gated packs",
         "Findings anchor to facts with file:line evidence; verdict facts dedup; packs are versioned bundles with an acceptance gate.",
         "TestValidateDevPack, TestValidateRepoAuditPack, TestVerdictFactDedupSameVerdictDifferentGoals, examples/repo-audit L0/L1 PASS",
         ["engine/graphtools", "pack/validate_test.go", "examples/repo-audit"]),
    ]

    rows = "".join(
        f"""<div class="claim"><div class="claim-h">{html.escape(name)}</div>
        <div class="claim-b">{html.escape(mech)}</div>
        <div class="claim-t">Pinned by: <code>{html.escape(tests)}</code></div>
        <div class="claim-f">{ ' · '.join(f'<code>{html.escape(f)}</code>' for f in files) }</div></div>"""
        for name, mech, tests, files in claims
    )

    log_rows = "".join(f"<tr><td>{html.escape(c[:9])}</td><td>{html.escape(c[10:])}</td></tr>"
                       for c in log.splitlines())

    # Live validation runs (measured on the release date; proxy did not
    # report input tokens — marked in the ledger, never guessed).
    campaigns = [
        ("repo-audit flagship campaign",
         "6 parallel audit dimensions + assembly over a deliberately-flawed fixture repo",
         "done / goal met (deterministic prover: 31 findings' file:line citations validated against disk)",
         "7 intents, 11 planner rounds, 4 workers, 180 tool calls, 124.6k output tokens, zero blocked/exhausted"),
        ("self-audit: the engine auditing its own engine/loop",
         "repo-audit pack pointed at 10k+ lines of concurrent Go — planner loop, worker pool, steering hooks",
         "goal met in 1h06m (124 facts, 44 findings: 5 high / 14 medium / 16 low / 9 info); the HIGH nil-map race was fixed and pinned before tagging",
         "640.7k output tokens; three panic-containment + wake-conservatism regression tests landed from its findings"),
        ("docs microsite campaign (pre-release stress)",
         "5 parallel page builds + verification sweep + human chat steer mid-run (dark-theme restyle)",
         "goal met after resume; all 5 pages restyled",
         "515k output tokens over both runs — the measured floor that shaped docs/positioning.md"),
    ]
    camp_rows = "".join(
        f"""<div class="claim"><div class="claim-h">{html.escape(n)}</div>
        <div class="claim-b">{html.escape(shape)}</div>
        <div class="claim-t">Outcome: {html.escape(out)}</div>
        <div class="claim-f">{html.escape(nums)}</div></div>"""
        for n, shape, out, nums in campaigns
    )
    pack_rows = "".join(f'<span class="chip">{html.escape(p)}</span>' for p in packs)
    inv_rows = "".join(
        f"<tr><td>{html.escape(k)}</td><td>{v}</td></tr>"
        for k, v in sorted(test_inventory().items(), key=lambda kv: -kv[1])[:12]
    )

    page = f"""<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>ARTEX-anything v1.0.0 — release report</title>
<style>
:root{{--bg:#0e1117;--panel:#161b26;--panel2:#1b2231;--fg:#e6edf3;--mut:#8b949e;--acc:#58a6ff;--ok:#3fb950;--b:#21293b}}
*{{box-sizing:border-box}} body{{background:var(--bg);color:var(--fg);font:15px/1.6 -apple-system,Segoe UI,Roboto,sans-serif;margin:0;padding:2.5rem}}
.wrap{{max-width:980px;margin:0 auto}}
h1{{font-size:1.9rem;margin:0 0 .2rem}} h1 span{{color:var(--acc)}}
.sub{{color:var(--mut);margin-bottom:2rem}}
h2{{font-size:1.15rem;border-bottom:1px solid var(--b);padding-bottom:.4rem;margin-top:2.4rem}}
.grid{{display:grid;grid-template-columns:repeat(auto-fit,minmax(160px,1fr));gap:.8rem;margin:1.2rem 0}}
.stat{{background:var(--panel);border:1px solid var(--b);border-radius:8px;padding:.9rem 1rem}}
.stat b{{display:block;font-size:1.5rem;color:var(--acc)}}
.stat span{{color:var(--mut);font-size:.8rem}}
.claim{{background:var(--panel);border:1px solid var(--b);border-left:3px solid var(--ok);border-radius:8px;padding:1rem 1.2rem;margin:.9rem 0}}
.claim-h{{font-weight:600;font-size:1.05rem}} .claim-b{{color:var(--fg);opacity:.9;margin:.3rem 0}}
.claim-t{{font-size:.82rem;color:var(--ok)}} .claim-f{{font-size:.75rem;color:var(--mut);margin-top:.35rem}}
code{{background:var(--panel2);border-radius:4px;padding:.08rem .35rem;font-size:.85em;color:#c9d8ea}}
table{{width:100%;border-collapse:collapse;font-size:.85rem}}
td,th{{border-bottom:1px solid var(--b);padding:.4rem .6rem;text-align:left;vertical-align:top}}
th{{color:var(--mut);font-weight:500}}
.chip{{display:inline-block;background:var(--panel2);border:1px solid var(--b);border-radius:999px;padding:.15rem .7rem;margin:.2rem .25rem;font-size:.82rem}}
.note{{background:var(--panel);border-left:3px solid var(--acc);border-radius:6px;padding:.8rem 1rem;color:var(--mut);font-size:.9rem;margin:1rem 0}}
.foot{{color:var(--mut);font-size:.8rem;margin-top:3rem;border-top:1px solid var(--b);padding-top:1rem}}
</style></head><body><div class="wrap">
<h1>ARTEX-anything <span>v1.0.0</span></h1>
<div class="sub">Campaign orchestration for work above the single-agent ceiling · release report · {date.today().isoformat()}</div>

<div class="grid">
<div class="stat"><b>{total_tests}</b><span>test functions</span></div>
<div class="stat"><b>{commits}</b><span>commits on main</span></div>
<div class="stat"><b>{go_files:,}</b><span>Go files ({go_lines:,} lines)</span></div>
<div class="stat"><b>{ts_files}</b><span>webui TS/TSX files</span></div>
<div class="stat"><b>{len(packs)}</b><span>example packs</span></div>
</div>

<h2>The four structural claims — each pinned by tests</h2>
{rows}
<div class="note">Honest limits, stated in the docs and true in the code: goals without
<code>autoProve</code> close on the planner's assertion (a tested, deliberate path); some LLM
proxies never report input tokens — the ledger marks those rows <code>input_tokens_reported:false</code>
rather than inventing numbers; findings anchor to intents/entities and are not dedup'd (facts,
verdicts and entities are).</div>

<h2>What shipped in the v1.0 cycle</h2>
<div class="claim-b">
Worker supervision (steer_work / kill_work / pause-resume, per-intent transcript sessions) ·
multi-channel chat (main / planner / per-worker channels, settled-task auto-resume, standalone
conversations, side questions) · cost governance (honest metering, role-level model routing,
task token budgets with prove-or-wrap-up degradation) · campaign survivability (provider-failure
retry with terminal classification, boot auto-resume, mid-campaign restart exactly-once) ·
cold-graph digesting · effort-scaled dispatch doctrine · user-level MCP registry · bilingual UI ·
positioning + fit-guide docs · repo-audit example campaign pack.
</div>

<h2>Example packs</h2>
<div>{pack_rows}</div>

<h2>Live validation campaigns (release date, real LLM traffic)</h2>
{camp_rows}

<h2>Test inventory (top packages)</h2>
<table><tr><th>package</th><th>test functions</th></tr>{inv_rows}</table>

<h2>Recent commits</h2>
<table>{log_rows}</table>

<div class="foot">Tags: {html.escape(tags or "(none — tag v1.0.0 at release)")} · License AGPL-3.0 ·
ARTEX heritage: clean-room ports recorded in PROVENANCE_GO.md, UI adapted under webui/PROVENANCE.md ·
Generated by scripts/make-release-report.py</div>
</div></body></html>"""
    # Explicit UTF-8 + BOM: stdout-redirect on Windows defaults to the
    # legacy codepage and silently mangles the emoji/arrows the report
    # carries; a BOM makes every Windows viewer honor the encoding too.
    out = sys.argv[1] if len(sys.argv) > 1 else "release-report.html"
    with open(out, "w", encoding="utf-8-sig", newline="\n") as f:
        f.write(page)
    print(f"wrote {out} ({len(page):,} chars)")


if __name__ == "__main__":
    main()
