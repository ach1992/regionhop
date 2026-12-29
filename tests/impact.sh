#!/usr/bin/env bash
# Advisory worktree plan. Never executes tests or authorizes skipping a release gate.
set -euo pipefail
cd "$(dirname "$0")/.."
base=$(git merge-base "${1:-origin/master}" HEAD)
{
  git diff --no-renames --name-only -z "$base" --
  git ls-files --others --exclude-standard -z
} | while IFS= read -r -d '' path; do
  case "$path" in
    README*.md|docs/*.md|release/core-patches/README.md) echo docs ;;
    panel/quality/*) echo panel; echo native ;;
    panel/templates/dashboard.html|panel/templates/settings.html) echo panel; echo browser ;;
    panel/warp*.go) echo panel; echo warp ;;
    panel/go.*|panel/*.go) echo panel ;;
    panel/static/*|panel/templates/*) echo panel; echo browser ;;
    tests/probe-*.mjs) echo browser ;;
    tests/warp-admission.py) echo warp ;;
    tests/native-udp-server.sh|release/core-patches/*.patch|release/apply-core-patches.sh) echo native ;;
    release/warp-engine/*|release/aether.sha256) echo engine; echo installer ;;
    tests/release-*.sh|tests/psictl-test.sh) echo installer ;;
    install.sh|systemd/*|tests/firewall-sync.sh) echo installer; echo host ;;
    release/native-evidence.sh|tests/validation.sh|tests/impact.sh) echo selection ;;
    *) echo full ;;
  esac
done | LC_ALL=C sort -u
