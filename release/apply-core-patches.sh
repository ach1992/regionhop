#!/usr/bin/env bash
# Apply only the maintained fork's patches to a disposable exact Core checkout.
set -euo pipefail
release_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source "$release_dir/dependencies.env"
core=${1:?usage: apply-core-patches.sh CORE_CHECKOUT}
test "$(git -C "$core" rev-parse HEAD)" = "$PSIPHON_COMMIT"
test -z "$(git -C "$core" status --porcelain)"
patch="$release_dir/core-patches/0001-native-socks-auth.patch"
git -C "$core" apply --check "$patch"
git -C "$core" apply --index "$patch"
