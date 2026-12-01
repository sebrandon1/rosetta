#!/usr/bin/env bash
# Re-vendor the O2IMS performance catalog from a git ref of an oran-o2ims checkout.
#
# Usage: hack/sync-catalog.sh <ref> [--repo DIR] [--no-verify]
#
# <ref> is any ref or commit in the oran-o2ims clone (a branch, a tag, a sha, or
# a PR head you fetched yourself). The four JSON files are located by searching
# the tree, so the proposal directory can move. SOURCE.md is regenerated.
#
# With verification on (the default), the script regenerates the Tier-0 golden
# file and runs the test suite. Failures leave the checkout as-is for review.
set -euo pipefail

REF=""
REPO="${ROSETTA_O2IMS_REPO:-$HOME/Repositories/go/src/github.com/openshift-kni/oran-o2ims}"
VERIFY=1

while [ $# -gt 0 ]; do
  case "$1" in
    --repo) REPO="${2:?--repo needs a directory}"; shift 2 ;;
    --no-verify) VERIFY=0; shift ;;
    -h|--help) sed -n '2,10p' "$0"; exit 0 ;;
    -*) echo "unknown flag: $1" >&2; exit 2 ;;
    *) REF="$1"; shift ;;
  esac
done

if [ -z "$REF" ]; then
  echo "usage: $0 <ref> [--repo DIR] [--no-verify]" >&2
  exit 2
fi

ROOT=$(cd "$(dirname "$0")/.." && pwd)
DATA="$ROOT/catalog/data"

if [ ! -d "$REPO/.git" ]; then
  echo "no git checkout at $REPO (use --repo or ROSETTA_O2IMS_REPO)" >&2
  exit 1
fi

if ! SHA=$(git -C "$REPO" rev-parse --verify "$REF^{commit}" 2>/dev/null); then
  echo "cannot resolve $REF in $REPO" >&2
  exit 1
fi

MANIFEST=$(git -C "$REPO" ls-tree -r --name-only "$SHA" | grep -m1 '/prometheus-mappings.json$' || true)
if [ -z "$MANIFEST" ]; then
  echo "$SHA has no */prometheus-mappings.json" >&2
  exit 1
fi
DIR=${MANIFEST%/*}

FILES="prometheus-mappings.json cluster-resource.json node-cluster.json physical-server.json"
for f in $FILES; do
  if ! git -C "$REPO" cat-file -e "$SHA:$DIR/$f" 2>/dev/null; then
    echo "$SHA is missing $DIR/$f" >&2
    exit 1
  fi
done

# shellcheck disable=SC2086 # FILES is a deliberate word list
for f in $FILES; do
  tmp="$DATA/.$f.tmp"
  git -C "$REPO" show "$SHA:$DIR/$f" >"$tmp"
  mv "$tmp" "$DATA/$f"
done

DATE=$(git -C "$REPO" show -s --format=%cs "$SHA")
cat >"$DATA/SOURCE.md" <<EOF
# Vendored catalog

These four files are copied unchanged from
[openshift-kni/oran-o2ims](https://github.com/openshift-kni/oran-o2ims)
at commit \`$SHA\` ($DATE), from \`$DIR/\`.

Don't edit them. Express any changes in \`overrides/overrides.json\`.
Re-vendor with \`./hack/sync-catalog.sh <ref>\`.
EOF

mappings=$(grep -o '"performanceMeasureDefinitionId"' "$DATA/prometheus-mappings.json" | wc -l | tr -d ' ')
echo "catalog synced from $SHA ($DATE)"
echo "  source: $DIR/"
echo "  mappings: $mappings"
if git -C "$ROOT" diff --quiet -- catalog/data; then
  echo "  no changes"
else
  git --no-pager -C "$ROOT" diff --stat -- catalog/data
fi

if [ "$VERIFY" -eq 0 ]; then
  exit 0
fi

if [ -n "$(git -C "$ROOT" status --porcelain -- ':!catalog/data' ':!testdata')" ]; then
  echo "note: other files are modified; the tests below cover only the catalog" >&2
fi

echo "regenerating the Tier-0 golden file and running the tests"
make -C "$ROOT" update-golden
make -C "$ROOT" test
