#!/usr/bin/env bash
# Creates synthetic clients and session notes in a sandbox for Octopus to
# pick up. See seed-notes.apex for the scenarios.
#
#   scripts/seed-notes.sh <org-alias>      e.g. scripts/seed-notes.sh AppsDev
#
# Refuses any org whose instance URL isn't a sandbox's: the notes are fake
# and mustn't end up in production.
set -euo pipefail

org=${1:?usage: $0 <org-alias>}
dir=$(cd "$(dirname "$0")" && pwd)

url=$(sf org display --target-org "$org" --json | python3 -c 'import json,sys; print(json.load(sys.stdin)["result"]["instanceUrl"])')
case "$url" in
  https://*.sandbox.my.salesforce.com) ;;
  *) echo "refusing: $org ($url) is not a sandbox" >&2; exit 1 ;;
esac

# sf exits non-zero on a compile or runtime failure; the JSON says why.
out=$(sf apex run --target-org "$org" --file "$dir/seed-notes.apex" --json 2>/dev/null) || true
python3 - "$out" <<'EOF'
import json, re, sys
try:
    j = json.loads(sys.argv[1])
except ValueError:
    sys.exit("sf apex run failed with no JSON output")
r = j.get("result") or j.get("data") or {}
if not (r.get("compiled") and r.get("success")):
    print(r.get("compileProblem") or r.get("exceptionMessage") or "apex failed", file=sys.stderr)
    print(r.get("exceptionStackTrace") or "", file=sys.stderr)
    sys.exit(1)
m = re.search(r"USER_DEBUG\|[^\n]*\|ERROR\|(Octopus seed: [^\n]*)", r.get("logs", ""))
print(m.group(1) if m else "done")
EOF
echo "Set START_FROM before now (or keep Octopus running) so it picks these up."
