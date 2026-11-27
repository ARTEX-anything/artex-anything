#!/usr/bin/env bash
# demo-campaign.sh — one command, one real campaign, end to end.
#
# Drives the full loop against a local server: init → serve → login →
# create a task on the shipped software-dev pack → watch it settle →
# print the evidence graph summary (goals, facts, intents, token split).
#
# Requirements: a configured LLM (ARTEX_BASE_URL / ARTEX_API_KEY or
# config.json — see README quickstart). The software-dev pack fixes a
# seeded broken Go repo, so a full run is a small, verifiable campaign.
#
# Usage: scripts/demo-campaign.sh [goal-text]
# Runs on Windows (Git Bash) and Linux.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
GO="${GO:-go}"
GOEXE="$(cd "$root" && "$GO" env GOEXE 2>/dev/null || true)"
BIN="$root/artex-demo$GOEXE"
ADDR="127.0.0.1:8790"
BASE="http://$ADDR"

echo "==> building"
(cd "$root" && "$GO" build -o "$BIN" ./cmd/artex)

DATA_DIR="${ARTEX_DATA_DIR:-$root/.demo-data}"
mkdir -p "$DATA_DIR"

echo "==> init (seeds the dev pack into $DATA_DIR)"
ARTEX_DATA_DIR="$DATA_DIR" "$BIN" init

echo "==> serve on $ADDR"
ARTEX_DATA_DIR="$DATA_DIR" ARTEX_SERVER_ADDR="$ADDR" "$BIN" serve &
SRV=$!
trap 'kill "$SRV" 2>/dev/null || true' EXIT

for _ in $(seq 1 30); do
    if curl -s -o /dev/null "$BASE/api/version"; then break; fi
    sleep 0.5
done

PASS="${ARTEX_DEMO_PASSWORD:-demo-pass}"
echo "==> first run sets the server password"
CODE=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/api/auth/init" \
    -d "{\"password\":\"$PASS\"}")
if [ "$CODE" != "200" ]; then
    echo "    auth/init returned $CODE (already initialized?) — trying login"
fi
TOKEN=$(curl -s -X POST "$BASE/api/auth/login" -d "{\"password\":\"$PASS\"}" \
    | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
[ -n "$TOKEN" ] || { echo "login failed"; exit 1; }
AUTH="Authorization: Bearer $TOKEN"

GOAL="${1:-Fix the Sum function in the seeded tinyrepo so all its tests pass, then stop.}"
echo "==> creating task: $GOAL"
TASK_ID=$(curl -s -X POST "$BASE/api/tasks" -H "$AUTH" \
    -d "$(printf '{"pack":"software-dev","goal":"%s","description":"demo campaign"}' \
        "$(printf '%s' "$GOAL" | sed 's/"/\\"/g')")" \
    | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
[ -n "$TASK_ID" ] || { echo "task create failed"; exit 1; }
echo "    task #$TASK_ID"

echo "==> waiting for the campaign to settle (planner + workers + prover)"
for _ in $(seq 1 120); do
    ST=$(curl -s "$BASE/api/tasks/$TASK_ID" -H "$AUTH" \
        | sed -n 's/.*"status":"\([a-z_]*\)".*/\1/p')
    [ "$ST" = "done" ] || [ "$ST" = "failed" ] || [ "$ST" = "stopped" ] && break
    sleep 5
done
echo "    settled: $ST"

echo
echo "==> evidence graph"
curl -s "$BASE/api/tasks/$TASK_ID/activity?limit=200" -H "$AUTH" \
| grep -o '"kind":"[a-z_]*"' | sort | uniq -c | sort -rn \
| while read -r n k; do printf '    %4d  %s\n' "$n" "$k"; done

echo
echo "==> token split by role"
curl -s "$BASE/api/tasks/$TASK_ID/usage" -H "$AUTH" \
| grep -o '"by_worker_split":{[^}]*}[^}]*}' | head -c 400 || true
echo
echo "==> done. transcript: $DATA_DIR/transcripts/software-dev/, ledger in $DATA_DIR/data/software-dev.db"
echo "    (server still running at $BASE — Ctrl-C or kill $SRV when finished)"
wait "$SRV"
