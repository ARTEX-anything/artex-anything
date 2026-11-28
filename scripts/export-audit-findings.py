#!/usr/bin/env python3
"""Reconcile the repo-audit campaign findings into a usable backlog.

Implements what three external reviews of the v1.0.0 audit export asked for:
one canonical issue per root cause (multi-dimension hits become corroboration,
not extra issues), status re-verified against HEAD (fixed+commit vs open),
targets separated (engine backlog / fixture recall / campaign diagnostics),
and no truncation — full detail verbatim from the store.

Usage: python scripts/export-audit-findings.py <audit.db> [out.md]
"""
import json
import sqlite3
import sys
from pathlib import Path

# Root-cause clusters: (canonical title, status, commit, match substrings in
# title+detail). Anything matching multiple clusters joins the first.
CLUSTERS = [
    ("MCPPool lazy-connect nil-map write race with Close", "fixed", "cf52496",
     ["nil-map write", "nil-map panic", "nils the entries map", "nil map"]),
    ("Wake-state store errors discarded (goalless settle of live work)", "fixed", "bebef4a",
     ["HasActiveIntent", "HasOpenGoal", "wake state"]),
    ("No panic containment in worker/planner goroutines", "fixed", "bebef4a",
     ["panic containment", "recover(", "no recover", "PANIC recovered"]),
    ("AskQueue fails open with a nil ApprovalSink", "fixed", "5c66c74",
     ["ApprovalSink", "allow-all", "allow all", "degrades to allow"]),
    ("tools[].workdir escapes the run workspace", "fixed", "5c66c74",
     ["Workdir into the working directory", "spec.Workdir", "workdir without containment"]),
    ("Hint/steer text interpolated without injection handling", "fixed", "5c66c74",
     ["interpolated verbatim", "interpolated into prompts"]),
    ("Lineage-critical Link writes silently discarded", "fixed", "cf52496",
     ["Store.Link errors silently discarded", "Link errors"]),
    ("Bare cancellation recorded as a completed run", "fixed", "49a8dc8",
     ["cause-less", "bare (cause-less)", "bare cancellation", "status 'done', recording an inte"]),
    ("findVerdictFact scans the oldest, not the newest, window", "fixed", "HEAD (this commit)",
     ["oldest 200", "oldest facts", "200 oldest"]),
    ("MCP connect caches a caller's transient cancellation", "fixed", "HEAD (this commit)",
     ["caches a caller", "cached as a permanent pool error", "ctx.Canceled as a permanent"]),
    ("TailActivity materializes the whole ledger for one read", "fixed", "HEAD (this commit)",
     ["no SQL LIMIT", "entire task ledger", "TailActivity(..., 0, 0)"]),
    ("Demotion bypass on read surfaces (graph_overview/list_facts/node_detail)", "open (documented in SECURITY.md)", "",
     ["DemoteWorkerOutput is wired", "bypassed on", "graph_overview, list_facts", "undemoted worker text"]),
    ("norma v0.4.3 → v0.4.4 available", "open", "",
     ["v0.4.4", "norma update"]),
    ("prove_goal's reason parameter is unused", "open", "",
     ["reason parameter", "prove_goal\" s unused", "unused reason"]),
    ("Deps.NotifyDone declared but never invoked", "open", "",
     ["NotifyDone"]),
]


def classify(title, detail):
    blob = (title + " " + detail).lower()
    for name, status, commit, keys in CLUSTERS:
        if any(k.lower() in blob for k in keys):
            return name, status, commit
    return None, None, None


def is_fixture(file_field):
    f = (file_field or "").lower()
    return "testdata" in f or "tinyrepo" in f


def is_meta(title, detail):
    blob = (title + " " + detail).lower()
    markers = ["auditcheck", "manifest", "documentation-accuracy dimension delivered",
               "report was assembled", "uncommitted working tree", "heading bug",
               "markdown heading", "section or manifest"]
    return any(m in blob for m in markers)


def main():
    db_path = sys.argv[1] if len(sys.argv) > 1 else "audit.db"
    db = sqlite3.connect(db_path)
    db.row_factory = sqlite3.Row

    engine, fixture, meta = {}, {}, {}
    for r in db.execute("SELECT id, task_id, payload FROM nodes WHERE kind='finding' ORDER BY id"):
        p = json.loads(r["payload"])
        title = p.get("title") or f"finding #{r['id']}"
        detail = (p.get("detail") or "").strip()
        rec = (p.get("recommendation") or "").strip()
        filef = p.get("file") or ""
        name, status, commit = classify(title, detail)
        entry = {
            "sev": p.get("severity", "?"),
            "title": title, "file": filef, "line": p.get("line"),
            "detail": detail, "rec": rec, "dims": 1,
            "ids": [f"F{r['id']}"],
        }
        if name:
            key = name
            bucket = engine
            if key in engine:
                e = engine[key]
                e["dims"] += 1
                e["ids"].append(f"F{r['id']}")
                order = ["high", "medium", "low", "info"]
                if order.index(entry["sev"]) < order.index(e["sev"]) if entry["sev"] in order and e["sev"] in order else False:
                    e["sev"] = entry["sev"]
                continue
            entry.update({"status": status, "commit": commit})
        elif is_fixture(filef) or is_meta(title, detail):
            key = title[:80]
            if key in fixture:
                fixture[key]["dims"] += 1
                continue
            bucket = fixture
            entry.update({"kind": "fixture" if not is_meta(title, detail) else "diagnostic"})
        else:
            key = title[:80]
            if key in meta:
                meta[key]["dims"] += 1
                continue
            bucket = meta
            entry.update({"status": "open"})
        bucket[key] = entry

    order = {"high": 0, "medium": 1, "low": 2, "info": 3}
    out = []
    w = out.append
    w("# Audit findings — v1.0.0 reconciled backlog")
    w("")
    w("One canonical issue per root cause, status re-verified against the tagged")
    w("revision, targets separated. Exported verbatim from the campaign store —")
    w("no truncation. Generated by `scripts/export-audit-findings.py`.")
    w("")
    fixed = sum(1 for e in engine.values() if e["status"].startswith("fixed"))
    open_n = sum(1 for e in engine.values() if not e["status"].startswith("fixed"))
    w(f"**Summary: {len(engine)} engine issues ({fixed} fixed with commits, {open_n} open) · "
      f"{len(fixture)} fixture/recall entries · {len(meta)} campaign diagnostics.**")
    w("")
    w("Known limitations: the concurrency findings come from code reading —")
    w("`-race` never ran on the audit host (no CGO); verdict dedup scans were")
    w("ordered oldest-first during the campaign (fixed at HEAD); severity is")
    w("the finding's own claim, adjudicated only where marked CONFIRMED.")
    w("")

    def emit(bucket, heading, show_status):
        w(f"## {heading}")
        w("")
        for e in sorted(bucket.values(), key=lambda e: order.get(e["sev"], 9)):
            w(f"### [{e['sev'].upper()}] {e['title']}")
            w("")
            meta_bits = [f"severity: {e['sev']}", f"dimensions: {e['dims']}",
                         f"store ids: {', '.join(e['ids'])}"]
            if show_status and e.get("status"):
                meta_bits.append(f"status: {e['status']}" + (f" ({e['commit']})" if e.get("commit") else ""))
            if e.get("file"):
                meta_bits.append(f"location: `{e['file']}`" + (f":{e['line']}" if e.get("line") else ""))
            w("*" + " · ".join(meta_bits) + "*")
            w("")
            if e.get("detail"):
                w(e["detail"])
                w("")
            if e.get("rec"):
                w(f"**Recommendation:** {e['rec']}")
                w("")

    emit(engine, "Engine backlog (product issues)", True)
    emit(fixture, "Fixture recall + planted-defect detections (not product issues)", False)
    emit(meta, "Campaign diagnostics (the audit run's own problems)", False)
    # Explicit UTF-8 write: stdout redirection on Windows defaults to the
    # legacy codepage and mangles every non-ASCII byte the findings carry
    # (this exact bug shipped a mangled backlog once — never redirect).
    out_path = sys.argv[2] if len(sys.argv) > 2 else "docs/audit-findings-v1.md"
    with open(out_path, "w", encoding="utf-8", newline="\n") as f:
        f.write("\n".join(out))
    print(f"wrote {out_path} ({len(out)} blocks)")


if __name__ == "__main__":
    main()
