#!/usr/bin/env bash
# Compile once. Each scenario has private network, mounts and scratch space.
set -euo pipefail
core=$(realpath "${1:?usage: native-udp-server.sh PATCHED_CORE}")
work=$(mktemp -d)
trap 'sudo rm -rf -- "$work"' EXIT
(cd "$core" && GOTOOLCHAIN=local CGO_ENABLED=0 go test -mod=vendor -c -o "$work/server.test" ./psiphon/server)
printf 'nameserver 192.0.2.2\n' > "$work/resolv.conf"
parent=$(readlink /proc/self/ns/net)

run_case() {
  local work=$1 parent=$2 spec=$3 kind scenario carrier test dir log
  IFS=: read -r kind scenario carrier <<< "$spec"
  case "$kind" in
    udp) test=TestRegionHopNativeUDPServer ;;
    smart|tuned) test=TestRegionHopNativeSmartSelection ;;
    tuning) test=TestRegionHopNativeAdaptiveTuning ;;
    pool) test=TestRegionHopNativeSmartPool ;;
    *) return 1 ;;
  esac
  dir=$(mktemp -d "$work/XXXXXX") || return 1
  log=$dir/output
  echo "Starting $spec"
  if sudo unshare -n -m --propagation private bash -c '
    set -euo pipefail
    [[ "$(readlink /proc/self/ns/net)" != "$2" ]]
    export TMPDIR="$3" REGIONHOP_PARENT_NETNS="$2"
    ip link set lo up
    last=4
    timeout=180s
    case "$4" in
      udp)
        mount --bind "$1/resolv.conf" /etc/resolv.conf
        last=2
        timeout=120s
        export REGIONHOP_NATIVE_TEST_DNS=1 REGIONHOP_NATIVE_UDP_SERVER="$5" ;;
      smart|tuned)
        export REGIONHOP_NATIVE_SMART_SERVER=1 REGIONHOP_NATIVE_SMART_SCENARIO="$5" REGIONHOP_NATIVE_SMART_CARRIER="$6"
        if [[ $4 == tuned ]]; then export REGIONHOP_NATIVE_SMART_TUNING=1; fi ;;
      tuning)
        timeout=15m
        export REGIONHOP_NATIVE_TUNING_SERVER=1 REGIONHOP_NATIVE_TUNING_ORDER="$5" ;;
      pool)
        # Pool fixtures create deep Unix socket paths in unique Go temp dirs.
        export TMPDIR=/tmp
        last=5
        export REGIONHOP_NATIVE_SMART_POOL=1 REGIONHOP_NATIVE_SMART_POOL_SCENARIO="$5" ;;
    esac
    for ((n=2;n<=last;n++)); do ip addr add "192.0.2.$n/32" dev lo; done
    if [[ $4 != pool ]]; then ip -6 addr add 2001:db8::2/128 dev lo nodad; fi
    exec "$1/server.test" -test.v -test.count=1 -test.run "^$7$" -test.timeout="$timeout"
  ' _ "$work" "$parent" "$dir" "$kind" "$scenario" "$carrier" "$test" >"$log" 2>&1 &&
    grep -qF -- "--- PASS: $test (" "$log" &&
    { [[ $kind != tuning ]] || { grep -qF "TUNING_CASE $scenario" "$log" && grep -qF -- '--- PASS: TestRegionHopNativeAdaptiveClient (' "$log"; }; }; then
    echo "PASS $spec"
  else
    echo "FAILED $spec" >&2
    cat "$log" >&2
    return 1
  fi
}
export -f run_case
# Start the long simulated RTT cases first. xargs waits for every child and
# returns nonzero on any failed case, including missing or skipped tests.
printf '%s\n' tuning:{combined,pool-aware,pool-rr,window-fixed,window-adaptive} \
  smart:{invalid,rollback,drain,no-improvement,cancel-incumbent,cancel-candidate,cancel-establishment}:udpgw \
  smart:drain:{mixed,reverse-mixed} tuned:{drain,rollback}:udpgw \
  pool:{rollback,drain} udp:{udpgw,unsupported,packet} |
  xargs -n 1 -P 4 bash -euo pipefail -c 'run_case "$@"' _ "$work" "$parent"
