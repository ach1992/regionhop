#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
source "$root/install.sh"
SRC_DIR="$root"
source "$root/release/dependencies.env"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/release" "$work/staged" "$work/input"
members=(psi-panel ConsoleClient xray core-version.txt build-info.txt regionhop-license.txt psiphon-license.txt xray-license.txt)
for f in "${members[@]}"; do printf 'test %s\n' "$f" > "$work/input/$f"; done
printf '%s\n' "$PSIPHON_COMMIT" > "$work/input/core-version.txt"
release_build_info > "$work/input/build-info.txt"
archive=regionhop-linux-amd64.tar.gz
pack() {
  tar -czf "$work/release/$archive" -C "$work/input" "${members[@]}"
  (cd "$work/release" && sha256sum "$archive" > SHA256SUMS)
}
# Test exactly the files and identity that the installer downloads, without
# contacting a provider or executing any downloaded program.
curl() {
  local url dest
  [[ "$1" == -fsSL && "$3" == -o ]] || return 1
  url=$2 dest=$4
  cp "$work/release/${url##*/}" "$dest"
}
pack
download_release_bundle "v$(repo_version)" amd64 "$work/staged"
cmp "$work/staged/psi-panel" "$work/input/psi-panel"
# A corrupted archive with the original checksum is rejected.
printf 'corruption' >> "$work/release/$archive"
if download_release_bundle "v$(repo_version)" amd64 "$work/staged"; then
  echo 'corrupt archive accepted' >&2; exit 1
fi
# A valid checksum does not authorize a mismatched source identity.
printf 'wrong source\n' > "$work/input/build-info.txt"
pack
if download_release_bundle "v$(repo_version)" amd64 "$work/staged"; then
  echo 'wrong build identity accepted' >&2; exit 1
fi
release_build_info > "$work/input/build-info.txt"
pack
# A different package with a correct digest must still be rejected.
printf 'unexpected file\n' > "$work/input/unexpected"
tar -czf "$work/release/$archive" -C "$work/input" "${members[@]}" unexpected
(cd "$work/release" && sha256sum "$archive" > SHA256SUMS)
if download_release_bundle "v$(repo_version)" amd64 "$work/staged"; then
  echo 'unexpected archive member accepted' >&2; exit 1
fi
pack
# The real function is sourced from install.sh above; the later test
# stub is intentionally not active until after these bundle assertions.
# shellcheck disable=SC2218
download_release_bundle "v$(repo_version)" amd64 "$work/staged"

# A source build keeps compiler work and its cache on the staging filesystem,
# including when the inherited /tmp is a small tmpfs. Stop at ensure_go:
# this test exercises the real pre-build environment without network access.
(
  ensure_go() {
    [[ "$GOTMPDIR" == "$1/tmp" && "$TMPDIR" == "$1/tmp" && -d "$GOTMPDIR" && "$GOPATH" == "$1/gopath" && "$GOCACHE" == "$1/gocache" ]] || return 1
    touch "$work/build-environment-verified"
    return 1
  }
  if build_release_from_source "$work/staged"; then exit 1; fi
  [[ -f "$work/build-environment-verified" ]]
)

# Initial installations also stage under the root-owned admin directory.
(
  ADMIN_DIR="$work/admin"
  ensure_admin_dir() { mkdir -p "$ADMIN_DIR"; }
  stage_release() {
    [[ "$1" == "$ADMIN_DIR"/install.* && -d "$1" ]] || return 1
    touch "$work/install-stage-verified"
    return 1
  }
  if install_release; then exit 1; fi
  [[ -f "$work/install-stage-verified" ]]
  [[ -z "$(find "$ADMIN_DIR" -mindepth 1 -maxdepth 1 -print -quit)" ]]
)

# Supported architecture download errors cannot trigger an implicit source
# build. On an unbundled architecture the pinned source path is selected.
detect_arch() { echo amd64; }
download_release_bundle() { return 1; }
build_release_from_source() { touch "$work/source-selected"; }
if stage_release "$work/staged"; then echo 'missing bundle accepted' >&2; exit 1; fi
[[ ! -e "$work/source-selected" ]]
detect_arch() { return 1; }
stage_release "$work/staged"
[[ -e "$work/source-selected" ]]

# Inject a write failure using only a temporary installation prefix and a
# non-root atomic file installer. Previously installed files must survive.
PREFIX="$work/installed"
mkdir -p "$PREFIX/panel" "$PREFIX/core"
printf 'old panel\n' > "$PREFIX/panel/psi-panel"
printf 'old core\n' > "$PREFIX/core/ConsoleClient"
chmod 755 "$PREFIX/panel/psi-panel" "$PREFIX/core/ConsoleClient"
injected_failure=0
atomic_install() {
  local src="$1" dest="$2" mode="$3" tmp
  if [[ "$dest" == "$PREFIX/core/xray" && "$injected_failure" == 0 ]]; then
    injected_failure=1
    return 1
  fi
  tmp=$(mktemp "${dest}.new.XXXXXX")
  install -m "$mode" "$src" "$tmp" && mv -fT "$tmp" "$dest"
}
if activate_release "$work/staged"; then echo 'injected write failure accepted' >&2; exit 1; fi
[[ "$(cat "$PREFIX/panel/psi-panel")" == 'old panel' ]]
[[ "$(cat "$PREFIX/core/ConsoleClient")" == 'old core' ]]
[[ ! -e "$PREFIX/core/xray" ]]
[[ ! -e "$PREFIX/core/VERSION" ]]
# Run again with a new staging directory and no injected fault.
mkdir "$work/staged-success"
for f in "${members[@]}"; do cp "$work/input/$f" "$work/staged-success/$f"; done
activate_release "$work/staged-success"
cmp "$PREFIX/panel/psi-panel" "$work/input/psi-panel"
cmp "$PREFIX/core/ConsoleClient" "$work/input/ConsoleClient"
cmp "$PREFIX/core/xray" "$work/input/xray"
cmp "$PREFIX/core/build-info.txt" "$work/input/build-info.txt"
printf 'release bundle verification and binary rollback tests passed\n'

# Independently pinned WARP archive, verified from the release checkout, never
# installed from archive paths or run by the root installer.
(
  SRC_DIR="$work/source"
  PREFIX="$work/warp"
  mkdir -p "$SRC_DIR/release" "$PREFIX/core" "$work/engine"
  cp "$root/release/dependencies.env" "$SRC_DIR/release/"
  printf 'fixture' > "$work/engine/regionhop-warp"
  printf 'license' > "$work/engine/LICENSE"
  printf 'changes' > "$work/engine/CHANGES.md"
  printf 'notices' > "$work/engine/NOTICES.txt"
  name=regionhop-warp-amd64
  tar -czf "$work/$name.tar.gz" -C "$work/engine" regionhop-warp LICENSE CHANGES.md NOTICES.txt
  cp "$work/engine/regionhop-warp" "$work/$name"
  (cd "$work" && sha256sum "$name" "$name.tar.gz") > "$SRC_DIR/release/aether.sha256"
  fixture="$work"
  curl() {
    local url=
    while [[ $# -gt 0 && "$1" != -o ]]; do url="$1"; shift; done
    [[ "$url" == "https://github.com/ach1992/regionhop/releases/download/$WARP_ENGINE_TAG/regionhop-warp-amd64.tar.gz" ]] || return 1
    cp "$fixture/${url##*/}" "$2"
  }
  mkdir "$work/valid" "$work/tampered" "$work/offline" "$work/unknown"
  stage_aether "$work/valid" amd64
  cmp "$work/valid/aether" "$work/engine/regionhop-warp"
  cmp "$work/valid/aether-license.txt" "$work/engine/LICENSE"
  [[ $(cat "$work/valid/aether-notices.txt") == changesnotices ]]
  # A valid archive pin cannot substitute for the engine pin.
  mkdir "$work/wrong-engine"
  printf 'wrong' > "$work/$name"
  (cd "$work" && sha256sum "$name" "$name.tar.gz") > "$SRC_DIR/release/aether.sha256"
  if stage_aether "$work/wrong-engine" amd64; then echo 'wrong engine accepted' >&2; exit 1; fi
  [[ ! -e "$work/wrong-engine/aether" ]]
  cp "$work/engine/regionhop-warp" "$work/$name"
  (cd "$work" && sha256sum "$name" "$name.tar.gz") > "$SRC_DIR/release/aether.sha256"
  if stage_aether "$work/unknown" other; then exit 1; fi
  printf 'corrupt' >> "$work/$name.tar.gz"
  if stage_aether "$work/tampered" amd64; then echo 'corrupted WARP accepted' >&2; exit 1; fi
  [[ ! -e "$work/tampered/aether" ]]
  detect_arch() { echo amd64; }
  download_release_bundle() { :; }
  # Missing on first install: Psiphon remains usable. A bad upgrade must
  # preserve the old engine. An already verified install works offline.
  mkdir "$work/missing" "$work/broken"
  stage_release "$work/missing"
  [[ ! -e "$work/missing/aether" ]]
  printf 'old' > "$PREFIX/core/aether"
  if stage_release "$work/broken"; then echo 'failed update accepted' >&2; exit 1; fi
  [[ "$(cat "$PREFIX/core/aether")" == old ]]
  cp "$work/valid"/aether{,-license.txt,-notices.txt} "$PREFIX/core/"
  chmod 0755 "$PREFIX/core/aether"
  stage_release "$work/offline"
  [[ ! -e "$work/offline/aether" ]]
)
printf 'WARP staging, integrity, degradation and offline reuse passed\n'
