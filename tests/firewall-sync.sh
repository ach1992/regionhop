#!/usr/bin/env bash
# Real kernel firewall regression in a disposable network namespace.
# Never run the managed script in the host's network namespace.
set -euo pipefail
repo=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
(cd "$repo/panel" && go build -mod=readonly -o "$work/psi-panel" .)
awk '/sync-firewall\.sh" <<.EOF.$/{f=1;next} /^EOF$/{if(f){exit}} f' "$repo/install.sh" > "$work/sync.sh"
test -s "$work/sync.sh"
sed -i -e "s#__REGISTRY__#$work/tunnels.json#" -e "s#__PANEL__#$work/psi-panel#" -e "s#/run/regionhop-firewall.lock#$work/firewall.lock#" "$work/sync.sh"
chmod 0700 "$work/sync.sh"
mkdir "$work/bin"
cat > "$work/bin/systemctl" <<'SCRIPT'
#!/bin/sh
# Only used when an unrelated listener occupies a fixture port.
printf '0\n'
SCRIPT
chmod 0700 "$work/bin/systemctl"
cat > "$work/tunnels.json" <<'JSON'
[
 {"name":"local","region":"US","socks_port":29101},
 {"name":"allowed","region":"DE","socks_port":29102,"http_port":29103,"protocols":["socks5","http"],"network_access":"allowlist","allowed_cidrs":["192.0.2.2","2001:db8::2"]},
 {"name":"public","region":"DE","socks_port":29104,"network_access":"public"}
]
JSON
cat > "$work/namespace.sh" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
work="$1"
export PATH="$work/bin:$PATH" XTABLES_LOCKFILE="$work/xtables.lock"
server="" peer=""
trap 'if [[ -n "$server" ]]; then kill "$server" 2>/dev/null || true; wait "$server" 2>/dev/null || true; fi; if [[ -n "$peer" ]]; then kill "$peer" 2>/dev/null || true; wait "$peer" 2>/dev/null || true; fi' EXIT
ip link set lo up
iptables -w -A INPUT -p tcp --dport 29199 -j DROP
ip6tables -w -A INPUT -p tcp --dport 29199 -j DROP
"$work/sync.sh"
"$work/sync.sh"
for cmd in iptables ip6tables; do
  rules=$("$cmd" -S REGIONHOP-SOCKS)
  grep -q -- '--dport 29101' <<<"$rules"
  grep -q -- '--dport 29102' <<<"$rules"
  grep -q -- '--dport 29103' <<<"$rules"
  if grep -q -- '--dport 29104' <<<"$rules"; then echo "public port has managed rules" >&2; exit 1; fi
  if grep -q -- '--dport 29199' <<<"$rules"; then echo "unrelated port has managed rules" >&2; exit 1; fi
  test "$("$cmd" -S INPUT | grep -c -- '-j REGIONHOP-SOCKS')" = 1
  "$cmd" -C INPUT -p tcp --dport 29199 -j DROP
done
# Establish isolated veth peers. No default route, physical device, or
# production host is used. Both source families are tested with real sockets.
unshare -n sleep 60 &
peer=$!
for i in $(seq 1 50); do
  [[ "$(readlink "/proc/$peer/ns/net" 2>/dev/null || true)" != "$(readlink /proc/self/ns/net)" ]] && break
  sleep .05
done
ip link add rh-srv type veth peer name rh-peer
ip link set rh-peer netns "$peer"
ip addr add 192.0.2.1/24 dev rh-srv
ip -6 addr add 2001:db8::1/64 dev rh-srv nodad
ip link set rh-srv up
nsenter -t "$peer" -n ip link set lo up
nsenter -t "$peer" -n ip link set rh-peer up
for n in 2 3; do
  nsenter -t "$peer" -n ip addr add "192.0.2.$n/24" dev rh-peer
  nsenter -t "$peer" -n ip -6 addr add "2001:db8::$n/64" dev rh-peer nodad
done
python3 -u - <<'PY' > "$work/listener.log" &
import socket,selectors
sel=selectors.DefaultSelector()
for port in (29101,29102,29103,29104):
    s=socket.socket(socket.AF_INET6,socket.SOCK_STREAM)
    s.setsockopt(socket.SOL_SOCKET,socket.SO_REUSEADDR,1)
    s.setsockopt(socket.IPPROTO_IPV6,socket.IPV6_V6ONLY,0)
    s.bind(("::",port));s.listen();sel.register(s,selectors.EVENT_READ)
print("READY",flush=True)
while True:
    for key,_ in sel.select():
        c,_=key.fileobj.accept()
        c.sendall(b"OK");c.close()
PY
server=$!
for i in $(seq 1 50); do grep -q READY "$work/listener.log" && break; sleep .05; done
grep -q READY "$work/listener.log"
nsenter -t "$peer" -n python3 - <<'PY'
import socket
for family,dst,allow,deny in ((socket.AF_INET,"192.0.2.1","192.0.2.2","192.0.2.3"),(socket.AF_INET6,"2001:db8::1","2001:db8::2","2001:db8::3")):
    for port,src,want in ((29101,allow,False),(29102,allow,True),(29102,deny,False),(29103,allow,True),(29103,deny,False),(29104,deny,True)):
        with socket.socket(family,socket.SOCK_STREAM) as s:
            s.settimeout(1)
            s.bind((src,0))
            try:
                s.connect((dst,port))
                got=s.recv(2)==b"OK"
            except OSError:
                got=False
            assert got==want,(dst,port,src,want,got)
print("Real IPv4/IPv6 socket policy passed")
PY
# A competing process must not have its listener blocked. A removed
# location's rules must disappear without touching unrelated host rules.
printf '[{"name":"conflict","socks_port":29102}]\n' > "$work/tunnels.json"
"$work/sync.sh"
for cmd in iptables ip6tables; do
  if "$cmd" -S REGIONHOP-SOCKS | grep -q -- '--dport 29102'; then echo "competing listener was claimed" >&2; exit 1; fi
  "$cmd" -C INPUT -p tcp --dport 29199 -j DROP
done
kill "$server"; wait "$server" 2>/dev/null || true; server=""
"$work/sync.sh"
for cmd in iptables ip6tables; do
  "$cmd" -S REGIONHOP-SOCKS | grep -q -- '--dport 29102'
  if "$cmd" -S REGIONHOP-SOCKS | grep -q -- '--dport 29101'; then echo "removed port still has rules" >&2; exit 1; fi
done
# Invalid registry must not flush already committed rules.
printf '[{"name":"broken","socks_port":99999}]\n' > "$work/tunnels.json"
if "$work/sync.sh"; then echo "invalid plan unexpectedly accepted" >&2; exit 1; fi
iptables -S REGIONHOP-SOCKS | grep -q -- '--dport 29102'
ip6tables -S REGIONHOP-SOCKS | grep -q -- '--dport 29102'
echo "Isolated firewall creation, policy, conflict, removal and invalid-plan regression passed"
SCRIPT
if [[ ${REGIONHOP_ROOT_NETNS:-0} == 1 ]]; then
  # CI has a dedicated runner and invokes this through sudo when necessary.
  test "$EUID" = 0
  unshare -n bash "$work/namespace.sh" "$work"
else
  unshare -Urn bash "$work/namespace.sh" "$work"
fi
