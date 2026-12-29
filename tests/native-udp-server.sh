#!/usr/bin/env bash
# Run the real pinned Psiphon server in a disposable namespace, never the
# host's network or mount namespace. No external provider/credentials.
set -euo pipefail
# A successful test process may still mean no matching tests or a skip.
require_pass() {
  awk -v test="$1" '{print; if ($1=="---" && $2=="PASS:" && $3==test) ok=1}
    END {if (!ok) {print "Missing PASS for " test > "/dev/stderr"; exit 1}}'
}

core=$(realpath "${1:?usage: native-udp-server.sh PATCHED_CORE}")
work=$(mktemp -d)
cleanup() { sudo rm -rf -- "$work"; }
trap cleanup EXIT
mkdir "$work/tmp"
(cd "$core" && GOTOOLCHAIN=local CGO_ENABLED=0 go test -mod=vendor -c -o "$work/server.test" ./psiphon/server)
printf 'nameserver 192.0.2.2\n' > "$work/resolv.conf"
parent=$(readlink /proc/self/ns/net)
for mode in udpgw unsupported packet; do
  sudo unshare -n -m --propagation private bash -c '
    set -euo pipefail
    [[ "$(readlink /proc/self/ns/net)" != "$2" ]]
    mount --bind "$1/resolv.conf" /etc/resolv.conf
    ip link set lo up
    ip addr add 192.0.2.2/32 dev lo
    ip -6 addr add 2001:db8::2/128 dev lo nodad
    export TMPDIR="$1/tmp" REGIONHOP_PARENT_NETNS="$2"
    export REGIONHOP_NATIVE_TEST_DNS=1 REGIONHOP_NATIVE_UDP_SERVER="$3"
    exec "$1/server.test" -test.v -test.count=1 -test.run "^TestRegionHopNativeUDPServer$" -test.timeout=120s
  ' _ "$work" "$parent" "$mode" | require_pass TestRegionHopNativeUDPServer
done

# The same compiled server also validates exact quality promotion, draining
# and rollback of live TCP/UDP flows without contacting a provider.
for spec in rollback:udpgw drain:udpgw cancel-incumbent:udpgw cancel-candidate:udpgw cancel-establishment:udpgw no-improvement:udpgw invalid:udpgw drain:mixed drain:reverse-mixed; do
  scenario=${spec%:*}
  carrier=${spec#*:}
  sudo unshare -n -m --propagation private bash -c '
    set -euo pipefail
    [[ "$(readlink /proc/self/ns/net)" != "$2" ]]
    ip link set lo up
    for n in 2 3 4; do ip addr add "192.0.2.$n/32" dev lo; done
    ip -6 addr add 2001:db8::2/128 dev lo nodad
    export TMPDIR="$1/tmp" REGIONHOP_PARENT_NETNS="$2" REGIONHOP_NATIVE_SMART_SERVER=1
    export REGIONHOP_NATIVE_SMART_SCENARIO="$3" REGIONHOP_NATIVE_SMART_CARRIER="$4"
    exec "$1/server.test" -test.v -test.count=1 -test.run "^TestRegionHopNativeSmartSelection$" -test.timeout=180s
  ' _ "$work" "$parent" "$scenario" "$carrier" | require_pass TestRegionHopNativeSmartSelection
done

# Exercise both optimizers on the same signed native paths as the fixed/RR
# baseline. No performance claim is inferred merely from test success.
sudo unshare -n -m --propagation private bash -c '
  set -euo pipefail
  [[ "$(readlink /proc/self/ns/net)" != "$2" ]]
  ip link set lo up
  for n in 2 3 4; do ip addr add "192.0.2.$n/32" dev lo; done
  ip -6 addr add 2001:db8::2/128 dev lo nodad
  export TMPDIR="$1/tmp" REGIONHOP_PARENT_NETNS="$2" REGIONHOP_NATIVE_TUNING_SERVER=1
  exec "$1/server.test" -test.v -test.count=1 -test.run "^TestRegionHopNativeAdaptiveTuning$" -test.timeout=15m
' _ "$work" "$parent" | require_pass TestRegionHopNativeAdaptiveTuning

# The two new optimizers must also coexist with Smart promotion and draining
# of existing single-tunnel connections.
for scenario in drain rollback; do
  sudo unshare -n -m --propagation private bash -c '
    set -euo pipefail
    [[ "$(readlink /proc/self/ns/net)" != "$2" ]]
    ip link set lo up
    for n in 2 3 4; do ip addr add "192.0.2.$n/32" dev lo; done
    ip -6 addr add 2001:db8::2/128 dev lo nodad
    export TMPDIR="$1/tmp" REGIONHOP_PARENT_NETNS="$2" REGIONHOP_NATIVE_SMART_SERVER=1
    export REGIONHOP_NATIVE_SMART_SCENARIO="$3" REGIONHOP_NATIVE_SMART_CARRIER=udpgw REGIONHOP_NATIVE_SMART_TUNING=1
    exec "$1/server.test" -test.v -test.count=1 -test.run "^TestRegionHopNativeSmartSelection$" -test.timeout=180s
  ' _ "$work" "$parent" "$scenario" | require_pass TestRegionHopNativeSmartSelection
done

# Exercise exact multi-member promotion, healthy sibling traffic, independently
# owned UDP associations, natural retirement and predecessor recovery.
for scenario in rollback drain; do
  sudo unshare -n -m --propagation private bash -c '
    set -euo pipefail
    [[ "$(readlink /proc/self/ns/net)" != "$2" ]]
    ip link set lo up
    for n in 2 3 4 5; do ip addr add "192.0.2.$n/32" dev lo; done
    export TMPDIR=/tmp REGIONHOP_PARENT_NETNS="$2" REGIONHOP_NATIVE_SMART_POOL=1
    export REGIONHOP_NATIVE_SMART_POOL_SCENARIO="$3"
    exec "$1/server.test" -test.v -test.count=1 -test.run "^TestRegionHopNativeSmartPool$" -test.timeout=180s
  ' _ "$work" "$parent" "$scenario" | require_pass TestRegionHopNativeSmartPool
done
