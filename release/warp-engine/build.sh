#!/usr/bin/env bash
# Standalone native Linux candidate. Never install or publish from this script.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
source "$here/../dependencies.env"
[[ $AETHER_TAG == v2.5.0 ]] || { echo "Revalidate the engine pin and patch first" >&2; exit 1; }
commit=88393a60b4976f334446ce59f125fa7426fa4ec7
digest=95d46c307d8f607790ed707c3ab1bce12128e2575273ba69a014cf9ac02d8653
out=${1:?usage: build.sh NEW_OUTPUT_DIRECTORY}
[[ $(uname -s) == Linux && $# == 1 ]]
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
target=$(rustc -vV | awk '/^host: / {print $2}')
unset AETHER_NETSTACK_TCP_RX AETHER_NETSTACK_TCP_TX
export AETHER_PERF_PROFILE=low
cargo test --release --locked --lib -- netstack::tests:: socks:: quic:: modes::masque::
cargo build --release --locked --bin aether
install -m 755 "$CARGO_TARGET_DIR/release/aether" "$work/dist/regionhop-warp"
python3 ../third-party-notices.py --target "$target" --output "$work/dist/NOTICES.txt"
{
    echo "$AETHER_TAG $commit $target"
    rustc -V
    printf 'patch-sha256 %s\n' "$(sha256sum < "$here/isolate.patch" | cut -d' ' -f1)"
} > "$work/dist/build-info.txt"
cp ../CHANGES.md "$work/dist/"
cd "$work/dist"
./regionhop-warp --version | grep -Fx "regionhop-warp ${AETHER_TAG#v}"
./regionhop-warp --help | grep -F -- '  --handshake-via <CC|url>'
sha256sum regionhop-warp LICENSE CHANGES.md NOTICES.txt build-info.txt source.tar.gz > SHA256SUMS
sha256sum --strict -c SHA256SUMS
mv -Tn "$work/dist" "$out"
test ! -e "$work/dist"
