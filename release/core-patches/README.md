# Maintained Psiphon Core patches

The build applies these changes to the exact revision in
[dependencies.env](../dependencies.env), never to a running installation or
the upstream repository. The bundle and corresponding Core source archive
are produced from that patched tree.

- `0001-native-socks-auth.patch`: opt-in RFC1929 credential verification
  in the native SOCKS listener, including rejection of no-auth and SOCKS4
  bypasses. Empty credentials retain upstream behavior. The focused Core
  tests use a loopback echo origin, not an actual Psiphon provider.

- `0002-native-socks-access.patch`: independent native SOCKS binding and
  peer IP access policy, without changing the upstream HTTP listener. Wildcard
  binding tests run only inside an isolated network namespace. Panel and
  firewall lifecycle acceptance must still be verified as a whole.

- `0003-native-http-policy.patch`: native managed HTTP forward/CONNECT,
  shared IP and credential enforcement, removal of direct URL relay for
  managed listeners, and preservation of buffered CONNECT payload. Legacy
  unmanaged HTTP listeners retain upstream behavior.

- `0004-native-socks-udp.patch`: SOCKS5 UDP ASSOCIATE with native udpgw
  and Packet Tunnel carriers, authenticated peer-scoped associations,
  provider-side DNS, and UDP/QUIC tests. The IP packet framing uses the
  existing upstream channel without a client-side TUN or new privilege.
  Actual provider capability remains deployment-specific.

- `0005-smart-optimization.patch`: exact same-region native tunnel
  comparison/promotion, generation-aware TCP/UDP draining and recovery,
  and immediate detection of a closed SSH mux. The shared measurement
  and decision package is staged from `panel/quality` by
  `apply-core-patches.sh`; the isolated real server test verifies
  promotion and predecessor restoration without provider credentials.

- `0006-concurrent-socks-negotiation.patch`: independently negotiates
  accepted SOCKS connections to avoid client-latency head-of-line blocking.
  Peer policy, credential verification, the existing negotiation deadline,
  TCP/UDP dispatch and synchronous listener API remain intact. Shutdown
  interrupts tracked pending negotiations as well as established connections.

- `0007-native-adaptive-tuning.patch`: opt-in adaptive native SSH receive
  credit and quality-aware proxy scheduling. Shared passive quality and
  scheduling logic is staged from `panel/quality`; channel credit accounting
  belongs to SSH, connection ownership and eligible-tunnel selection to Core.
  Existing fixed/inherited windows, peer transmit credit, packet channels,
  upstream control-plane selection and default round-robin remain intact.
  No service wrapper, extra probe loop or forced reconnect is introduced.

- `0008-smart-pool-optimization.patch`: per-generation Smart quality history,
  fair member selection, exact slot promotion and independent predecessor
  draining/recovery for native pools. Preserves the shared diagnostic budget,
  native recovery, provider eligibility and existing flows. New UDP associations
  follow member selection before reusing a carrier. Real signed server fixtures
  verify pool promotion and both natural drain and rollback.

Core modifications are distributed under the applicable upstream GPL-3.0
license; original notices are preserved. When updating the Core pin,
review/rebase the patch, rerun native listener tests, and validate the
remaining Location and provider acceptance.
