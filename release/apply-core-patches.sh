#!/usr/bin/env bash
# Apply only the maintained fork's patches to a disposable exact Core checkout.
set -euo pipefail
release_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source "$release_dir/dependencies.env"
core=${1:?usage: apply-core-patches.sh CORE_CHECKOUT}
test "$(git -C "$core" rev-parse HEAD)" = "$PSIPHON_COMMIT"
test -z "$(git -C "$core" status --porcelain)"
for patch in "$release_dir"/core-patches/*.patch; do
  git -C "$core" apply --check "$patch"
  git -C "$core" apply --index "$patch"
done

# One implementation for manual panel and exact native-tunnel measurements.
# Stage it so the signed release source archive includes the same code.
quality="$core/psiphon/common/regionhopquality"
mkdir -p "$quality"
cp "$release_dir"/../panel/quality/*.go "$quality/"
git -C "$core" add -- psiphon/common/regionhopquality
