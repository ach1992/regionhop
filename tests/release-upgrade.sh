#!/usr/bin/env bash
set -euo pipefail
source "$(cd "$(dirname "$0")/.." && pwd)/install.sh"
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
git -C "$root/source" add VERSION
git -C "$root/source" commit -qm upstream
git -C "$root/source" tag v1.28.0
git clone -q "$root/source" "$CHECKOUT_DIR"
git -C "$CHECKOUT_DIR" remote set-url origin https://github.com/freeb5d/regionhop.git
git -C "$CHECKOUT_DIR" switch -q -c maintained-local
old_head=$(git -C "$CHECKOUT_DIR" rev-parse HEAD)
old_config=$(sha256sum < "$CHECKOUT_DIR/.git/config")
printf '1.28.0-ach.1\n' > "$root/source/VERSION"
git -C "$root/source" commit -qam fork
git -C "$root/source" tag v1.28.0-ach.1
REPO_URL="file://$root/source"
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
scenario=download_failure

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
stage_release() {
  [[ "$scenario" != download_failure ]] || return 1
  local member
  for member in psi-panel ConsoleClient xray core-version.txt build-info.txt regionhop-license.txt psiphon-license.txt xray-license.txt; do
    printf 'new %s\n' "$member" > "$1/$member"
  done
}
ensure_user() {
  printf 'new helper\n' > "$ADMIN_DIR/update-bootstrap.sh"
  printf 'changed env\n' > "$PANEL_ENV"
}
install_units() { printf 'new unit\n' > "$root/system/panel.unit"; }
setup_firewall() { [[ "$scenario" != firewall_failure ]]; }
setup_sudo_control() { [[ "$scenario" != sudoers_failure ]]; }
install_packages() { :; }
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
  [[ ! -e "$PREFIX/core/xray" ]]
}
# The interactive path invokes a child Bash with the selected source.
# Intercept only this fixture's exact dispatch, keeping the real shared
# transaction and all injected failure points.
bash() {
  [[ "$1" == "$SRC_DIR/install.sh" && "$2" == apply-release ]] || return 1
  apply_release "$3" "${4:-}"
}
# Lock exclusion, including an independent process (not the inherited FD).
(
  lock_update
  (lock_update) # nested invocation reuses the same open file description
  if (exec 9>&-; lock_update); then echo "concurrent release lock accepted" >&2; exit 1; fi
)
for mode in reinstall full; do
  for scenario in download_failure firewall_failure sudoers_failure readiness_failure; do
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
finish_source_stage "$stage" 0
[[ "$(git -C "$CHECKOUT_DIR" remote get-url origin)" == "$REPO_URL" ]]
[[ "$(git -C "$CHECKOUT_DIR" rev-parse HEAD)" == "$(git -C "$root/source" rev-parse v1.28.0-ach.1)" ]]
[[ "$(git -C "$CHECKOUT_DIR" rev-parse maintained-local)" == "$old_head" ]]
[[ "$(cat "$VERSION_FILE")" == 1.28.0-ach.1 ]]
[[ "$(cat "$PREFIX/panel/psi-panel")" == 'new psi-panel' ]]
[[ "$(cat "$PREFIX/core/ConsoleClient")" == 'new ConsoleClient' ]]
[[ "$(cat "$PREFIX/data/tunnels.json")" == 'preserve location state' ]]
[[ "$(cat "$root/system/psi-panel")" == active ]]
printf 'interactive release transaction, source migration and lock tests passed\n'
