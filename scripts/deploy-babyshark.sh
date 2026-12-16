#!/usr/bin/env bash
# Deploys only Baby Shark's Salesforce parts: the classification value set,
# its fields on Dialpad__Call_Log__c, the Baby_Shark and Call_Summary_Read
# permission sets, and the Task page's Call Summary component with its
# controller and test. Nothing of Octopus's.
#
#   scripts/deploy-babyshark.sh <org-alias>            dry run (validates, deploys nothing)
#   scripts/deploy-babyshark.sh <org-alias> --deploy   deploys
#
# Runs only CallSummaryControllerTest. Afterwards, by hand: assign Baby_Shark
# to the babyshark user and Call_Summary_Read to staff, and place Call Summary
# on the Task page (see README, Deploying to production).
set -euo pipefail

org=${1:?usage: $0 <org-alias> [--deploy]}
mode=${2:-}
case "$mode" in
  "") dry=(--dry-run); echo "Dry run against $org (add --deploy to deploy)" ;;
  --deploy) dry=(); echo "Deploying to $org" ;;
  *) echo "usage: $0 <org-alias> [--deploy]" >&2; exit 2 ;;
esac

cd "$(dirname "$0")/../salesforce"
d=force-app/main/default
sf project deploy start "${dry[@]}" --target-org "$org" \
  --source-dir "$d/globalValueSets/Call_Classification.globalValueSet-meta.xml" \
  --source-dir "$d/objects/Dialpad__Call_Log__c/fields" \
  --source-dir "$d/permissionsets/Baby_Shark.permissionset-meta.xml" \
  --source-dir "$d/permissionsets/Call_Summary_Read.permissionset-meta.xml" \
  --source-dir "$d/classes/CallSummaryController.cls" \
  --source-dir "$d/classes/CallSummaryControllerTest.cls" \
  --source-dir "$d/lwc/callSummary" \
  --test-level RunSpecifiedTests --tests CallSummaryControllerTest
