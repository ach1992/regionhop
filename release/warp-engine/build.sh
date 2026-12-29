#!/usr/bin/env bash
# Native Linux tests or a static Linux release archive. Never install or publish from this script.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
source "$here/../dependencies.env"
[[ $AETHER_TAG == v2.5.0 ]] || { echo "Revalidate the engine pin and patch first" >&2; exit 1; }
commit=88393a60b4976f334446ce59f125fa7426fa4ec7
digest=95d46c307d8f607790ed707c3ab1bce12128e2575273ba69a014cf9ac02d8653
out=${1:?usage: build.sh NEW_OUTPUT_DIRECTORY [amd64|arm64|armv7]}
[[ $(uname -s) == Linux && $# -le 2 ]]
arch=${2:-}
case "$arch" in
    "") target=$(rustc -vV | awk '/^host: / {print $2}') ;;
    amd64) target=x86_64-unknown-linux-musl ;;
    arm64) target=aarch64-unknown-linux-musl ;;
    armv7) target=armv7-unknown-linux-musleabihf ;;
    *) echo "Unsupported architecture" >&2; exit 1 ;;
esac
[[ ! -e "$out" && ! -L "$out" ]] || { echo "Output must be new" >&2; exit 1; }
parent=$(cd "$(dirname -- "$out")" && pwd)
out="$parent/$(basename -- "$out")"
work=$(mktemp -d "$parent/.rh-engine.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/src" "$work/dist"
curl --fail --silent --show-error --location --retry 3 \
    "https://codeload.github.com/CluvexStudio/Aether/tar.gz/$commit" -o "$work/base.tar.gz"
echo "$digest  $work/base.tar.gz" | sha256sum --strict -c -
tar -xzf "$work/base.tar.gz" --strip-components=1 -C "$work/src"

cd "$work/src"
patch --batch --fuzz=0 --forward -p1 <"$here/isolate.patch"
cp "$here/regionhop_tests.rs" aether/src/
# The private engine has its own display name. Keep existing file/option keys.
sed -i -e 's/Aether —/RegionHop WARP —/' -e 's/\baether\b/regionhop-warp/g' \
    -e 's/regionhop-warp\.toml/aether.toml/g' aether/src/cli.rs
sed -i 's/Aether v{}/RegionHop WARP v{}/' aether/src/lib.rs
sed -i 's/compression Aether has/compression RegionHop WARP has/' aether/src/tls.rs
cp LICENSE "$work/dist/LICENSE"
cp "$here/CHANGES.md" .
tar -czf "$work/dist/source.tar.gz" .
cd aether
export CARGO_TARGET_DIR=${CARGO_TARGET_DIR:-"$work/target"}
[[ "$CARGO_TARGET_DIR" == /* ]] || { echo 'Use an absolute CARGO_TARGET_DIR' >&2; exit 1; }
unset CARGO_BUILD_TARGET
unset AETHER_NETSTACK_TCP_RX AETHER_NETSTACK_TCP_TX
export AETHER_PERF_PROFILE=low
flags=()
runner=()
bin="$CARGO_TARGET_DIR/release/aether"
if [[ -n "$arch" ]]; then
    prefix="${MUSL_ROOT:?set MUSL_ROOT to the absolute musl cross toolchain directory}/bin/$target"
    [[ "$prefix" == /* && -x "$prefix-gcc" ]]
    triple=${target//-/_}
    export "CARGO_TARGET_${triple^^}_LINKER=$prefix-gcc"
    export "CC_$triple=$prefix-gcc" "CXX_$triple=$prefix-g++" "AR_$triple=$prefix-ar"
    export "BINDGEN_EXTRA_CLANG_ARGS_$triple=--target=$target --sysroot=$MUSL_ROOT/$target ${BINDGEN_EXTRA_CLANG_ARGS:-}"
    unset BINDGEN_EXTRA_CLANG_ARGS
    case "$arch" in
        arm64) runner=(qemu-aarch64) ;;
        armv7) runner=(qemu-arm); export RUSTFLAGS='--cfg libc_unstable_musl_v1_2_3' ;;
    esac
    flags=(--target "$target")
    bin="$CARGO_TARGET_DIR/$target/release/aether"
    if ((${#runner[@]})); then export "CARGO_TARGET_${triple^^}_RUNNER=${runner[0]}"; fi
fi
cargo test --release --locked "${flags[@]}" --lib -- netstack::tests:: socks:: quic:: modes::masque::
cargo build --release --locked "${flags[@]}" --bin aether
if [[ -n "$arch" ]]; then
    headers=$(readelf -l "$bin")
    [[ "$headers" != *INTERP* ]] || { echo 'Expected a static build' >&2; exit 1; }
fi
install -m 755 "$bin" "$work/dist/regionhop-warp"
python3 ../third-party-notices.py --target "$target" --output "$work/dist/NOTICES.txt"
{
    echo "$AETHER_TAG $commit $target"
    rustc -V
    printf 'patch-sha256 %s\n' "$(sha256sum < "$here/isolate.patch" | cut -d' ' -f1)"
} > "$work/dist/build-info.txt"
cp ../CHANGES.md "$work/dist/"
cd "$work/dist"
"${runner[@]}" ./regionhop-warp --version | grep -Fx "regionhop-warp ${AETHER_TAG#v}"
"${runner[@]}" ./regionhop-warp --help | grep -F -- '  --handshake-via <CC|url>'
sha256sum regionhop-warp LICENSE CHANGES.md NOTICES.txt build-info.txt source.tar.gz > SHA256SUMS
sha256sum --strict -c SHA256SUMS
if [[ -n "$arch" ]]; then
    name="regionhop-warp-$arch"
    tar -czf "$name.tar.gz" regionhop-warp LICENSE CHANGES.md NOTICES.txt build-info.txt source.tar.gz SHA256SUMS
    { sha256sum "$name.tar.gz"; sed -n "s/  regionhop-warp$/  $name/p" SHA256SUMS; } > pins
fi
mv -Tn "$work/dist" "$out"
test ! -e "$work/dist"
