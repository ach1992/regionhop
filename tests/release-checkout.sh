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
curl() {
  [[ "$1" == -fsSL && "$3" == -o && "$4" == /dev/null ]] || return 1
  # Missing-tag and VERSION mismatch tests exercise the real Git checks.
  case "$2" in
    "https://api.github.com/repos/$REPO/releases/tags/"*) return 0 ;;
    *) return 1 ;;
  esac
}
old_head=$(git -C "$CHECKOUT_DIR" rev-parse HEAD)
git -C "$CHECKOUT_DIR" switch -q -c local-maintenance
git -C "$CHECKOUT_DIR" branch preserve-ref "$old_head"
old_config=$(sha256sum < "$CHECKOUT_DIR/.git/config")
assert_original() {
  [[ $(git -C "$CHECKOUT_DIR" rev-parse HEAD) == "$old_head" ]]
  [[ $(git -C "$CHECKOUT_DIR" symbolic-ref --short HEAD) == local-maintenance ]]
  [[ $(sha256sum < "$CHECKOUT_DIR/.git/config") == "$old_config" ]]
}
stage=$(new_source_stage)
prepare_release_checkout v1.28.0-ach.1 "$stage"
[[ $(repo_version) == 1.28.0-ach.1 ]]
assert_original
[[ $(git -C "$SRC_DIR" remote get-url origin) == "$REPO_URL" ]]
finish_source_stage "$stage" 1
assert_original
stage=$(new_source_stage)
if prepare_release_checkout v1.28.0-ach.99 "$stage"; then echo 'missing tag unexpectedly accepted' >&2; exit 1; fi
finish_source_stage "$stage" 1
assert_original
git tag v1.28.0-ach.3 # VERSION deliberately disagrees
stage=$(new_source_stage)
if prepare_release_checkout v1.28.0-ach.3 "$stage"; then echo 'mismatched version unexpectedly accepted' >&2; exit 1; fi
finish_source_stage "$stage" 1
assert_original
printf 'local edit\n' >> "$CHECKOUT_DIR/VERSION"
stage=$(new_source_stage)
if prepare_release_checkout v1.28.0-ach.1 "$stage"; then echo 'dirty checkout unexpectedly accepted' >&2; exit 1; fi
finish_source_stage "$stage" 1
grep -q 'local edit' "$CHECKOUT_DIR/VERSION"
git -C "$CHECKOUT_DIR" restore VERSION
stage=$(new_source_stage)
prepare_release_checkout v1.28.0-ach.1 "$stage"
# A menu selection must be revalidated under the release lock; do not
# overwrite a newer local checkout or remote configuration.
git -C "$CHECKOUT_DIR" config --local test.changed yes
if verify_source_stage "$stage"; then echo 'stale source selection accepted' >&2; exit 1; fi
git -C "$CHECKOUT_DIR" config --local --remove-section test
# Configuration formatting may differ after config removal. Select again.
finish_source_stage "$stage" 1
stage=$(new_source_stage)
prepare_release_checkout v1.28.0-ach.1 "$stage"
activate_release_source "$stage"
[[ $(repo_version) == 1.28.0-ach.1 ]]
[[ $(git -C "$CHECKOUT_DIR" remote get-url origin) == "$REPO_URL" ]]
[[ $(git -C "$CHECKOUT_DIR" rev-parse preserve-ref) == "$old_head" ]]
[[ $(git -C "$stage/previous" rev-parse HEAD) == "$old_head" ]]
finish_source_stage "$stage" 0
CHECKOUT_DIR="$root/new"
stage=$(new_source_stage)
prepare_release_checkout v1.28.0-ach.1 "$stage"
[[ ! -e "$CHECKOUT_DIR" ]]
activate_release_source "$stage"
[[ $(repo_version) == 1.28.0-ach.1 ]]
finish_source_stage "$stage" 0
printf 'release checkout staging and activation tests passed\n'
