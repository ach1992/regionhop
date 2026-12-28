#!/usr/bin/env bash
set -euo pipefail
project=$(cd "$(dirname "$0")/.." && pwd)
source "$project/install.sh"
root=$(mktemp -d)
trap 'rm -rf -- "$root"' EXIT
CHECKOUT_DIR="$root/checkout"
PREFIX="$root/prefix"
ADMIN_DIR="$root/admin"
PANEL_ENV="$PREFIX/panel/panel.env"
VERSION_FILE="$PREFIX/VERSION"
mkdir -p "$CHECKOUT_DIR" "$PREFIX/panel" "$PREFIX/core" "$PREFIX/data" "$ADMIN_DIR" "$root/system"
export GIT_AUTHOR_NAME=Test GIT_AUTHOR_EMAIL=test@example.invalid GIT_COMMITTER_NAME=Test GIT_COMMITTER_EMAIL=test@example.invalid
git init -q --initial-branch=master "$root/source"
printf '1.28.0\n' > "$root/source/VERSION"
mkdir -p "$root/source/systemd" "$root/source/release"
printf 'upstream unit\n' > "$root/source/systemd/panel.service"
cp "$project/release/dependencies.env" "$root/source/release/"
cp "$project/install.sh" "$root/source/install.sh"
git -C "$root/source" add VERSION systemd release install.sh
git -C "$root/source" commit -qm upstream
git -C "$root/source" tag v1.28.0
git clone -q "$root/source" "$CHECKOUT_DIR"
git -C "$CHECKOUT_DIR" remote set-url origin https://github.com/freeb5d/regionhop.git
git -C "$CHECKOUT_DIR" switch -q -c maintained-local
old_head=$(git -C "$CHECKOUT_DIR" rev-parse HEAD)
old_config=$(sha256sum < "$CHECKOUT_DIR/.git/config")
printf '1.28.0-ach.1\n' > "$root/source/VERSION"
printf 'published unit\n' > "$root/source/systemd/panel.service"
git -C "$root/source" commit -qam fork
git -C "$root/source" tag v1.28.0-ach.1
REPO_URL="file://$root/source"
published_head=$(git -C "$root/source" rev-parse v1.28.0-ach.1)
# A tag alone is not a published release; fixture models anonymous API.
curl() {
  [[ "$1" == -fsSL && "$2" == "https://api.github.com/repos/$REPO/releases/tags/v1.28.0-ach.1" && "$3" == -o && "$4" == /dev/null ]]
}
printf '1.28.0\n' > "$VERSION_FILE"
printf 'PANEL_LISTEN=127.0.0.1:8443\n' > "$PANEL_ENV"
printf 'preserve location state\n' > "$PREFIX/data/tunnels.json"
printf 'original panel\n' > "$PREFIX/panel/psi-panel"
printf 'original core\n' > "$PREFIX/core/ConsoleClient"
printf 'original helper\n' > "$ADMIN_DIR/update-bootstrap.sh"
printf 'original unit\n' > "$root/system/panel.unit"
printf 'active\n' > "$root/system/psi-panel"
printf 'active\n' > "$root/system/regionhop-upstream.service"
printf 'enabled\n' > "$root/system/firewall"
printf 'original engine\n' > "$PREFIX/core/aether"
echo 'original hola' > "$PREFIX/core/hola-proxy"
mkdir "$PREFIX/data/nl"
printf 'private identity fixture\n' > "$PREFIX/data/nl/identity.toml"
chmod 0600 "$PREFIX/data/nl/identity.toml"
scenario=download_failure
fixture_arch=bundle
: > "$root/artifact-selections"

# No root, network, real systemd, firewall, or host paths are used.
# Use the real flock implementation on a fixture-owned admin path.
ensure_admin_dir() { mkdir -p "$ADMIN_DIR"; }
upgrade_destinations() {
  release_destinations
  destinations+=("$VERSION_FILE" "$PANEL_ENV" "$ADMIN_DIR/update-bootstrap.sh" "$root/system/panel.unit")
}
atomic_install() {
  local source_file="$1" destination_file="$2" file_mode="$3" tmp_file
  tmp_file=$(mktemp "${destination_file}.new.XXXXXX")
  install -m "$file_mode" "$source_file" "$tmp_file" && mv -fT "$tmp_file" "$destination_file"
}
# Run the real architecture selection and release staging, substituting
# only the external artifact download/compiler and host mutations.
detect_arch() {
  [[ "$fixture_arch" == bundle ]] || return 1
  printf 'amd64\n'
}
fixture_artifacts() {
  local path="$1" selected="$2" member
  [[ "$SRC_DIR" != "$CHECKOUT_DIR" &&
     "$(git -C "$SRC_DIR" rev-parse HEAD)" == "$published_head" &&
     "$(cat "$SRC_DIR/systemd/panel.service")" == 'published unit' ]] || return 1
  printf '%s %s\n' "$selected" "$published_head" >> "$root/artifact-selections"
  [[ "$scenario" != download_failure ]] || return 1
  for member in psi-panel ConsoleClient xray core-version.txt build-info.txt regionhop-license.txt psiphon-license.txt xray-license.txt hola-proxy hola-proxy-license.txt; do
    printf 'new %s\n' "$member" > "$path/$member"
  done
}
stage_aether() {
  local f
  [[ "$scenario" != aether_failure ]] || return 1
  for f in aether aether-notices.txt aether-license.txt; do
    printf 'installed %s\n' "$f" > "$1/$f"
  done
}
download_release_bundle() {
  [[ "$1" == v1.28.0-ach.1 && "$2" == amd64 ]] || return 1
  fixture_artifacts "$3" bundle
}
build_release_from_source() { fixture_artifacts "$1" source; }

ensure_user() {
  mkdir -p "$PREFIX/panel"
  printf 'new helper\n' > "$ADMIN_DIR/update-bootstrap.sh"
  printf 'changed env\n' > "$PANEL_ENV"
}
install_units() { cp "$SRC_DIR/systemd/panel.service" "$root/system/panel.unit"; }
setup_firewall() { [[ "$scenario" != firewall_failure ]]; }
setup_sudo_control() { [[ "$scenario" != sudoers_failure ]]; }
install_packages() { :; }
ensure_dirs() { mkdir -p "$PREFIX/core" "$PREFIX/panel" "$PREFIX/data"; }
first_time_panel_setup() { printf 'PANEL_LISTEN=127.0.0.1:8443\n' > "$PANEL_ENV"; }
start_panel() { systemctl start psi-panel; }
iptables() { return 1; }
ip6tables() { return 1; }
systemctl() {
  local verb="$1"
  shift
  if [[ "${1:-}" == --quiet ]]; then shift; fi
  case "$verb" in
    is-active) [[ "$(cat "$root/system/$1" 2>/dev/null)" == active ]] ;;
    is-enabled) [[ "$(cat "$root/system/firewall")" == enabled ]] ;;
    start|restart) printf 'active\n' > "$root/system/$1" ;;
    stop) printf 'inactive\n' > "$root/system/$1" ;;
    disable) printf 'disabled\n' > "$root/system/firewall" ;;
    daemon-reload) : ;;
    *) return 1 ;;
  esac
}
# Make the candidate fail its readiness check; the previous binary remains
# healthy when restored. No synthetic sleep or external request.
wait_panel_ready() {
  [[ "$(cat "$root/system/psi-panel")" == active ]] &&
    { [[ "$scenario" != readiness_failure ]] || [[ "$(cat "$PREFIX/panel/psi-panel")" == 'original panel' ]]; }
}
# psictl is not installed by this harness; avoid touching a host's existing CLI.
install_psictl() { :; }
expect_old() {
  [[ "$(git -C "$CHECKOUT_DIR" rev-parse HEAD)" == "$old_head" ]]
  [[ "$(git -C "$CHECKOUT_DIR" symbolic-ref --short HEAD)" == maintained-local ]]
  [[ "$(sha256sum < "$CHECKOUT_DIR/.git/config")" == "$old_config" ]]
  [[ "$(cat "$VERSION_FILE")" == 1.28.0 ]]
  [[ "$(cat "$PREFIX/panel/psi-panel")" == 'original panel' ]]
  [[ "$(cat "$PREFIX/core/ConsoleClient")" == 'original core' ]]
  [[ "$(cat "$ADMIN_DIR/update-bootstrap.sh")" == 'original helper' ]]
  [[ "$(cat "$root/system/panel.unit")" == 'original unit' ]]
  [[ "$(cat "$PANEL_ENV")" == 'PANEL_LISTEN=127.0.0.1:8443' ]]
  [[ "$(cat "$root/system/psi-panel")" == active ]]
  [[ "$(cat "$root/system/regionhop-upstream.service")" == active ]]
  [[ "$(cat "$PREFIX/data/tunnels.json")" == 'preserve location state' ]]
  [[ ! -e "$PREFIX/core/xray" && ! -e "$PREFIX/core/aether-license.txt" ]]
  [[ "$(cat "$PREFIX/core/aether")" == 'original engine' ]]
  [[ "$(cat "$PREFIX/core/hola-proxy")" == 'original hola' ]]
  [[ "$(stat -c %a "$PREFIX/data/nl/identity.toml")" == 600 ]]
}
# Use a real child Bash (rather than a function simulating the child)
# so the installer's errexit and inherited lock behave as in production.
# The staged fixture contains the actual installer; override only external
# dependencies and host paths, never source selection or activation.
bash() {
  [[ "$1" == "$SRC_DIR/install.sh" && "$2" == apply-release ]] || return 1
  local installer="$1"
  shift
  {
    declare -p root CHECKOUT_DIR PREFIX ADMIN_DIR PANEL_ENV VERSION_FILE REPO_URL scenario published_head fixture_arch
    declare -f curl ensure_admin_dir upgrade_destinations atomic_install detect_arch fixture_artifacts stage_aether download_release_bundle build_release_from_source ensure_user install_units setup_firewall setup_sudo_control install_packages ensure_dirs first_time_panel_setup start_panel iptables ip6tables systemctl wait_panel_ready install_psictl
  } > "$root/child-fixture.sh"
  command bash -c '
    source "$1"
    source "$2"
    shift 2
    [[ "$1" == apply-release ]] || exit 1
    apply_release "$2" "$3" "$4"
  ' _ "$installer" "$root/child-fixture.sh" "$@"
}
# Lock exclusion, including an independent process (not the inherited FD).
(
  lock_update
  (lock_update) # nested invocation reuses the same open file description
  if (exec 9>&-; lock_update); then echo "concurrent release lock accepted" >&2; exit 1; fi
)
for mode in reinstall full; do
  for scenario in download_failure aether_failure firewall_failure sudoers_failure readiness_failure; do
    stage=$(new_source_stage)
    prepare_release_checkout v1.28.0-ach.1 "$stage"
    MENU_SOURCE_STAGE="$stage"
    set +e
    (set -e; install_or_replace "$mode")
    test_rc=$?
    set -e
    [[ "$test_rc" != 0 ]]
    expect_old
    finish_source_stage "$stage" "$test_rc"
  done
done
scenario=success
stage=$(new_source_stage)
prepare_release_checkout v1.28.0-ach.1 "$stage"
MENU_SOURCE_STAGE="$stage"
install_or_replace reinstall
refresh_menu_source
[[ "$SRC_DIR" == "$CHECKOUT_DIR" && -z "$MENU_SOURCE_STAGE" ]]
finish_source_stage "$stage" 0
[[ "$(git -C "$CHECKOUT_DIR" remote get-url origin)" == "$REPO_URL" ]]
[[ "$(git -C "$CHECKOUT_DIR" rev-parse HEAD)" == "$(git -C "$root/source" rev-parse v1.28.0-ach.1)" ]]
[[ "$(git -C "$CHECKOUT_DIR" rev-parse maintained-local)" == "$old_head" ]]
[[ "$(cat "$VERSION_FILE")" == 1.28.0-ach.1 ]]
[[ "$(cat "$PREFIX/panel/psi-panel")" == 'new psi-panel' ]]
[[ -x "$PREFIX/core/aether" && "$(cat "$PREFIX/core/aether")" == 'installed aether' ]]
[[ "$(cat "$PREFIX/data/nl/identity.toml")" == 'private identity fixture' ]]
[[ "$(stat -c %a "$PREFIX/data/nl/identity.toml")" == 600 ]]
[[ "$(cat "$PREFIX/core/ConsoleClient")" == 'new ConsoleClient' ]]
[[ "$(cat "$PREFIX/core/hola-proxy")" == 'new hola-proxy' ]]
[[ "$(cat "$PREFIX/data/tunnels.json")" == 'preserve location state' ]]
[[ "$(cat "$root/system/psi-panel")" == active ]]
printf 'interactive release transaction, source migration and lock tests passed\n'

# Directly reopening the installed checkout (including a refreshed menu)
# must never let its local working tree become release installation inputs.
SRC_DIR="$CHECKOUT_DIR"
MENU_SOURCE_STAGE=""
installed_fingerprint() {
  git -C "$CHECKOUT_DIR" rev-parse HEAD
  git -C "$CHECKOUT_DIR" symbolic-ref -q HEAD || printf 'detached\n'
  sha256sum "$CHECKOUT_DIR/.git/config" "$CHECKOUT_DIR/VERSION" "$CHECKOUT_DIR/systemd/panel.service"
  git -C "$CHECKOUT_DIR" for-each-ref --format='%(refname) %(objectname)'
  git -C "$CHECKOUT_DIR" status --porcelain --untracked-files=all --ignored=matching
  git -C "$CHECKOUT_DIR" ls-files -v
  git -C "$CHECKOUT_DIR" diff HEAD --
  (cd "$CHECKOUT_DIR" && find . -path ./.git -prune -o -type f -print0 | sort -z | xargs -0 sha256sum)
  (find "$PREFIX" "$root/system" -type f -print0 | sort -z | xargs -0 sha256sum)
  sha256sum "$ADMIN_DIR/update-bootstrap.sh"
}

expect_rejected() {
  local before selections rc=0
  before=$(installed_fingerprint)
  selections=$(sha256sum "$root/artifact-selections")
  set +e
  (set -e; "$@")
  rc=$?
  set -e
  if [[ "$rc" == 0 ]]; then
    echo "Unqualified release replacement accepted: $*" >&2
    return 1
  fi
  [[ "$(installed_fingerprint)" == "$before" ]]
  [[ "$(sha256sum "$root/artifact-selections")" == "$selections" ]]
}

# A clean persistent checkout must succeed with either real staging branch.
for fixture_arch in bundle source; do
  install_or_replace reinstall
  [[ "$(tail -1 "$root/artifact-selections")" == "$fixture_arch $published_head" ]]
  [[ "$(cat "$root/system/panel.unit")" == 'published unit' ]]
  [[ "$(git -C "$CHECKOUT_DIR" rev-parse HEAD)" == "$published_head" ]]
  [[ "$(cat "$PREFIX/data/tunnels.json")" == 'preserve location state' ]]

  # Internal activation cannot accept a missing stage even on a clean checkout.
  expect_rejected apply_release v1.28.0-ach.1
  printf 'operator modification\n' >> "$CHECKOUT_DIR/systemd/panel.service"
  expect_rejected install_or_replace reinstall
  expect_rejected install_or_replace full
  grep -q 'operator modification' "$CHECKOUT_DIR/systemd/panel.service"
  git -C "$CHECKOUT_DIR" restore systemd/panel.service

  # A local index flag can hide edits from ordinary status checks.
  git -C "$CHECKOUT_DIR" update-index --assume-unchanged systemd/panel.service
  printf 'hidden operator edit\n' >> "$CHECKOUT_DIR/systemd/panel.service"
  expect_rejected install_or_replace reinstall
  grep -q 'hidden operator edit' "$CHECKOUT_DIR/systemd/panel.service"
  git -C "$CHECKOUT_DIR" update-index --no-assume-unchanged systemd/panel.service
  git -C "$CHECKOUT_DIR" restore systemd/panel.service

  # An ignored file may still be consumed by a source build.
  printf 'local-input\n' >> "$CHECKOUT_DIR/.git/info/exclude"
  printf 'operator input\n' > "$CHECKOUT_DIR/local-input"
  expect_rejected install_or_replace reinstall
  [[ "$(cat "$CHECKOUT_DIR/local-input")" == 'operator input' ]]
  rm "$CHECKOUT_DIR/local-input"

  # Same VERSION as a published tag, but a different local commit.
  git -C "$CHECKOUT_DIR" switch -q -c "operator-unpublished-$fixture_arch"
  printf 'unpublished unit\n' > "$CHECKOUT_DIR/systemd/panel.service"
  git -C "$CHECKOUT_DIR" commit -qam unpublished
  expect_rejected install_or_replace reinstall
  git -C "$CHECKOUT_DIR" checkout --detach -q "$published_head"
done

# Direct reinstall uses the same rollback transaction after qualification.
# Artifact selection succeeds, then the injected host mutation fails.
fixture_arch=bundle
scenario=firewall_failure
before=$(installed_fingerprint)
rc=0
set +e
(set -e; install_or_replace reinstall)
rc=$?
set -e
[[ "$rc" != 0 ]]
[[ "$(installed_fingerprint)" == "$before" ]]
[[ -z "$(find "$root" -maxdepth 1 -name '.regionhop-release.*' -print -quit)" ]]
scenario=success

# A remote Git tag with matching VERSION is still not a published release.
git -C "$root/source" switch -q -c tag-only
printf '1.28.0-ach.2\n' > "$root/source/VERSION"
git -C "$root/source" commit -qam tag-only
git -C "$root/source" tag v1.28.0-ach.2
git -C "$CHECKOUT_DIR" fetch -q "$REPO_URL" refs/tags/v1.28.0-ach.2
git -C "$CHECKOUT_DIR" checkout --detach -q FETCH_HEAD
expect_rejected install_or_replace reinstall
git -C "$CHECKOUT_DIR" checkout --detach -q "$published_head"

# Reusing a menu source must reject local changes and mismatching HEAD.
stage=$(new_source_stage)
prepare_release_checkout v1.28.0-ach.1 "$stage"
MENU_SOURCE_STAGE="$stage"
printf 'modified stage\n' >> "$stage/source/systemd/panel.service"
expect_rejected install_or_replace reinstall
expect_rejected apply_release v1.28.0-ach.1 "$stage"
git -C "$stage/source" restore systemd/panel.service
git -C "$stage/source" checkout --detach -q operator-unpublished-bundle
expect_rejected install_or_replace reinstall
expect_rejected apply_release v1.28.0-ach.1 "$stage"
git -C "$stage/source" checkout --detach -q "$published_head"

# A previously qualified menu stage must not accept a moved published tag.
git -C "$root/source" switch -q master
printf 'moved tag unit\n' > "$root/source/systemd/panel.service"
git -C "$root/source" commit -qam moved
git -C "$root/source" tag -f v1.28.0-ach.1 >/dev/null
expect_rejected install_or_replace reinstall
git -C "$root/source" tag -f v1.28.0-ach.1 "$published_head" >/dev/null
finish_source_stage "$stage" 1
MENU_SOURCE_STAGE=""
SRC_DIR="$CHECKOUT_DIR"
printf 'persistent and staged source qualification (bundle and source-build selection) tests passed\n'

# Initial Full setup also consumes the selected release, rather than
# executing provisioning inputs from a local development worktree.
(
  CHECKOUT_DIR="$root/fresh-checkout"
  PREFIX="$root/fresh-prefix"
  ADMIN_DIR="$root/fresh-admin"
  PANEL_ENV="$PREFIX/panel/panel.env"
  VERSION_FILE="$PREFIX/VERSION"
  SRC_DIR="$root/source"
  MENU_SOURCE_STAGE=""
  fixture_arch=bundle
  # The source repo's local HEAD is deliberately not the published commit;
  # selection must fetch the published tag before consuming inputs.
  install_or_replace full
  [[ "$(git -C "$CHECKOUT_DIR" rev-parse HEAD)" == "$published_head" ]]
  [[ "$(cat "$VERSION_FILE")" == 1.28.0-ach.1 ]]
  [[ "$(cat "$root/system/panel.unit")" == 'published unit' ]]
  [[ "$(tail -1 "$root/artifact-selections")" == "bundle $published_head" ]]
)
printf 'qualified fresh setup dispatch passed\n'
