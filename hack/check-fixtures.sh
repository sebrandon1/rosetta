#!/usr/bin/env bash
# Fail if test fixtures contain anything that looks like lab or credential data.
set -euo pipefail
pattern='tenant_id|BEGIN CERTIFICATE|BEGIN [A-Z ]*PRIVATE KEY|password|bearer [a-z0-9]|\.redhat\.com|lab\.eng|\b10\.[0-9]+\.[0-9]+\.[0-9]+\b'
if grep -rniE "$pattern" testdata/; then
  echo "fixture check failed: remove the matches above" >&2
  exit 1
fi
echo "fixtures clean"
