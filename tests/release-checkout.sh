#!/usr/bin/env bash
set -euo pipefail
source "$(cd "$(dirname "$0")/.." && pwd)/install.sh"
# A private temporary pair of Git repositories; no root, real network,
# service, or installed RegionHop state is involved.
root=$(mktemp -d)
trap 'rm -rf -- "$root"' EXIT
export GIT_AUTHOR_NAME=Test GIT_AUTHOR_EMAIL=test@example.invalid GIT_COMMITTER_NAME=Test GIT_COMMITTER_EMAIL=test@example.invalid
git init -q --initial-branch=master "$root/source"
cd "$root/source"
printf '1.28.0\n' > VERSION
git add VERSION && git commit -qm upstream && git tag v1.28.0
CHECKOUT_DIR="$root/installed"
git clone -q --branch v1.28.0 "$root/source" "$CHECKOUT_DIR"
git -C "$CHECKOUT_DIR" remote set-url origin https://github.com/freeb5d/regionhop.git
printf '1.28.0-ach.1\n' > VERSION
git commit -qam fork && git tag v1.28.0-ach.1
printf '1.28.0-ach.2\n' > VERSION
git commit -qam next-unreleased
REPO_URL="file://$root/source"
prepare_release_checkout v1.28.0-ach.1
[[ $(repo_version) == 1.28.0-ach.1 ]]
[[ $(git -C "$CHECKOUT_DIR" remote get-url origin) == "$REPO_URL" ]]
expected=$(git -C "$CHECKOUT_DIR" rev-parse HEAD)
if prepare_release_checkout v1.28.0-ach.99; then echo 'missing tag unexpectedly accepted' >&2; exit 1; fi
[[ $(git -C "$CHECKOUT_DIR" rev-parse HEAD) == "$expected" ]]
git tag v1.28.0-ach.3 # VERSION deliberately disagrees
if prepare_release_checkout v1.28.0-ach.3; then echo 'mismatched version unexpectedly accepted' >&2; exit 1; fi
[[ $(git -C "$CHECKOUT_DIR" rev-parse HEAD) == "$expected" ]]
printf 'local edit\n' >> "$CHECKOUT_DIR/VERSION"
if prepare_release_checkout v1.28.0-ach.1; then echo 'dirty checkout unexpectedly accepted' >&2; exit 1; fi
grep -q 'local edit' "$CHECKOUT_DIR/VERSION"
CHECKOUT_DIR="$root/new"
prepare_release_checkout v1.28.0-ach.1
[[ $(repo_version) == 1.28.0-ach.1 ]]
printf 'release checkout tests passed\n'
