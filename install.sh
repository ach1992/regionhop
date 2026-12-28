#!/usr/bin/env bash
# Psiphon multi-region tunnel manager — installer / menu.
# Run as root on a systemd Linux server with apt-get, dnf, or pacman
# (Debian/Ubuntu, Fedora, or Arch and their derivatives). Everything it
# manages (the proxies) is local-only by default; remote access is
# explicitly configured per location.
set -euo pipefail

# detect_pkg_mgr echoes "apt", "dnf", or "pacman" for the package manager
# found on this system, or returns non-zero if none of the three is
# present — that's the concrete set of distro families this script knows
# how to install packages / a firewall rule on. (A distro without systemd,
# like Alpine, isn't supported regardless of package manager: the tunnel
# units, journalctl-based status/log reading, and sudoers-scoped systemctl
# control this whole project is built on all assume systemd is there.)
detect_pkg_mgr() {
  if command -v apt-get &>/dev/null; then
    echo apt
  elif command -v dnf &>/dev/null; then
    echo dnf
  elif command -v pacman &>/dev/null; then
    echo pacman
  else
    return 1
  fi
}

PREFIX=/opt/psi-panel
ADMIN_DIR=/opt/regionhop-admin
REPO="ach1992/regionhop"
REPO_URL="https://github.com/${REPO}.git"
CHECKOUT_DIR=/opt/regionhop-src
SERVICE_USER=psipanel
PANEL_ENV="$PREFIX/panel/panel.env"
REGISTRY="$PREFIX/data/tunnels.json"
VERSION_FILE="$PREFIX/VERSION"

require_host() {
  if [[ $EUID -ne 0 ]]; then
    echo "Run this as root, e.g.:" >&2
    echo "  sudo bash <(curl -Ls https://raw.githubusercontent.com/ach1992/regionhop/master/install.sh)" >&2
    exit 1
  fi

  if ! command -v systemctl &>/dev/null; then
    echo "This server has no systemd — regionhop's tunnel units, log reading, and" >&2
    echo "privilege model all depend on it, so it isn't supported here." >&2
    exit 1
  fi

  if ! PKG_MGR=$(detect_pkg_mgr); then
    echo "No supported package manager found (looked for apt-get, dnf, pacman)." >&2
    echo "regionhop supports Debian/Ubuntu, Fedora, and Arch (and their derivatives)." >&2
    exit 1
  fi
}

# A release source must contain only its committed inputs. Ignored files
# can still affect a compiler, and index flags can conceal local edits.
# Refuse rather than clean or overwrite an operator's working tree.
verify_clean_release_tree() {
  local checkout="$1" status flags
  status=$(git -C "$checkout" status --porcelain --untracked-files=all --ignored=matching) || return 1
  flags=$(git -C "$checkout" ls-files -v) || return 1
  if [[ -n "$status" ]] || grep -qE '^[a-zS] ' <<<"$flags"; then
    echo "RegionHop source checkout has local/extra files or hidden index entries; preserve or reconcile them before installing a release." >&2
    return 1
  fi
}

# Read-only identity of the existing checkout. Preserve its actual branch,
# refs and remote configuration; never replace a dirty or unrelated checkout.
checkout_identity() {
  local origin_url head ref config_digest refs_digest root_path
  if [[ ! -e "$CHECKOUT_DIR" && ! -L "$CHECKOUT_DIR" ]]; then
    printf 'absent\n'
    return
  fi
  if [[ -L "$CHECKOUT_DIR" || ! -d "$CHECKOUT_DIR/.git" || -L "$CHECKOUT_DIR/.git" ]]; then
    echo "RegionHop source path is not a standalone Git checkout." >&2
    return 1
  fi
  root_path=$(git -C "$CHECKOUT_DIR" rev-parse --show-toplevel) || return 1
  [[ "$root_path" -ef "$CHECKOUT_DIR" ]] || { echo "Source checkout uses a different work tree." >&2; return 1; }
  origin_url=$(git -C "$CHECKOUT_DIR" remote get-url origin) || return 1
  case "$origin_url" in
    "$REPO_URL"|"https://github.com/${REPO}"|https://github.com/freeb5d/regionhop.git|https://github.com/freeb5d/regionhop) ;;
    *) echo "Unexpected RegionHop checkout origin; reconcile the configured remote." >&2; return 1 ;;
  esac
  verify_clean_release_tree "$CHECKOUT_DIR" || return 1
  head=$(git -C "$CHECKOUT_DIR" rev-parse HEAD) || return 1
  ref=$(git -C "$CHECKOUT_DIR" symbolic-ref -q HEAD || printf 'detached')
  config_digest=$(sha256sum < "$CHECKOUT_DIR/.git/config") || return 1
  refs_digest=$(git -C "$CHECKOUT_DIR" for-each-ref --format='%(refname) %(objectname)' | sha256sum) || return 1
  printf '%s\n' "$head" "$ref" "$config_digest" "$refs_digest"
}

new_source_stage() {
  # Same parent filesystem as the installed checkout so activation is a
  # directory rename, not a cross-device copy with partial deletion.
  mktemp -d "$(dirname "$CHECKOUT_DIR")/.regionhop-release.XXXXXX"
}

# A remote Git tag alone is not a published release. The anonymous
# GitHub releases/tags endpoint only exposes published releases; require
# it even when the architecture will build from source rather than assets.
fetch_published_release() {
  local tag="$1" checkout="$2"
  if [[ ! "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-ach\.[1-9][0-9]*)?$ ]]; then
    echo "Invalid RegionHop release tag." >&2
    return 1
  fi
  if ! curl -fsSL "https://api.github.com/repos/${REPO}/releases/tags/${tag}" -o /dev/null; then
    echo "Cannot verify published RegionHop release $tag; installed release unchanged." >&2
    return 1
  fi
  git -C "$checkout" fetch --depth 1 --no-tags "$REPO_URL" "refs/tags/$tag" || return 1
  git -C "$checkout" rev-parse --verify 'FETCH_HEAD^{commit}'
}

prepare_release_checkout() {
  local tag="$1" stage="$2" expected_head="${3:-}" identity selected_version commit
  identity=$(checkout_identity) || return 1
  printf '%s\n' "$identity" > "$stage/original.identity" || return 1
  mkdir "$stage/source" || return 1
  if [[ "$identity" != absent ]]; then
    # Copy the Git metadata too: local branches, refs and non-origin
    # remotes are retained on success, and the old directory is untouched.
    cp -a "$CHECKOUT_DIR/." "$stage/source/" || return 1
  else
    git init -q "$stage/source" &&
      git -C "$stage/source" remote add origin "$REPO_URL" || return 1
  fi
  commit=$(fetch_published_release "$tag" "$stage/source") || return 1
  # A reinstall explicitly selected from the persistent checkout must
  # identify that exact release, not just share its VERSION string.
  if [[ -n "$expected_head" && "$commit" != "$expected_head" ]]; then
    echo "Local checkout is not the selected published release; use Update to select a published version." >&2
    return 1
  fi
  selected_version=$(git -C "$stage/source" show "$commit:VERSION" | tr -d ' \t\r\n') || return 1
  if [[ "v$selected_version" != "$tag" ]]; then
    echo "Release tag and VERSION disagree; refusing to install mismatched source." >&2
    return 1
  fi
  git -C "$stage/source" -c core.worktree="$stage/source" -c core.hooksPath=/dev/null checkout --detach --quiet "$commit" &&
    git -C "$stage/source" remote set-url origin "$REPO_URL" || return 1
  printf '%s\n' "$tag" "$commit" > "$stage/release.identity" || return 1
  verify_source_stage "$stage" "$tag" || return 1
  SRC_DIR="$stage/source"
}

verify_source_stage() {
  local stage="$1" tag="${2:-}" current head version origin root_path
  local -a selected
  [[ -n "$stage" && -d "$stage/source/.git" && -f "$stage/original.identity" && -f "$stage/release.identity" ]] || {
    echo "A qualified published release source stage is required." >&2
    return 1
  }
  current=$(checkout_identity) || return 1
  if [[ "$current" != "$(cat "$stage/original.identity")" ]]; then
    echo "Installed checkout changed since release selection; select the release again." >&2
    return 1
  fi
  mapfile -t selected < "$stage/release.identity" || return 1
  [[ ${#selected[@]} == 2 ]] || return 1
  if [[ -n "$tag" && "$tag" != "${selected[0]}" ]]; then
    echo "Requested release does not match the selected source stage." >&2
    return 1
  fi
  root_path=$(git -C "$stage/source" rev-parse --show-toplevel) || return 1
  [[ "$root_path" -ef "$stage/source" ]] || { echo "Selected release uses a different work tree." >&2; return 1; }
  verify_clean_release_tree "$stage/source" || return 1
  head=$(git -C "$stage/source" rev-parse HEAD) || return 1
  origin=$(git -C "$stage/source" remote get-url origin) || return 1
  version=$(tr -d ' \t\r\n' < "$stage/source/VERSION") || return 1
  if [[ "$head" != "${selected[1]}" || "$origin" != "$REPO_URL" || "v$version" != "${selected[0]}" ]]; then
    echo "Selected release source is modified or no longer matches its qualified identity." >&2
    return 1
  fi
}

# The bootstrap menu may remain open while the selected release changes.
# Recheck the current public release/tag before executing its staged script.
refresh_release_selection() {
  local stage="$1" tag="$2" commit
  verify_source_stage "$stage" "$tag" || return 1
  commit=$(fetch_published_release "$tag" "$stage/source") || return 1
  if [[ "$commit" != "$(git -C "$stage/source" rev-parse HEAD)" ]]; then
    echo "Published release identity changed; select the release again." >&2
    return 1
  fi
}

activate_release_source() {
  local stage="$1"
  [[ -n "$stage" ]] || return 0
  verify_source_stage "$stage" || return 1
  if [[ -e "$CHECKOUT_DIR" ]]; then
    mv -T -- "$CHECKOUT_DIR" "$stage/previous" || return 1
  fi
  if ! mv -T -- "$stage/source" "$CHECKOUT_DIR"; then
    if [[ -d "$stage/previous" ]] && ! mv -T -- "$stage/previous" "$CHECKOUT_DIR"; then
      echo "Source checkout rollback incomplete; retained previous checkout at $stage/previous." >&2
    fi
    return 1
  fi
  SRC_DIR="$CHECKOUT_DIR"
}

finish_source_stage() {
  local stage="$1" rc="$2"
  [[ -n "$stage" ]] || return 0
  if [[ "$rc" != 0 && -d "$stage/previous" ]]; then
    echo "Retained source checkout recovery at $stage/previous." >&2
    return 0
  fi
  rm -rf -- "$stage"
}

MENU_SOURCE_STAGE=""
resolve_source() {
  local candidate tag
  candidate="$(cd "$(dirname "${BASH_SOURCE[0]}")" 2>/dev/null && pwd || true)"
  if [[ -n "$candidate" && -d "$candidate/systemd" && -d "$candidate/panel" ]]; then
    SRC_DIR="$candidate"
    return 0
  fi
  if ! command -v git &>/dev/null; then
    case "$PKG_MGR" in
      apt) apt-get update -y && apt-get install -y --no-install-recommends git ca-certificates ;;
      dnf) dnf install -y git ca-certificates ;;
      pacman) pacman -Sy --noconfirm git ca-certificates ;;
    esac
  fi
  tag=$(latest_release_tag)
  if [[ -z "$tag" ]]; then
    echo "No published RegionHop release available from $REPO." >&2
    return 1
  fi
  MENU_SOURCE_STAGE=$(new_source_stage) || return 1
  if ! (lock_update && prepare_release_checkout "$tag" "$MENU_SOURCE_STAGE"); then
    finish_source_stage "$MENU_SOURCE_STAGE" 1
    return 1
  fi
  SRC_DIR="$MENU_SOURCE_STAGE/source"
}

ensure_user() {
  if ! id "$SERVICE_USER" &>/dev/null; then
    # nologin's path varies by distro (/usr/sbin on Debian, /sbin or
    # /usr/sbin on Fedora, /usr/bin on Arch) and root's PATH doesn't always
    # include sbin dirs, so check the concrete candidates directly instead
    # of relying on `command -v`.
    local nologin_shell=/bin/false
    for candidate in /usr/sbin/nologin /sbin/nologin /usr/bin/nologin; do
      [[ -x "$candidate" ]] && { nologin_shell="$candidate"; break; }
    done
    useradd --system --no-create-home --shell "$nologin_shell" "$SERVICE_USER"
  fi
  # Lets the panel (running as this unprivileged user) read `journalctl -u
  # psi-tunnel@<name>` for the Logs page — without this, journalctl refuses
  # with "No journal files were opened due to insufficient permissions."
  usermod -aG systemd-journal "$SERVICE_USER"
  ensure_path_prefix
  fix_prefix_ownership
}

setup_sudo_control() {
  # The panel runs `sudo -n systemctl {enable --now|disable --now|restart}`
  # (and, for the Update button, sudo -n <self-update.sh>) as the
  # unprivileged psipanel user — grant that via a narrowly-scoped NOPASSWD
  # sudoers rule instead of polkit: polkit's JS rules.d format and default
  # authorization behavior differ enough across systemd/polkit versions
  # that a rule which works on one server silently no-ops on another
  # ("Interactive authentication required."); sudoers' command-matching
  # semantics are stable everywhere.
  #
  # Each location's exact unit name is enumerated in the sudoers rule
  # rather than matched with a psi-tunnel@* wildcard — some sudo builds
  # are compiled with --disable-wildcards and reject ANY wildcard in a
  # Cmnd_Alias as a hard syntax error, which silently broke every
  # tunnel-control action on those builds (the whole rule failed
  # validation and visudo refused to install it at all, with no obvious
  # symptom beyond "tunnels never connect" and empty journals for units
  # that were never actually started). install_sudoers_refresh_script
  # writes the script that does the actual enumeration/regeneration; it's
  # run once here for the initial install, and the panel itself re-runs it
  # via that same sudo NOPASSWD rule whenever a location is added or
  # removed (see refreshSudoersRule in panel/systemctl.go), so the
  # allowlist always matches the current registry.

  # Remove a stale polkit rule from earlier regionhop versions, if present.
  rm -f /etc/polkit-1/rules.d/49-regionhop.rules

  install_self_update_script
  install_sudoers_refresh_script
  install_cert_script
  "$ADMIN_DIR/refresh-sudoers.sh"
}

install_sudoers_refresh_script() {
  # Root-owned, mode 0700 for the same reason self-update.sh is (see its
  # own comment above): psipanel must never be able to alter what a
  # sudo-triggered script actually does. The heredoc is fully quoted (no
  # variable expansion at generation time) and the handful of install-time
  # constants are substituted afterward via sed, to keep the generated
  # script's own runtime variables (which must stay literal) unambiguous.
  mkdir -p "$ADMIN_DIR"
  chown root:root "$ADMIN_DIR"
  chmod 0700 "$ADMIN_DIR"
  local systemctl_path
  systemctl_path=$(command -v systemctl)
  cat > "$ADMIN_DIR/refresh-sudoers.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
REGISTRY="__REGISTRY__"
PANEL="__PANEL__"
SYSTEMCTL="__SYSTEMCTL__"
ADMIN_DIR="__ADMIN_DIR__"
SERVICE_USER="__SERVICE_USER__"
SUDOERS_FILE=/etc/sudoers.d/regionhop-psipanel

plan=$("$PANEL" -registry-plan "$REGISTRY")
names=()
while IFS= read -r n; do
  [[ -n "$n" ]] && names+=("$n")
done < <(printf '%s\n' "$plan" | awk 'NF {print $1}' | sort -u)
# sudoers doesn't allow an empty Cmnd_Alias; "_none_" contains characters
# validName() never allows in a real location name, so it can never
# collide with one and is purely a placeholder for "no locations yet".
[[ ${#names[@]} -eq 0 ]] && names=("_none_")

enable_cmds="" disable_cmds="" restart_cmds="" pause_cmds="" resume_cmds="" restore_cmds=""
for n in "${names[@]}"; do
  enable_cmds+="${enable_cmds:+, }$SYSTEMCTL enable --now psi-tunnel@${n}.service"
  disable_cmds+="${disable_cmds:+, }$SYSTEMCTL disable --now psi-tunnel@${n}.service"
  restart_cmds+="${restart_cmds:+, }$SYSTEMCTL restart psi-tunnel@${n}.service"
  pause_cmds+="${pause_cmds:+, }$SYSTEMCTL stop psi-tunnel@${n}.service"
  resume_cmds+="${resume_cmds:+, }$SYSTEMCTL start psi-tunnel@${n}.service"
  restore_cmds+="${restore_cmds:+, }$SYSTEMCTL enable psi-tunnel@${n}.service, $SYSTEMCTL disable psi-tunnel@${n}.service, $SYSTEMCTL enable --runtime psi-tunnel@${n}.service"
done

tmp=$(mktemp)
{
  echo "# Managed by regionhop -- do not edit by hand. Regenerated whenever a"
  echo "# location is added or removed, and on every install/update. Enumerates"
  echo "# exact unit names instead of psi-tunnel@* -- some sudo builds reject a"
  echo "# wildcarded Cmnd_Alias outright as a syntax error."
  echo "Cmnd_Alias REGIONHOP_TUNNEL_ENABLE = $enable_cmds"
  echo "Cmnd_Alias REGIONHOP_TUNNEL_DISABLE = $disable_cmds"
  echo "Cmnd_Alias REGIONHOP_TUNNEL_RESTART = $restart_cmds"
  echo "Cmnd_Alias REGIONHOP_TUNNEL_PAUSE = $pause_cmds"
  echo "Cmnd_Alias REGIONHOP_TUNNEL_RESUME = $resume_cmds"
  echo "Cmnd_Alias REGIONHOP_TUNNEL_RESTORE = $restore_cmds"
  echo "Cmnd_Alias REGIONHOP_PANEL_RESTART = $SYSTEMCTL restart psi-panel"
  echo "Cmnd_Alias REGIONHOP_SELF_UPDATE = $ADMIN_DIR/self-update.sh"
  echo "Cmnd_Alias REGIONHOP_SUDOERS_REFRESH = $ADMIN_DIR/refresh-sudoers.sh"
  echo "Cmnd_Alias REGIONHOP_CERT = $ADMIN_DIR/install-cert.sh *"
  echo "Cmnd_Alias REGIONHOP_UPSTREAM = $SYSTEMCTL enable --now regionhop-upstream.service, $SYSTEMCTL disable --now regionhop-upstream.service, $SYSTEMCTL restart regionhop-upstream.service, $SYSTEMCTL stop regionhop-upstream.service, $SYSTEMCTL start regionhop-upstream.service, $SYSTEMCTL enable regionhop-upstream.service, $SYSTEMCTL disable regionhop-upstream.service, $SYSTEMCTL enable --runtime regionhop-upstream.service"
  echo "$SERVICE_USER ALL=(root) NOPASSWD: REGIONHOP_TUNNEL_ENABLE, REGIONHOP_TUNNEL_DISABLE, REGIONHOP_TUNNEL_RESTART, REGIONHOP_TUNNEL_PAUSE, REGIONHOP_TUNNEL_RESUME, REGIONHOP_TUNNEL_RESTORE, REGIONHOP_PANEL_RESTART, REGIONHOP_SELF_UPDATE, REGIONHOP_SUDOERS_REFRESH, REGIONHOP_CERT, REGIONHOP_UPSTREAM"
} > "$tmp"

if visudo -c -f "$tmp" &>/dev/null; then
  install -m 0440 -o root -g root "$tmp" "$SUDOERS_FILE"
else
  echo "regionhop: regenerated sudoers rule failed validation, not installing it" >&2
  visudo -c -f "$tmp" >&2 || true
  rm -f "$tmp"
  exit 1
fi
rm -f "$tmp"

# Keep the per-location SOCKS firewall rules in step with the registry too
# (sync-firewall.sh is installed by setup_firewall; absent on very old setups).
if [[ -x "$ADMIN_DIR/sync-firewall.sh" ]]; then "$ADMIN_DIR/sync-firewall.sh"; fi
EOF
  sed -i \
    -e "s#__REGISTRY__#$REGISTRY#" \
    -e "s#__PANEL__#$PREFIX/panel/psi-panel#" \
    -e "s#__SYSTEMCTL__#$systemctl_path#" \
    -e "s#__ADMIN_DIR__#$ADMIN_DIR#" \
    -e "s#__SERVICE_USER__#$SERVICE_USER#" \
    "$ADMIN_DIR/refresh-sudoers.sh"
  chown root:root "$ADMIN_DIR/refresh-sudoers.sh"
  chmod 0700 "$ADMIN_DIR/refresh-sudoers.sh"
}

# Root helper behind the panel's "Enable SSL" setting. psipanel may run it
# (exact path, via sudo) with a certificate file and a key file. It only
# accepts a PEM certificate chain plus a matching unencrypted private key,
# and copies re-validated content into the panel's data directory, so it
# can't be used to read arbitrary root files.
install_cert_script() {
  mkdir -p "$ADMIN_DIR"
  chown root:root "$ADMIN_DIR"
  chmod 0700 "$ADMIN_DIR"
  cat > "$ADMIN_DIR/install-cert.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
DEST="__PREFIX__/data/ssl"
SERVICE_USER="__SERVICE_USER__"
fail() { echo "$*" >&2; exit 1; }
[[ $# -eq 2 ]] || fail "usage: install-cert.sh CERT KEY"
command -v openssl >/dev/null || fail "openssl is not installed on this server"
cert=$(readlink -f -- "$1" 2>/dev/null || true)
key=$(readlink -f -- "$2" 2>/dev/null || true)
[[ -f "$cert" ]] || fail "certificate file not found: $1"
[[ -f "$key" ]] || fail "key file not found: $2"
openssl x509 -in "$cert" -noout 2>/dev/null || fail "$1 is not a PEM certificate"
openssl pkey -in "$key" -noout -passin pass: 2>/dev/null || fail "$2 is not an unencrypted PEM private key"
[[ "$(openssl x509 -in "$cert" -noout -pubkey | openssl sha256)" == "$(openssl pkey -in "$key" -pubout -passin pass: | openssl sha256)" ]] \
  || fail "the certificate and the key do not belong together"
openssl x509 -in "$cert" -noout -checkend 0 >/dev/null || fail "the certificate has expired"
install -d -m 0700 -o "$SERVICE_USER" -g "$SERVICE_USER" "$DEST"
tmpk=$(mktemp "$DEST/key.XXXXXX"); tmpc=$(mktemp "$DEST/cert.XXXXXX")
trap 'rm -f "$tmpk" "$tmpc"' EXIT
openssl pkey -in "$key" -out "$tmpk" -passin pass:
# Copy only well-formed certificate blocks; anything else in the file
# (stray text, other keys) makes the whole file be refused.
awk '
  /^-----BEGIN CERTIFICATE-----\r?$/ { if (inb) bad = 1; inb = 1; sub(/\r$/, ""); print; next }
  /^-----END CERTIFICATE-----\r?$/   { if (!inb) bad = 1; inb = 0; n++; sub(/\r$/, ""); print; next }
  inb && /^[A-Za-z0-9+\/=]+\r?$/      { sub(/\r$/, ""); print; next }
  /^[ \t\r]*$/                        { next }
  { bad = 1 }
  END { if (bad || inb || n == 0) exit 1 }
' "$cert" > "$tmpc" || fail "$1 contains more than certificates"
openssl x509 -in "$tmpc" -noout 2>/dev/null || fail "$1 is not a valid certificate chain"
chown "$SERVICE_USER:$SERVICE_USER" "$tmpk" "$tmpc"
chmod 0600 "$tmpk" "$tmpc"
mv -f "$tmpk" "$DEST/key.pem"
mv -f "$tmpc" "$DEST/cert.pem"
openssl x509 -in "$cert" -noout -subject -enddate
EOF
  sed -i -e "s#__PREFIX__#$PREFIX#" -e "s#__SERVICE_USER__#$SERVICE_USER#" "$ADMIN_DIR/install-cert.sh"
  chown root:root "$ADMIN_DIR/install-cert.sh"
  chmod 0700 "$ADMIN_DIR/install-cert.sh"
}

install_self_update_script() {
  # Fixed-content, root-owned script the panel is allowed to trigger via
  # sudo (no arguments, exact path — the whole point of scoping it this
  # narrowly in sudoers). It just re-runs the same update flow `psictl
  # update` already uses over SSH; the panel's "Update now" button is not a
  # separate/wider privilege surface than that.
  #
  # This MUST live outside $PREFIX: ensure_dirs() recursively chowns all of
  # $PREFIX to the unprivileged psipanel user, and Unix delete/replace
  # permission is governed by the *directory's* write bit, not the file's —
  # so a root-owned, mode-0700 script sitting inside a psipanel-owned
  # directory can still be deleted and recreated by psipanel with arbitrary
  # content, which sudo would then run as root unchanged (sudoers matches
  # by path, not by the file it pointed to when the rule was written). A
  # dedicated, root-owned, mode-0700 directory that psipanel can't even
  # list or enter is what actually keeps this scoped.
  mkdir -p "$ADMIN_DIR"
  chown root:root "$ADMIN_DIR"
  chmod 0700 "$ADMIN_DIR"
  # Clean up the old, vulnerable location from earlier regionhop versions
  # (it lived inside psipanel-owned $PREFIX/panel/ — see the comment below).
  rm -f "$PREFIX/panel/self-update.sh"
  # Use the installed release's bootstrap, not executable code fetched from
  # a mutable branch by a privileged helper. Replace atomically because the
  # existing bootstrap may be running during an update.
  local bootstrap
  bootstrap=$(mktemp "$ADMIN_DIR/update-bootstrap.XXXXXX")
  install -m 0700 -o root -g root "$SRC_DIR/install.sh" "$bootstrap"
  mv -f "$bootstrap" "$ADMIN_DIR/update-bootstrap.sh"
  cat > "$ADMIN_DIR/self-update.sh" <<EOF
#!/usr/bin/env bash
set -euo pipefail
exec systemctl start --no-block regionhop-update.service
EOF
  chown root:root "$ADMIN_DIR/self-update.sh"
  chmod 0700 "$ADMIN_DIR/self-update.sh"
}

ensure_dirs() {
  mkdir -p "$PREFIX"/{core,configs,data,panel}
  fix_prefix_ownership
}

# Ownership model for everything under $PREFIX, and the retrofit path for
# installs created before this scheme existed:
#   $PREFIX, $PREFIX/core, $PREFIX/panel   root:root, 0755 — psipanel can
#     read/execute (ConsoleClient, the psi-panel binary) but never write, so
#     it can't replace either binary out from under a later `sudo` call or a
#     root-run installer command (see set_panel_password below and the
#     self-update.sh comment above — same bug class, this is the general
#     form of that fix: nothing root directly executes, or a NOPASSWD sudo
#     rule points at, may live in a directory the unprivileged panel process
#     can write to).
#   $PANEL_ENV                              root:root, 0600 — systemd reads
#     EnvironmentFile= as root before dropping to User=psipanel, so the
#     panel process itself never needs to read this file directly.
#   $PREFIX/configs, $PREFIX/data           psipanel:psipanel — the running
#     panel legitimately writes here at runtime (tunnel configs, the
#     registry, your pasted Psiphon deployment config).
fix_prefix_ownership() {
  [[ -d "$PREFIX" ]] || return 0
  chown root:root "$PREFIX" "$PREFIX/core" "$PREFIX/panel" 2>/dev/null || true
  chmod 0755 "$PREFIX" "$PREFIX/core" "$PREFIX/panel" 2>/dev/null || true
  [[ -f "$PREFIX/core/ConsoleClient" ]] && { chown root:root "$PREFIX/core/ConsoleClient"; chmod 0755 "$PREFIX/core/ConsoleClient"; }
  [[ -f "$PREFIX/core/xray" ]] && { chown root:root "$PREFIX/core/xray"; chmod 0755 "$PREFIX/core/xray"; }
  [[ -f "$PREFIX/core/hola-proxy" ]] && { chown root:root "$PREFIX/core/hola-proxy"; chmod 0755 "$PREFIX/core/hola-proxy"; }
  [[ -f "$PREFIX/panel/psi-panel" ]] && { chown root:root "$PREFIX/panel/psi-panel"; chmod 0755 "$PREFIX/panel/psi-panel"; }
  [[ -f "$PANEL_ENV" ]] && { chown root:root "$PANEL_ENV"; chmod 0600 "$PANEL_ENV"; }
  mkdir -p "$PREFIX/configs" "$PREFIX/data"
  chown -R "$SERVICE_USER:$SERVICE_USER" "$PREFIX/configs" "$PREFIX/data"
  # Migrate extra-config.json out of the now-root-owned panel/ dir from
  # earlier regionhop versions, into data/ where the panel can still write
  # it at runtime.
  if [[ -f "$PREFIX/panel/extra-config.json" ]]; then
    mv -f "$PREFIX/panel/extra-config.json" "$PREFIX/data/extra-config.json"
    chown "$SERVICE_USER:$SERVICE_USER" "$PREFIX/data/extra-config.json"
  fi
}

# detect_arch maps `uname -m` to the suffix used in this repo's release
# bundle filenames (regionhop-linux-<suffix>.tar.gz). uname is universal
# across every Linux distro, unlike Debian-specific `dpkg
# --print-architecture`. Echoes nothing (and returns non-zero) for anything
# we don't prebuild for, so callers fall back to building from source
# instead of trying to download a bundle that doesn't exist.
detect_arch() {
  case "$(uname -m)" in
    x86_64) echo "amd64" ;;
    aarch64) echo "arm64" ;;
    armv7l) echo "armv7" ;;
    *) return 1 ;;
  esac
}

# Verify one exact file against a checksum manifest. Never pass arbitrary
# manifest paths to sha256sum.
verify_release_file() {
  local manifest="$1" file="$2" name digest
  name=$(basename "$file")
  digest=$(awk -v name="$name" '$2 == name && length($1) == 64 && $1 ~ /^[a-fA-F0-9]+$/ {print $1}' "$manifest") || return 1
  [[ "$digest" =~ ^[a-fA-F0-9]{64}$ ]] || return 1
  printf '%s  %s\n' "$digest" "$name" | (cd "$(dirname "$file")" && sha256sum --strict -c -)
}

# A source fallback uses the pinned Go toolchain without replacing the host's
# Go installation. An operator's existing exact version can be reused.
ensure_go() {
  local stage="$1" goarch archive
  if command -v go &>/dev/null && [[ "$(go env GOVERSION)" == "go$GO_VERSION" ]]; then
    return 0
  fi
  case "$(uname -m)" in
    x86_64) goarch=amd64 ;;
    i?86) goarch=386 ;;
    aarch64) goarch=arm64 ;;
    armv*l) goarch=armv6l ;;
    loongarch64) goarch=loong64 ;;
    ppc64|ppc64le|s390x|riscv64|mips|mipsle|mips64|mips64le) goarch=$(uname -m) ;;
    *) echo "Provide Go $GO_VERSION for $(uname -m) to build from source." >&2; return 1 ;;
  esac
  archive="$stage/go$GO_VERSION.linux-$goarch.tar.gz"
  echo "Fetching isolated Go $GO_VERSION toolchain..."
  curl -fsSL "https://go.dev/dl/$(basename "$archive")" -o "$archive" &&
    verify_release_file "$SRC_DIR/release/go.sha256" "$archive" &&
    tar -xzf "$archive" -C "$stage" || return 1
  export PATH="$stage/go/bin:$PATH"
  [[ "$(go env GOVERSION)" == "go$GO_VERSION" ]]
}

install_packages() {
  case "$PKG_MGR" in
    apt)
      apt-get update -y
      apt-get install -y --no-install-recommends git curl ca-certificates iptables sudo iproute2
      ;;
    dnf)
      dnf install -y git curl ca-certificates iptables sudo iproute
      ;;
    pacman)
      pacman -Sy --noconfirm git curl ca-certificates iptables sudo iproute2
      ;;
  esac
}

repo_version() {
  # Version string for this checkout (from VERSION file), used to stamp the
  # panel binary and to compare against GitHub's latest release.
  if [[ -f "$SRC_DIR/VERSION" ]]; then
    tr -d ' \t\n\r' < "$SRC_DIR/VERSION"
  else
    echo "0.0.0"
  fi
}

latest_release_tag() {
  # Prints e.g. "v1.1.0", empty on failure. Requires curl.
  curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" 2>/dev/null \
    | grep -o '"tag_name": *"[^"]*"' | head -1 | sed -E 's/.*"([^"]+)"$/\1/'
}

# Match both source and dependency identities, not merely a version label.
release_build_info() {
  local commit
  commit=$(git -C "$SRC_DIR" rev-parse HEAD) || return 1
  printf '%s\n' "$(repo_version)" "$commit" "$PSIPHON_COMMIT" "$XRAY_TAG" "$XRAY_COMMIT" "$HOLA_COMMIT"
}

# A supported architecture must have a verified published bundle. An
# unavailable or corrupt asset is a failed release, not a source-build signal.
download_release_bundle() {
  local tag="$1" arch="$2" stage="$3" archive url member
  archive="regionhop-linux-$arch.tar.gz"
  url="https://github.com/${REPO}/releases/download/${tag}"
  curl -fsSL "$url/SHA256SUMS" -o "$stage/SHA256SUMS" &&
    curl -fsSL "$url/$archive" -o "$stage/$archive" &&
    verify_release_file "$stage/SHA256SUMS" "$stage/$archive" || return 1
  local -a members=(psi-panel ConsoleClient xray core-version.txt build-info.txt regionhop-license.txt psiphon-license.txt xray-license.txt hola-proxy hola-proxy-license.txt)
  # Only the expected files are accepted. Extract to individually opened
  # regular files instead of letting tar create archive-controlled paths.
  local actual expected
  actual=$(tar -tzf "$stage/$archive" | LC_ALL=C sort) || return 1
  expected=$(printf '%s\n' "${members[@]}" | LC_ALL=C sort)
  [[ "$actual" == "$expected" ]] || return 1
  for member in "${members[@]}"; do
    tar -xOzf "$stage/$archive" "$member" > "$stage/$member" || return 1
    [[ -s "$stage/$member" ]] || return 1
  done
  release_build_info > "$stage/expected-build-info" || return 1
  cmp -s "$stage/expected-build-info" "$stage/build-info.txt" &&
    [[ "$(cat "$stage/core-version.txt")" == "$PSIPHON_COMMIT" ]]
}

fetch_exact_source() {
  local repo="$1" commit="$2" dest="$3"
  git init -q "$dest" &&
    git -C "$dest" fetch --depth 1 --no-tags "$repo" "$commit" &&
    git -C "$dest" checkout -q --detach FETCH_HEAD &&
    [[ "$(git -C "$dest" rev-parse HEAD)" == "$commit" ]]
}

build_release_from_source() (
  local stage="$1"
  # A systemd-launched root updater may have no HOME or GOPATH.
  # Keep build state inside the private release stage, not the host's cache.
  export GOTOOLCHAIN=local CGO_ENABLED=0
  export GOPATH="$stage/gopath" GOCACHE="$stage/gocache"
  # Keep compiler work and temporary files off a potentially small /tmp tmpfs.
  mkdir -p "$stage/tmp" || return 1
  export TMPDIR="$stage/tmp" GOTMPDIR="$stage/tmp"
  ensure_go "$stage" || return 1
  fetch_exact_source https://github.com/Psiphon-Labs/psiphon-tunnel-core.git "$PSIPHON_COMMIT" "$stage/psiphon" &&
    fetch_exact_source https://github.com/XTLS/Xray-core.git "$XRAY_COMMIT" "$stage/xray-source" &&
    fetch_exact_source https://github.com/snawoot-proxies-forks/hola-proxy.git "$HOLA_COMMIT" "$stage/hola-source" || return 1
  bash "$SRC_DIR/release/apply-core-patches.sh" "$stage/psiphon" || return 1
  (cd "$stage/psiphon/ConsoleClient" && go build -mod=vendor -trimpath -o "$stage/ConsoleClient" .) &&
    (cd "$stage/xray-source" && go build -mod=readonly -trimpath -o "$stage/xray" ./main) &&
    (cd "$stage/hola-source" && go build -mod=readonly -trimpath -buildvcs=false -ldflags "-s -w -X main.version=$HOLA_COMMIT" -o "$stage/hola-proxy" .) &&
    (cd "$SRC_DIR/panel" && go build -mod=readonly -trimpath -ldflags "-X main.CurrentVersion=$(repo_version)" -o "$stage/psi-panel" .) || return 1
  printf '%s\n' "$PSIPHON_COMMIT" > "$stage/core-version.txt" &&
    release_build_info > "$stage/build-info.txt" &&
    cp "$SRC_DIR/LICENSE" "$stage/regionhop-license.txt" &&
    cp "$stage/psiphon/LICENSE" "$stage/psiphon-license.txt" &&
    cp "$stage/xray-source/LICENSE" "$stage/xray-license.txt" &&
    cp "$stage/hola-source/LICENSE" "$stage/hola-proxy-license.txt"
)

# Download Aether directly from upstream. Static builds avoid a host libc
# dependency. Both the archive and extracted executable are pinned in the
# reviewed RegionHop source. Never run the downloaded program as root.
stage_aether() {
  local stage="$1" arch="$2" name manifest work archive
  case "$arch" in
    amd64) name=aether-linux-x86_64-musl ;;
    arm64) name=aether-linux-aarch64-musl ;;
    armv7) name=aether-linux-armv7-musl ;;
    *) return 1 ;;
  esac
  manifest="$SRC_DIR/release/aether.sha256"
  work="$stage/aether-input"
  archive="$work/$name.tar.gz"
  mkdir "$work" || return 1
  # Reuse a complete, pinned install even when the provider is offline.
  if [[ -f "$PREFIX/core/aether" && ! -L "$PREFIX/core/aether" &&
        -x "$PREFIX/core/aether" && -s "$PREFIX/core/aether-license.txt" &&
        -s "$PREFIX/core/aether-notices.txt" ]] &&
     cp -- "$PREFIX/core/aether" "$work/$name" &&
     verify_release_file "$manifest" "$work/$name" >/dev/null 2>&1; then
    return 0
  fi
  curl -fsSL --proto '=https' --connect-timeout 10 --max-time 120 \
    "https://github.com/CluvexStudio/Aether/releases/download/$AETHER_TAG/$name.tar.gz" -o "$archive" &&
    verify_release_file "$manifest" "$archive" &&
    tar -xOzf "$archive" aether > "$work/$name" &&
    verify_release_file "$manifest" "$work/$name" &&
    tar -xOzf "$archive" LICENSES/aether-LICENSE.txt > "$stage/aether-license.txt" &&
    tar -xOzf "$archive" LICENSES/THIRD-PARTY-NOTICES.txt > "$stage/aether-notices.txt" &&
    [[ -s "$stage/aether-license.txt" && -s "$stage/aether-notices.txt" ]] &&
    mv -- "$work/$name" "$stage/aether"
}

stage_release() {
  local stage="$1" tag arch
  # shellcheck source=release/dependencies.env
  source "$SRC_DIR/release/dependencies.env" || return 1
  tag="v$(repo_version)"
  if arch=$(detect_arch); then
    echo "Verifying published regionhop bundle ($tag, $arch)..."
    download_release_bundle "$tag" "$arch" "$stage" || {
      echo "Release bundle download, checksum or build identity verification failed; existing binaries untouched." >&2
      return 1
    }
  else
    echo "No prebuilt bundle for $(uname -m); building pinned release inputs..."
    build_release_from_source "$stage" || return 1
  fi
  if ! stage_aether "$stage" "$arch"; then
    if [[ -e "$PREFIX/core/aether" || -L "$PREFIX/core/aether" ]]; then
      echo "Cannot verify the required Aether $AETHER_TAG for $(uname -m); preserving the installed release." >&2
      return 1
    fi
    echo "WARP unavailable: could not stage Aether $AETHER_TAG for $(uname -m). Psiphon remains available. Reinstall this release to retry." >&2
  fi
}

# Atomic replacement of an individual installed file, even while the old
# executable is in use. The caller supplies only fixed installation paths.
atomic_install() {
  local src="$1" dest="$2" mode="$3" tmp
  tmp=$(mktemp "${dest}.new.XXXXXX") || return 1
  if ! install -m "$mode" -o root -g root "$src" "$tmp" || ! mv -fT "$tmp" "$dest"; then
    rm -f -- "$tmp"
    return 1
  fi
}

# Snapshot exact files (including absence) before mutating any of them.
# The enclosing stage is a private directory, never a user-supplied path.
snapshot_files() {
  local backup="$1" i=0 dest
  shift
  mkdir "$backup" || return 1
  for dest in "$@"; do
    if [[ -e "$dest" || -L "$dest" ]]; then
      cp -a -- "$dest" "$backup/$i" || return 1
    fi
    i=$((i + 1))
  done
}

restore_files() {
  local backup="$1" i=0 dest tmp failed=0
  shift
  for dest in "$@"; do
    if [[ -e "$backup/$i" || -L "$backup/$i" ]]; then
      if tmp=$(mktemp "${dest}.restore.XXXXXX"); then
        if ! rm -f -- "$tmp" || ! cp -a -- "$backup/$i" "$tmp" || ! mv -fT -- "$tmp" "$dest"; then
          rm -f -- "$tmp"
          failed=1
        fi
      else
        failed=1
      fi
    else
      rm -f -- "$dest" || failed=1
    fi
    i=$((i + 1))
  done
  return "$failed"
}

# release_destinations is the common installation layout used by the
# standalone reinstall and the complete upgrade transaction.
release_destinations() {
  destinations=("$PREFIX/panel/psi-panel" "$PREFIX/core/ConsoleClient" "$PREFIX/core/xray" "$PREFIX/core/VERSION" "$PREFIX/core/build-info.txt" "$PREFIX/core/regionhop-license.txt" "$PREFIX/core/psiphon-license.txt" "$PREFIX/core/xray-license.txt" "$PREFIX/core/hola-proxy" "$PREFIX/core/hola-proxy-license.txt"
    "$PREFIX/core/aether-license.txt" "$PREFIX/core/aether-notices.txt" "$PREFIX/core/aether")
}

install_release_files() {
  local stage="$1" i mode
  local -a files=(psi-panel ConsoleClient xray core-version.txt build-info.txt regionhop-license.txt psiphon-license.txt xray-license.txt hola-proxy hola-proxy-license.txt) destinations
  release_destinations
  if [[ -s "$stage/aether" ]]; then
    files+=(aether-license.txt aether-notices.txt aether)
  fi
  for i in "${!files[@]}"; do
    mode=0644
    [[ $i -lt 3 || ${files[$i]} == aether || ${files[$i]} == hola-proxy ]] && mode=0755
    atomic_install "$stage/${files[$i]}" "${destinations[$i]}" "$mode" || return 1
  done
}

activate_release() {
  local stage="$1"
  local -a destinations
  release_destinations
  snapshot_files "$stage/previous" "${destinations[@]}" || return 1
  if ! install_release_files "$stage"; then
    echo "Binary installation failed; restoring previous binaries and metadata." >&2
    if ! restore_files "$stage/previous" "${destinations[@]}"; then
      echo "Binary rollback incomplete; retained recovery files: $stage/previous" >&2
      return 2
    fi
    return 1
  fi
}

install_release() {
  local stage rc=0
  ensure_admin_dir || return 1
  stage=$(mktemp -d "$ADMIN_DIR/install.XXXXXX") || return 1
  if ! stage_release "$stage"; then
    rm -rf -- "$stage"
    return 1
  fi
  activate_release "$stage" || rc=$?
  if [[ "$rc" != 2 ]]; then rm -rf -- "$stage"; fi
  return "$rc"
}

mark_installed_version() {
  local tmp
  tmp=$(mktemp "$PREFIX/.version.XXXXXX") || return 1
  printf '%s\n' "$(repo_version)" > "$tmp" &&
    atomic_install "$tmp" "$VERSION_FILE" 0644 || { rm -f -- "$tmp"; return 1; }
  rm -f -- "$tmp"
}

install_units() {
  cp "$SRC_DIR/systemd/psi-tunnel@.service" /etc/systemd/system/
  cp "$SRC_DIR/systemd/psi-panel.service" /etc/systemd/system/
  cp "$SRC_DIR/systemd/regionhop-upstream.service" /etc/systemd/system/
  cp "$SRC_DIR/systemd/regionhop-update.service" /etc/systemd/system/
  systemctl daemon-reload
  # The upgrade transaction handles its pre-existing active service once.
  if [[ "${1:-}" != upgrade ]] && systemctl is-enabled --quiet regionhop-upstream.service 2>/dev/null; then
    systemctl restart regionhop-upstream.service
  fi
  remove_healthcheck
}

# The traffic liveness probe (healthcheck.sh + psi-healthcheck.service/timer)
# shipped in v1.8.0-v1.8.4 and was removed by user request (unwanted CPU
# use, feature not needed). This tears it down on any server that installed
# one of those versions -- called from install_units so a plain `psictl
# update` actually stops it, not just skips installing it on new servers.
# Safe to call unconditionally: every step is a no-op if nothing is present.
remove_healthcheck() {
  systemctl disable --now psi-healthcheck.timer 2>/dev/null || true
  systemctl disable --now psi-healthcheck.service 2>/dev/null || true
  rm -f /etc/systemd/system/psi-healthcheck.service /etc/systemd/system/psi-healthcheck.timer
  systemctl daemon-reload
  rm -f "$PREFIX/healthcheck.sh" "$PREFIX/data/health.json"
}

# Report managed port collisions with other processes without changing
# their listeners or firewall rules. Existing ports stay assigned; the
# operator can edit the location to choose another free port.
warn_port_conflicts() {
  local plan name port access cidrs holder pid
  plan=$("$PREFIX/panel/psi-panel" -registry-plan "$REGISTRY") || return 1
  while read -r name port access cidrs; do
    [[ -n "$name" ]] || continue
    holder=$(ss -H -ltnp "sport = :$port") || return 1
    [[ -n "$holder" ]] || continue
    pid=$(systemctl show -p MainPID --value "psi-tunnel@$name.service") || return 1
    if [[ "$pid" == 0 || -z "$pid" ]] || grep -vqF "pid=$pid," <<<"$holder"; then
      echo "WARNING: location '$name' port $port is held by another process; edit the location to choose a free port." >&2
    fi
  done <<<"$plan"
}

setup_firewall() {
  # Native listener policy is the primary guard. This narrow per-port chain
  # additionally drops disallowed peers without overriding other host rules.
  for tool in iptables iptables-restore ss flock; do command -v "$tool" >/dev/null || return 1; done
  # Remove exact old range-wide rules installed by legacy RegionHop.
  while iptables -D INPUT -p tcp --dport 19000:19999 -j DROP 2>/dev/null; do :; done
  while iptables -D INPUT ! -i lo -p tcp --dport 19000:19999 -j DROP 2>/dev/null; do :; done
  command -v ufw &>/dev/null && ufw delete deny in proto tcp from any to any port 19000:19999 2>/dev/null || true

  mkdir -p "$ADMIN_DIR"
  chown root:root "$ADMIN_DIR"
  chmod 0700 "$ADMIN_DIR"
  cat > "$ADMIN_DIR/sync-firewall.sh" <<'EOF'
#!/usr/bin/env bash
# Root-owned. The plan is generated by the installed binary and contains
# validated IDs, numeric ports, access modes and canonical prefixes only.
set -euo pipefail
REGISTRY="__REGISTRY__"
PANEL="__PANEL__"
CHAIN=REGIONHOP-SOCKS
exec 9>/run/regionhop-firewall.lock
flock -x 9
plan=$("$PANEL" -registry-plan "$REGISTRY")
work=$(mktemp)
trap 'rm -f "$work"' EXIT
render_family() {
  local command="$1" restore="$2" family="$3" name port access cidrs holder pid prefix
  {
    echo '*filter'
    echo ":$CHAIN - [0:0]"
    echo "-F $CHAIN"
    if ! "$command" -w -C INPUT -j "$CHAIN" 2>/dev/null; then
      echo "-I INPUT 1 -j $CHAIN"
    fi
    while read -r name port access cidrs; do
      [[ -n "$name" ]] || continue
      [[ "$access" != public ]] || continue
      holder=$(ss -H -ltnp "sport = :$port") || return 1
      if [[ -n "$holder" ]]; then
        pid=$(systemctl show -p MainPID --value "psi-tunnel@$name.service") || return 1
        if [[ "$pid" == 0 || -z "$pid" ]] || grep -vqF "pid=$pid," <<<"$holder"; then
          echo "RegionHop: port $port held by another process; leaving its firewall unchanged." >&2
          continue
        fi
      fi
      echo "-A $CHAIN -i lo -p tcp --dport $port -j RETURN"
      if [[ "$access" == allowlist ]]; then
        IFS=',' read -ra prefixes <<<"$cidrs"
        for prefix in "${prefixes[@]}"; do
          case "$family:$prefix" in
            4:*:*) continue ;;
            6:*.*) continue ;;
          esac
          echo "-A $CHAIN -p tcp --dport $port -s $prefix -j RETURN"
        done
      fi
      echo "-A $CHAIN -p tcp --dport $port -j DROP"
    done <<<"$plan"
    echo COMMIT
  } > "$work"
  "$restore" --wait --noflush < "$work"
}
render_family iptables iptables-restore 4
if [[ -r /proc/sys/net/ipv6/conf/all/disable_ipv6 && "$(cat /proc/sys/net/ipv6/conf/all/disable_ipv6)" == 0 ]]; then
  command -v ip6tables >/dev/null && command -v ip6tables-restore >/dev/null
  render_family ip6tables ip6tables-restore 6
fi
EOF
  sed -i -e "s#__REGISTRY__#$REGISTRY#" -e "s#__PANEL__#$PREFIX/panel/psi-panel#" "$ADMIN_DIR/sync-firewall.sh"
  chown root:root "$ADMIN_DIR/sync-firewall.sh"
  chmod 0700 "$ADMIN_DIR/sync-firewall.sh"
  "$ADMIN_DIR/sync-firewall.sh"
  warn_port_conflicts

  cat > /etc/systemd/system/regionhop-firewall.service <<EOF
[Unit]
Description=Apply RegionHop managed proxy access rules
After=network.target

[Service]
Type=oneshot
ExecStart=$ADMIN_DIR/sync-firewall.sh
RemainAfterExit=true

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable regionhop-firewall.service
}

# Asks which port range the SOCKS proxies should use. Blank keeps the default
# (19000-19999). Only asked on a first install from a terminal; the answer is
# saved as SOCKS_PORT_RANGE in panel.env.
ask_port_range() {
  SOCKS_MIN=19000; SOCKS_MAX=19999
  [[ -t 0 ]] || return 0
  local ans lo hi
  echo
  echo "Automatic proxy port range: used for each enabled protocol with an automatic port."
  echo "Press Enter to use the default (19000-19999), or type your own, e.g. 30000-30999."
  while true; do
    read -rp "Port range [19000-19999]: " ans
    ans=${ans// /}
    [[ -z "$ans" ]] && return 0
    if [[ "$ans" =~ ^([0-9]+)-([0-9]+)$ ]]; then
      lo=$((10#${BASH_REMATCH[1]})); hi=$((10#${BASH_REMATCH[2]}))
      if (( lo >= 1024 && hi <= 65535 && lo <= hi )); then
        SOCKS_MIN=$lo; SOCKS_MAX=$hi
        set_env_var SOCKS_PORT_RANGE "$lo-$hi"
        return 0
      fi
    fi
    echo "Invalid range. Use two numbers between 1024 and 65535, like 30000-30999." >&2
  done
}

random_port() {
  # avoid well-known ranges and the socks range
  local p
  while true; do
    p=$(( (RANDOM % 20000) + 20000 ))
    if [[ $p -lt ${SOCKS_MIN:-19000} || $p -gt ${SOCKS_MAX:-19999} ]]; then
      echo "$p"
      return
    fi
  done
}

# Asks for the web panel port. Blank = a random free port. Only asked from a
# terminal; prints the chosen port.
ask_panel_port() {
  local ans
  if [[ -t 0 ]]; then
    echo >&2
    echo "Web panel port: press Enter for a random port, or type your own (1024-65535)." >&2
    while true; do
      read -rp "Panel port [random]: " ans
      ans=${ans// /}
      [[ -z "$ans" ]] && break
      if [[ "$ans" =~ ^[0-9]+$ ]] && (( 10#$ans >= 1024 && 10#$ans <= 65535 )); then
        ans=$((10#$ans))
        if (( ans >= ${SOCKS_MIN:-19000} && ans <= ${SOCKS_MAX:-19999} )); then
          echo "That port is inside the SOCKS range ${SOCKS_MIN:-19000}-${SOCKS_MAX:-19999}. Pick another." >&2
        elif command -v ss &>/dev/null && [[ -n "$(ss -ltn "sport = :$ans" 2>/dev/null | tail -n +2)" ]]; then
          echo "Port $ans is already in use. Pick another." >&2
        else
          echo "$ans"; return 0
        fi
      else
        echo "Invalid port. Use a number between 1024 and 65535." >&2
      fi
    done
  fi
  random_port
}

set_panel_password() {
  read -rsp "New panel admin password: " pw1; echo
  read -rsp "Confirm password: " pw2; echo
  if [[ "$pw1" != "$pw2" || -z "$pw1" ]]; then
    echo "Passwords did not match or were empty." >&2
    return 1
  fi
  local hash
  hash=$("$PREFIX/panel/psi-panel" -hash-password "$pw1" 2>/dev/null || true)
  if [[ -z "$hash" ]]; then
    echo "Panel binary does not support -hash-password yet; build the panel first." >&2
    return 1
  fi
  set_env_var PANEL_ADMIN_HASH "$hash"
  # Login cookies are signed with this secret and live for 12 hours, so
  # without a new one anyone already holding a session (a stolen cookie, a
  # forgotten browser) would stay logged in through a password change.
  # Callers restart the panel afterwards, which is what applies it.
  set_env_var PANEL_SESSION_SECRET "$(head -c 32 /dev/urandom | xxd -p -c 32)"
  echo "Password updated. Existing panel logins will be signed out."
}

set_env_var() {
  local key="$1" val="$2"
  touch "$PANEL_ENV"
  if grep -q "^$key=" "$PANEL_ENV" 2>/dev/null; then
    sed -i "s#^$key=.*#$key=$val#" "$PANEL_ENV"
  else
    echo "$key=$val" >> "$PANEL_ENV"
  fi
  chmod 600 "$PANEL_ENV"
  # root:root, not psipanel: systemd reads EnvironmentFile= as root before
  # dropping to User=psipanel in the unit, so the panel process itself never
  # needs read access to this file, and giving it write access would let a
  # compromised panel rewrite its own PANEL_ADMIN_HASH.
  chown root:root "$PANEL_ENV"
}

random_path_prefix() {
  # A random path the panel is served under (e.g. /a1b2c3d4e5f6) so a port
  # scanner that finds the listening port still can't reach the login page
  # without also guessing this — on top of, not instead of, the actual auth.
  echo "/$(head -c 8 /dev/urandom | xxd -p -c 8)"
}

first_time_panel_setup() {
  [[ -s "$PANEL_ENV" ]] && return
  local port secret path_prefix
  ask_port_range
  port=$(ask_panel_port)
  secret=$(head -c 32 /dev/urandom | xxd -p -c 32)
  path_prefix=$(random_path_prefix)
  set_env_var PANEL_LISTEN "0.0.0.0:$port"
  set_env_var PANEL_SESSION_SECRET "$secret"
  set_env_var PANEL_PATH_PREFIX "$path_prefix"
  echo
  echo "Panel will listen on port $port (all interfaces) — set an admin password now."
  set_panel_password
  echo
  echo "=== Save this ==="
  echo "Panel URL:  http://$(server_ip):$port$path_prefix/"
  echo "================="
}

# Idempotent retrofit for installs from before PANEL_PATH_PREFIX existed:
# adds one if panel.env is present but doesn't have it yet, so `psictl
# update` picks this up on existing servers too, the same way the journal
# group and sudoers rule retrofits work.
ensure_path_prefix() {
  [[ -s "$PANEL_ENV" ]] || return 0
  grep -q '^PANEL_PATH_PREFIX=' "$PANEL_ENV" 2>/dev/null && return 0
  local path_prefix
  path_prefix=$(random_path_prefix)
  set_env_var PANEL_PATH_PREFIX "$path_prefix"
  local port
  port=$(sed -n 's/^PANEL_LISTEN=.*://p' "$PANEL_ENV")
  echo "Added a random path prefix to the panel URL: $path_prefix"
  echo "Your panel is now at: http://$(server_ip):${port}${path_prefix}/"
}

server_ip() {
  # Best-effort public IP detection for the "Panel URL:" line — falls back
  # through a few sources since not every box has outbound internet or the
  # same tools installed, and finally to a placeholder if all of them fail
  # (e.g. fully offline install) rather than hanging or erroring out.
  local ip
  ip=$(curl -fsSL --max-time 3 https://api.ipify.org 2>/dev/null) && [[ -n "$ip" ]] && { echo "$ip"; return; }
  ip=$(curl -fsSL --max-time 3 https://ifconfig.me 2>/dev/null) && [[ -n "$ip" ]] && { echo "$ip"; return; }
  ip=$(hostname -I 2>/dev/null | awk '{print $1}') && [[ -n "$ip" ]] && { echo "$ip"; return; }
  echo "<server-ip>"
}

set_psiphon_ids() {
  echo "Paste the full JSON object from your own Psiphon deployment config"
  echo "(PropagationChannelId, SponsorId, RemoteServerListUrl, signature public"
  echo "keys, NetworkID, etc.). End input with Ctrl-D:"
  local cfg
  cfg=$(cat)
  if [[ -z "$cfg" ]]; then
    echo "Nothing entered, leaving existing config unchanged." >&2
    return 1
  fi
  if ! echo "$cfg" | python3 -c 'import json,sys; json.load(sys.stdin)' 2>/dev/null \
     && ! echo "$cfg" | node -e 'JSON.parse(require("fs").readFileSync(0,"utf8"))' 2>/dev/null; then
    echo "WARNING: could not validate as JSON (no python3/node available to check) — saving as-is; the panel will reject it on next save if invalid." >&2
  fi
  echo "$cfg" > "$PREFIX/data/extra-config.json"
  chown "$SERVICE_USER:$SERVICE_USER" "$PREFIX/data/extra-config.json"
  echo "Saved. Existing location configs are not retroactively updated — remove and re-add them if needed."
}

start_panel() {
  systemctl enable --now psi-panel.service
  echo "Panel started."
}

# Prints the panel's full address (public IP, random port, random path) from
# panel.env -- it is otherwise shown only once, at the end of first setup.
panel_address() {
  if [[ ! -r "$PANEL_ENV" ]]; then
    echo "The panel isn't set up yet (or panel.env isn't readable) -- choose 'Full setup' first." >&2
    return 1
  fi
  local listen prefix ip
  listen=$(sed -n 's/^PANEL_LISTEN=//p' "$PANEL_ENV" | head -1)
  prefix=$(sed -n 's/^PANEL_PATH_PREFIX=//p' "$PANEL_ENV" | head -1)
  ip=$(server_ip)
  echo "Panel URL:  http://${ip}:${listen##*:}${prefix}/"
  if [[ "${listen%:*}" == "127.0.0.1" ]]; then
    echo "(bound to 127.0.0.1 only: reach it through an SSH tunnel, ssh -L ${listen##*:}:127.0.0.1:${listen##*:} root@${ip})"
  fi
}

status_all() {
  if [[ -r "$PANEL_ENV" ]]; then
    echo "--- Panel address ---"
    panel_address
    echo
  fi
  echo "--- Panel ---"
  systemctl status psi-panel.service --no-pager -l || true
  echo "--- Tunnels ---"
  systemctl list-units 'psi-tunnel@*' --no-pager || true
}

install_psictl() {
  # Written to a temp file and moved into place atomically: `psictl update`
  # re-execs this very function while /usr/local/bin/psictl is still the
  # running script, and rewriting that path in place would corrupt the
  # interpreter's mid-read of its own file. A rename swaps the directory
  # entry instead, so the already-open running process keeps reading its
  # old (still-valid) inode to completion.
  local tmp
  tmp="$(mktemp /usr/local/bin/psictl.XXXXXX)"
  cat > "$tmp" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
usage() {
  echo "usage: psictl list | locations | show <id> | add < location.json | edit <id> < location.json | test <id> <mode> | {start|stop|restart|remove|logs} <id> | panel-url | panel-logs | panel-restart | update | check-update" >&2
  echo "add/edit JSON: {\"location\":{\"name\":\"de-1\",\"region\":\"DE\",\"protocols\":[\"socks5\",\"http\"],\"socks_port\":0,\"http_port\":0,\"network_access\":\"local\"}}" >&2
}
control() (
  # Compatible with curl versions predating --fail-with-body.
  local response status
  response=$(mktemp)
  trap 'rm -f -- "$response"' EXIT
  status=$(curl -sS --unix-socket /run/regionhop/control.sock --noproxy '*' -o "$response" -w '%{http_code}' "$@") || return
  if [[ "$status" == 2?? ]]; then
    cat "$response"
  else
    cat "$response" >&2
    return 1
  fi
)
cmd="${1:-}"
case "$cmd" in
  start|stop|restart|remove|logs|edit|show|test)
    if [[ ! "${2:-}" =~ ^[a-z0-9][a-z0-9-]{0,61}$ ]]; then
      echo "psictl $cmd: missing <name>" >&2
      usage
      exit 1
    fi
    ;;
esac
case "$cmd" in
  list) systemctl list-units 'psi-tunnel@*' --no-pager ;;
  locations) control http://localhost/locations ;;
  show) control "http://localhost/locations/$2" ;;
  add) control -X POST -H 'Content-Type: application/json' --data-binary @- http://localhost/locations/add ;;
  edit) control -X POST -H 'Content-Type: application/json' --data-binary @- "http://localhost/locations/$2/edit" ;;
  test)
    mode=${3:-real}
    case "$mode" in tcp|http|real|google|download|upload|download-aggregate|upload-aggregate) ;; *) echo "invalid test mode" >&2; exit 2 ;; esac
    control -X POST "http://localhost/locations/$2/test?mode=$mode" ;;

  start|stop|restart)
    if [[ -S /run/regionhop/control.sock ]]; then
      control -X POST "http://localhost/locations/$2/$cmd"
    else
      # Preserve the original SSH recovery workflow when the web panel is
      # stopped, without replaying an uncertain HTTP mutation.
      [[ $EUID -eq 0 ]] || { echo "Run as root for offline control." >&2; exit 1; }
      exec 9>>/opt/regionhop-admin/update.lock
      flock -n 9 || { echo "RegionHop update in progress." >&2; exit 1; }
      /opt/psi-panel/panel/psi-panel -offline-action "$2" "$cmd"
    fi
    ;;
  remove) control -X POST "http://localhost/locations/$2/remove" ;;
  logs) journalctl -u "psi-tunnel@$2" -n 200 --no-pager ;;
  panel-url)
    envf=/opt/psi-panel/panel/panel.env
    [ -r "$envf" ] || { echo "cannot read $envf -- run as root (sudo psictl panel-url)" >&2; exit 1; }
    listen=$(sed -n 's/^PANEL_LISTEN=//p' "$envf" | head -1)
    prefix=$(sed -n 's/^PANEL_PATH_PREFIX=//p' "$envf" | head -1)
    port=${listen##*:}; host=${listen%:*}
    ip=$(curl -fsS --max-time 3 https://api.ipify.org 2>/dev/null || true)
    [ -n "$ip" ] || ip=$(hostname -I 2>/dev/null | awk '{print $1}')
    [ -n "$ip" ] || ip="<server-ip>"
    echo "http://$ip:$port$prefix/"
    if [ "$host" = "127.0.0.1" ]; then
      echo "(bound to 127.0.0.1 only: reach it through an SSH tunnel, ssh -L $port:127.0.0.1:$port root@$ip)"
    fi
    ;;
  panel-logs) journalctl -u psi-panel -n 200 --no-pager ;;
  panel-restart) systemctl restart psi-panel ;;
  update) bash /opt/regionhop-admin/update-bootstrap.sh update ;;
  check-update) bash /opt/regionhop-admin/update-bootstrap.sh check-update ;;
  *) usage; exit 1 ;;
esac
EOF
  chmod +x "$tmp"
  mv -f "$tmp" /usr/local/bin/psictl
  echo "Installed 'psictl' — try: psictl list"
}

version_lt() {
  # true if $1 < $2, comparing dotted numeric versions
  [[ "$1" == "$2" ]] && return 1
  [[ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | head -1)" == "$1" ]]
}

check_update() {
  local installed latest
  installed=$([[ -f "$VERSION_FILE" ]] && cat "$VERSION_FILE" || echo "0.0.0")
  latest=$(latest_release_tag)
  latest=${latest#v}
  if [[ -z "$latest" ]]; then
    echo "Could not reach GitHub to check for updates."
    return 1
  fi
  echo "Installed: $installed"
  echo "Latest:    $latest"
  if version_lt "$installed" "$latest"; then
    echo "Update available. Run: sudo bash <(curl -Ls https://raw.githubusercontent.com/${REPO}/master/install.sh) update"
    return 2
  fi
  echo "Up to date."
}

ensure_admin_dir() {
  if [[ ! -d "$ADMIN_DIR" ]]; then
    install -d -m 0700 -o root -g root "$ADMIN_DIR" || return 1
  fi
  if [[ -L "$ADMIN_DIR" || "$(stat -c %u:%a "$ADMIN_DIR")" != 0:700 ]]; then
    echo "Unsafe RegionHop admin directory; reconcile its ownership and permissions." >&2
    return 1
  fi
}

lock_update() {
  ensure_admin_dir || return 1
  if [[ ! /proc/$BASHPID/fd/9 -ef "$ADMIN_DIR/update.lock" ]]; then
    exec 9>>"$ADMIN_DIR/update.lock"
  fi
  flock -n 9 || { echo "Another RegionHop release operation is in progress." >&2; return 1; }
}

# Run the selected release's implementation as a separate process, with
# the same inherited lock. The persistent checkout is activated only as
# the last step of the operational transaction.
run_selected_release() (
  lock_update || return 1
  local tag="$1" expected_head="${2:-}" mode="${3:-reinstall}" stage rc=0
  stage=$(new_source_stage) || return 1
  if ! prepare_release_checkout "$tag" "$stage" "$expected_head"; then
    finish_source_stage "$stage" 1
    return 1
  fi
  bash "$SRC_DIR/install.sh" apply-release "$tag" "$stage" "$mode" || rc=$?
  finish_source_stage "$stage" "$rc"
  return "$rc"
)

self_update() (
  lock_update || return 1
  echo "Checking for updates..."
  local latest installed
  latest=$(latest_release_tag)
  if [[ -z "$latest" ]]; then
    echo "Could not reach GitHub to check for updates." >&2
    return 1
  fi
  installed=$([[ -f "$VERSION_FILE" ]] && cat "$VERSION_FILE" || echo "0.0.0")
  if version_lt "${latest#v}" "$installed"; then
    echo "Latest release $latest is older than installed $installed; refusing an implicit downgrade." >&2
    return 1
  fi
  run_selected_release "$latest"
)

# The existing panel is stopped before replacing release-managed files.
# Keep the operational data in place: running location processes may still
# write their own state, and rolling back a binary must not roll back it.
upgrade_destinations() {
  release_destinations
  destinations+=("$VERSION_FILE" "$PANEL_ENV"
    "$PREFIX/panel/extra-config.json" "$PREFIX/data/extra-config.json"
    "$ADMIN_DIR/update-bootstrap.sh" "$ADMIN_DIR/self-update.sh"
    "$ADMIN_DIR/refresh-sudoers.sh" "$ADMIN_DIR/install-cert.sh"
    "$ADMIN_DIR/sync-firewall.sh"
    /etc/sudoers.d/regionhop-psipanel /usr/local/bin/psictl
    /etc/systemd/system/psi-panel.service /etc/systemd/system/psi-tunnel@.service
    /etc/systemd/system/regionhop-upstream.service /etc/systemd/system/regionhop-firewall.service
    /etc/systemd/system/regionhop-update.service)
}

# Probe the existing login route through its actual configured listener.
# A local HTTPS probe checks readiness, not certificate trust/hostname.
wait_panel_ready() {
  local listen prefix scheme status i
  listen=$(sed -n 's/^PANEL_LISTEN=//p' "$PANEL_ENV" | tail -1)
  prefix=$(sed -n 's/^PANEL_PATH_PREFIX=//p' "$PANEL_ENV" | tail -1)
  listen=${listen#\"}; listen=${listen%\"}
  prefix=${prefix#\"}; prefix=${prefix%\"}
  listen=${listen#\'}; listen=${listen%\'}
  prefix=${prefix#\'}; prefix=${prefix%\'}
  listen=${listen:-127.0.0.1:8443}
  case "$listen" in
    0.0.0.0:*) listen="127.0.0.1:${listen##*:}" ;;
    '[::]:'*) listen="[::1]:${listen##*:}" ;;
    :*) listen="127.0.0.1$listen" ;;
  esac
  for ((i=0;i<30;i++)); do
    if systemctl is-active --quiet psi-panel; then
      for scheme in http https; do
        status=$(curl --noproxy '*' -ksS --max-time 2 -o /dev/null -w '%{http_code}' "$scheme://$listen${prefix%/}/login" 2>/dev/null) || continue
        [[ "$status" == 200 ]] && return 0
      done
    fi
    sleep 1
  done
  echo "Panel login route did not become ready after release installation." >&2
  return 1
}

remove_new_firewall_chain() {
  local command="$1"
  command -v "$command" >/dev/null || return 0
  "$command" -w -S REGIONHOP-SOCKS >/dev/null 2>&1 || return 0
  while "$command" -w -C INPUT -j REGIONHOP-SOCKS >/dev/null 2>&1; do
    "$command" -w -D INPUT -j REGIONHOP-SOCKS || return 1
  done
  "$command" -w -F REGIONHOP-SOCKS && "$command" -w -X REGIONHOP-SOCKS
}

apply_release() {
  lock_update || return 1
  local tag="$1" source_stage="${2:-}" mode="${3:-reinstall}" stage rc=0 panel_active=0 upstream_active=0 firewall_enabled=0 recovery_failed=0
  local installed
  local firewall4_present=0 firewall6_present=0
  local -a destinations
  [[ "$mode" == reinstall || "$mode" == full ]] || return 1
  verify_source_stage "$source_stage" "$tag" || return 1
  SRC_DIR="$source_stage/source"
  installed=$([[ -f "$VERSION_FILE" ]] && cat "$VERSION_FILE" || echo "0.0.0")
  if version_lt "${tag#v}" "$installed"; then
    echo "Selected release is older than installed; refusing an implicit downgrade." >&2
    return 1
  fi
  if [[ ! -s "$PANEL_ENV" || ! -d "$PREFIX/core" || ! -d "$PREFIX/panel" ]]; then
    if [[ "$mode" != full ]]; then
      echo "No installed RegionHop panel found; use Full setup." >&2
      return 1
    fi
    # Fresh provisioning has no previous operational release to restore.
    install_packages; ensure_user; ensure_dirs
    install_release; install_units; setup_firewall; setup_sudo_control
    first_time_panel_setup; start_panel; install_psictl; mark_installed_version
    activate_release_source "$source_stage"
    return
  fi
  if [[ "$mode" == full ]]; then install_packages; fi
  stage=$(mktemp -d "$ADMIN_DIR/upgrade.XXXXXX") || return 1
  if ! stage_release "$stage"; then
    rm -rf -- "$stage"
    return 1
  fi

  systemctl is-active --quiet psi-panel && panel_active=1
  systemctl is-active --quiet regionhop-upstream.service && upstream_active=1
  systemctl is-enabled --quiet regionhop-firewall.service && firewall_enabled=1
  if command -v iptables >/dev/null && iptables -w -S REGIONHOP-SOCKS >/dev/null 2>&1; then firewall4_present=1; fi
  if command -v ip6tables >/dev/null && ip6tables -w -S REGIONHOP-SOCKS >/dev/null 2>&1; then firewall6_present=1; fi
  if [[ "$panel_active" == 1 ]] && ! systemctl stop psi-panel; then
    rm -rf -- "$stage"
    return 1
  fi
  upgrade_destinations
  if ! snapshot_files "$stage/rollback" "${destinations[@]}"; then
    echo "Could not snapshot the installed release; no files replaced." >&2
    if [[ "$panel_active" == 1 ]] && ! systemctl start psi-panel; then
      echo "Could not restart the previous panel after snapshot failure." >&2
    fi
    rm -rf -- "$stage"
    return 1
  fi
  # Capture failure with errexit active inside the implementation shell.
  set +e
  (
    set -e
    ensure_user
    install_release_files "$stage"
    install_units upgrade
    setup_firewall
    setup_sudo_control
    if [[ -e /usr/local/bin/psictl ]]; then install_psictl; fi
    if [[ "$upstream_active" == 1 ]]; then
      systemctl restart regionhop-upstream.service
      systemctl is-active --quiet regionhop-upstream.service
    fi
    if [[ "$panel_active" == 1 ]]; then
      systemctl start psi-panel
      wait_panel_ready
    fi
    mark_installed_version
    activate_release_source "$source_stage"
  )
  rc=$?
  set -e
  if [[ "$rc" != 0 ]]; then
    echo "Update failed; restoring the previous release." >&2
    systemctl stop psi-panel || recovery_failed=1
    if [[ "$firewall_enabled" == 0 ]]; then
      systemctl disable regionhop-firewall.service 2>/dev/null || true
    fi
    if [[ "$recovery_failed" == 0 ]] && restore_files "$stage/rollback" "${destinations[@]}"; then
      systemctl daemon-reload || recovery_failed=1
      if [[ -x "$ADMIN_DIR/sync-firewall.sh" ]]; then
        "$ADMIN_DIR/sync-firewall.sh" || recovery_failed=1
      fi
      # Older installations did not own an IPv6 chain. Remove only chains
      # created by this failed upgrade, without flushing other firewall rules.
      if [[ "$firewall4_present" == 0 ]]; then remove_new_firewall_chain iptables || recovery_failed=1; fi
      if [[ "$firewall6_present" == 0 ]]; then remove_new_firewall_chain ip6tables || recovery_failed=1; fi
      if [[ "$upstream_active" == 1 ]]; then
        systemctl restart regionhop-upstream.service || recovery_failed=1
      else
        systemctl stop regionhop-upstream.service 2>/dev/null || true
      fi
      if [[ "$panel_active" == 1 ]]; then
        systemctl start psi-panel && wait_panel_ready || recovery_failed=1
      fi
    else
      recovery_failed=1
    fi
    if [[ -n "$source_stage" && -d "$source_stage/previous" && -d "$source_stage/source" ]]; then
      if [[ ! -e "$CHECKOUT_DIR" ]]; then
        mv -T -- "$source_stage/previous" "$CHECKOUT_DIR" || recovery_failed=1
      else
        recovery_failed=1
      fi
    fi
    if [[ -n "$source_stage" ]] && ! verify_source_stage "$source_stage"; then recovery_failed=1; fi
    if [[ "$recovery_failed" == 0 ]]; then
      echo "Previous release restored." >&2
      rm -rf -- "$stage"
    else
      echo "Rollback incomplete. Root-only recovery snapshot retained at $stage/rollback." >&2
    fi
    return "$rc"
  fi
  rm -rf -- "$stage"
  SRC_DIR="$CHECKOUT_DIR"
  echo "Updated core + panel to $(repo_version)."
  echo "Note: already-running tunnel processes keep using the old core binary until their next restart."
}

uninstall_all() {
  read -rp "This removes the panel, all tunnels, and their data. Type YES to continue: " c
  [[ "$c" == "YES" ]] || { echo "Aborted."; return; }
  systemctl disable --now psi-panel.service 2>/dev/null || true
  systemctl disable --now psi-healthcheck.timer 2>/dev/null || true
  systemctl disable --now regionhop-firewall.service 2>/dev/null || true
  systemctl disable --now regionhop-upstream.service 2>/dev/null || true
  for u in $(systemctl list-units --all 'psi-tunnel@*' --no-legend | awk '{print $1}'); do
    systemctl disable --now "$u" 2>/dev/null || true
  done
  rm -f /etc/systemd/system/psi-panel.service /etc/systemd/system/psi-tunnel@.service \
        /etc/systemd/system/psi-healthcheck.service /etc/systemd/system/psi-healthcheck.timer \
        /etc/systemd/system/regionhop-firewall.service /etc/systemd/system/regionhop-upstream.service \
        /etc/systemd/system/regionhop-update.service
  systemctl daemon-reload
  if command -v iptables &>/dev/null; then
    while iptables -D INPUT -p tcp --dport 19000:19999 -j DROP 2>/dev/null; do :; done
    while iptables -D INPUT ! -i lo -p tcp --dport 19000:19999 -j DROP 2>/dev/null; do :; done
    while iptables -D INPUT -j REGIONHOP-SOCKS 2>/dev/null; do :; done
    iptables -F REGIONHOP-SOCKS 2>/dev/null || true
    iptables -X REGIONHOP-SOCKS 2>/dev/null || true
  fi
  if command -v ip6tables &>/dev/null; then
    while ip6tables -D INPUT -j REGIONHOP-SOCKS 2>/dev/null; do :; done
    ip6tables -F REGIONHOP-SOCKS 2>/dev/null || true
    ip6tables -X REGIONHOP-SOCKS 2>/dev/null || true
  fi
  rm -f /etc/sudoers.d/regionhop-psipanel /etc/polkit-1/rules.d/49-regionhop.rules
  rm -rf "$PREFIX" "$ADMIN_DIR" /usr/local/bin/psictl
  userdel "$SERVICE_USER" 2>/dev/null || true
  echo "Removed."
}

# All menu release replacements use the same qualified source selection
# and transaction. A direct installed-checkout invocation is not a
# development-build escape hatch.
install_or_replace() (
  lock_update || return 1
  local mode="$1" source_stage="${MENU_SOURCE_STAGE:-}" tag expected_head=""
  tag="v$(repo_version)"
  if [[ -n "$source_stage" ]]; then
    refresh_release_selection "$source_stage" "$tag" || return 1
    # Child Bash enforces its own errexit and reuses the lock FD.
    bash "$source_stage/source/install.sh" apply-release "$tag" "$source_stage" "$mode"
  else
    if [[ "$SRC_DIR" -ef "$CHECKOUT_DIR" ]]; then
      expected_head=$(git -C "$CHECKOUT_DIR" rev-parse HEAD) || return 1
    fi
    run_selected_release "$tag" "$expected_head" "$mode"
  fi
)

start_installed_panel() (
  lock_update || return 1
  start_panel
  wait_panel_ready
)

install_installed_cli() (
  lock_update || return 1
  local installed
  installed=$([[ -f "$VERSION_FILE" ]] && cat "$VERSION_FILE" || true)
  if [[ -z "$installed" ]]; then echo "Use Full setup before installing the CLI." >&2; return 1; fi
  if [[ "$(repo_version)" == "$installed" ]]; then
    install_psictl
  elif [[ -f "$CHECKOUT_DIR/install.sh" && "$(cat "$CHECKOUT_DIR/VERSION")" == "$installed" ]]; then
    # Use the actual installed release's helper, not the newer menu source.
    bash -c 'source "$1"; SRC_DIR="$2"; install_psictl' _ "$CHECKOUT_DIR/install.sh" "$CHECKOUT_DIR"
  else
    echo "Matching installed release source unavailable; use Reinstall to repair the CLI." >&2
    return 1
  fi
)

refresh_menu_source() {
  if [[ -n "$MENU_SOURCE_STAGE" && ! -d "$MENU_SOURCE_STAGE/source" ]]; then
    SRC_DIR="$CHECKOUT_DIR"
    MENU_SOURCE_STAGE=""
  fi
}

menu() {
  PS3=$'\nSelect an option: '
  options=(
    "Full setup (packages, core+panel, firewall, units)"
    "Reinstall/rebuild core + panel"
    "Set Psiphon PropagationChannelId/SponsorId"
    "Set/reset panel admin password"
    "Start/enable panel"
    "Install psictl (SSH CLI)"
    "Show status"
    "Check for updates"
    "Update to latest release"
    "Uninstall everything"
    "Show panel address"
    "Quit"
  )
  select opt in "${options[@]}"; do
    case $REPLY in
      1) install_or_replace full; refresh_menu_source ;;
      2) install_or_replace reinstall; refresh_menu_source ;;
      3) set_psiphon_ids ;;
      4) set_panel_password; systemctl restart psi-panel 2>/dev/null || true ;;
      5) start_installed_panel ;;
      6) install_installed_cli ;;
      7) status_all ;;
      8) check_update || true ;;
      9) self_update; return ;;
      10) uninstall_all ;;
      11) panel_address || true ;;
      12) break ;;
      *) echo "Invalid option" ;;
    esac
  done
}

# Non-interactive entry points, so `psictl update` / `psictl check-update`
# (and the panel's "update available" banner) can drive this script without
# the interactive select menu:
#   bash install.sh update         (or piped via curl, see README)
#   bash install.sh check-update
if [[ "${BASH_SOURCE[0]:-}" == "$0" ]]; then
  require_host
  case "${1:-}" in
    update) self_update; exit 0 ;;
    check-update) check_update; exit $? ;;
    apply-release) apply_release "${2:?missing release tag}" "${3:-}" "${4:-reinstall}"; exit 0 ;;
    menu-source)
      MENU_SOURCE_STAGE="${2:?missing source stage}"
      SRC_DIR="$MENU_SOURCE_STAGE/source"
      verify_source_stage "$MENU_SOURCE_STAGE" || exit 1
      menu
      exit 0
      ;;
  esac
  resolve_source || exit 1
  # A standalone bootstrap delegates the actual menu to the selected source.
  if [[ "$(cd "$(dirname "${BASH_SOURCE[0]}")" 2>/dev/null && pwd || true)" != "$SRC_DIR" ]]; then
    rc=0
    bash "$SRC_DIR/install.sh" menu-source "$MENU_SOURCE_STAGE" || rc=$?
    finish_source_stage "$MENU_SOURCE_STAGE" "$rc"
    exit "$rc"
  fi
  menu
fi
