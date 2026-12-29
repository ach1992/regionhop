# Per-location WARP H3

## Choose an exit

In **Add location** or **Edit**, choose the output engine. Psiphon is the default for existing and new locations. WARP keeps the same Location ID, credentials, allowed addresses, and proxy ports. Use SOCKS5 (including UDP), HTTP forward/CONNECT or both. A switch can interrupt existing connections. If activation fails during a switch on a running location, the panel restores the previous configuration. Stopped locations are checked on startup.

- **Psiphon** carries customer traffic as before. Native Smart, pool and SSH controls apply to this mode.
- **WARP with a country** uses the selected bootstrap (Psiphon by default) as a temporary regional proxy for the handshake. Aether moves the H3 connection onto direct UDP to Cloudflare. RegionHop releases the helper and verifies WARP before serving. A successful migration does not guarantee an exit country.
- **WARP with Any** uses Direct when no custom method is selected. An explicit custom method also works without a country preference. The host's default route stays unchanged.
- **Fallback to Psiphon** is off by default. Enabling it allows customer traffic through Psiphon during an outage. It requires a working Psiphon deployment. A verified fallback can bootstrap a replacement. The temporary provider interface is separate from the WARP engine.

Select the dashboard WARP badge for the actual exit, IP, uptime, last check, recovery and error. A working WARP exit stays available during country correction. Unknown geography alone never forces a restart. Recovery can initially restore another WARP country when the requested one is unavailable. Avoid this mode if the exit must always match.

Psiphon bootstrap uses the [Psiphon country list](../README.md#available-regions). Select an external bootstrap method first to see the full ISO 3166-1 list. For the UAE, select **United Arab Emirates (AE)** and **Xray**, then paste a supported VLESS link with a UAE exit. Check the actual exit on the dashboard. **Any** does not request country correction. **Custom** still accepts other two-letter codes.

A ⚠ on the WARP badge opens details about the temporary connection. A custom bootstrap reporting another country (or an unknown country, shown as `?`, on a reachable connection) can still proceed. This observation belongs to the active handoff only. It does not change the requested country or verify the final exit. A failed connectivity check or lost proxy listener still stops setup.

## Temporary connections and groups

1. Open **Settings → Connection groups**, name a group after the shared account, and set its concurrency and gap. For one session at a time use **1** and start with **15 seconds**. Adjust the interval to match the service. This is a local setting, not a provider guarantee.
2. In **Add/Edit → WARP**, choose a country and a bootstrap method. Assign all configurations for the same account to the same group. Separate accounts can have independent queues. Without a group there is no shared limit. **Direct** selects **Any**.
3. Paste a configuration or load a local file. For HTTP CONNECT and SOCKS5 use a URL such as `socks5://user:password@host:1080`. Percent-encode special characters. For Xray provide a proxy outbound, a config with a proxy outbound, or a supported share link. For WireGuard provide one Interface and one Peer with keys, addresses, AllowedIPs and an endpoint. The bundled Xray runs a temporary userspace tunnel. Host DNS, routes and interfaces are unchanged. Host hooks are unsupported.
4. Authenticated **Edit** shows the saved Xray, WireGuard, SOCKS5 or HTTP configuration, including credentials. Avoid sharing the screen while editing. Switching methods clears the field. Returning to the original method restores its saved value. An empty configuration on edit retains the saved secret for the same method. The private registry, generated service configuration and backup contain the credentials. Protect them accordingly. CLI reads omit the credentials. CLI writes use `warp.bootstrap` (psiphon, direct, socks5, http, wireguard or xray), `warp.bootstrap_config` and `warp.group`.

The queue is shared by tunnel processes on one server. Admission and completion both start a gap. A crashed helper owner releases its slot and the next worker restarts the gap. Disconnected locations take priority over country corrections, with FIFO within each class. Queueing does not use the handshake timeout. If the original exit recovers, a waiting replacement releases its place even when country correction is still in backoff. A new location can remain queued after save. A busy group during a running switch can cause the previous configuration to be restored. Group limits apply to setup only. A working WARP exit stays active during corrections. Optional Psiphon fallback is separate and can carry traffic. The panel checks the temporary country for custom regional setups, closes the helper after handoff and checks the independent WARP exit again. A VPN provider may retain its session after local teardown.

## Recovery defaults

| Setting | Default | Behavior |
| --- | ---: | --- |
| Health check | 5 s | HTTPS through the active proxy, with a second destination on failure |
| Exit country | 60 s | Cloudflare trace through the proxy |
| Consecutive mismatches | 2 | Start a replacement while continuing to serve the current exit |
| Retry interval | 60 s | First retry after failed country correction, or return from fallback. Offline attempts use increasing delays up to this interval or 60 s, whichever is shorter |

Engine exit triggers recovery. A slow local negotiation can bring the next health check forward. A single failed geographic lookup does not count as a mismatch. See [session handling](#when-probes-disagree-with-customer-traffic) for cutover behavior. WARP requires usable UDP and Cloudflare connectivity. Check Psiphon availability, the activation error and the location log when regional setup fails. To return to native service, edit the engine back to Psiphon.

## Installation, identity and trust

On Linux amd64, arm64 and armv7 the installer fetches a separate static **RegionHop WARP** archive from the [pinned RegionHop release](../release/dependencies.env). This independent AGPLv3 build is derived from [Aether v2.5.0](https://github.com/CluvexStudio/Aether/releases/tag/v2.5.0). Each archive includes the corresponding modified source, license, change notice, build details and third-party notices. The installer verifies [both archive and executable](../release/aether.sha256) and installs the license and notices next to the engine. The internal path stays `core/aether` for compatibility. A missing first download leaves Psiphon available. Retry the installation to repair missing files. An update that cannot stage the required replacement preserves the existing installation.

First WARP use registers a MASQUE device with Cloudflare. Its private identity is stored in the location data directory as warp.toml (0600), reused on restart and preserved on updates. Recovery can ask Aether to refresh an existing identity or replace a refused one. Repairs use a private copy. The worker checks its listener, verifies the replacement exit after helper teardown and checks that the saved identity has not changed before committing a refreshed copy. A failed or abandoned handoff preserves the previous file. The portable panel backup includes engine settings, not device keys. Restoring onto a fresh host can register a new device. Removing a location removes its local data, without remote device revocation. Do not post identities or deployment configs in support requests.

Use a trusted host. The temporary helper and Aether expose anonymous loopback sockets in the host network namespace. Isolate untrusted local users and workloads. Keep the existing firewall and service sandbox. No manual systemd override is needed. Remove any experimental per-instance ExecStart override before using the integrated mode.

Country checks use Cloudflare trace over the location proxy. If the first lookup fails, RegionHop tries a second trace endpoint and then api.country.is. During handoff the worker uses a new probe before and after releasing the helper. Each trace can take up to six seconds within the existing setup deadline. Routine country checks keep their two-second per-source timeout. Only Cloudflare trace can confirm WARP. A country lookup alone cannot authorize a cutover.

When a verified Cloudflare trace disagrees with a requested WARP country, RegionHop queries Country.is and IPLocation.net in parallel through the same proxy. Both receive the exact public exit IP in the URL. Only replies for that IP count. The two Cloudflare endpoints share one vote. Agreement from two of the three services determines the country, including before a healthy connection is replaced. Different services can share data sources. A majority is an estimate, not proof of physical location.

Without consensus, the panel shows ⚠ and keeps the working exit. A missing trace country or an external lookup alone cannot trigger correction. After the configured consecutive mismatches the first correction starts immediately. Failed corrections retry after 1, 5, 15, 30 and then 60 minutes by default. The configured interval sets the first delay and a floor for later ones. Unknown results pause correction without resetting the delay. A confirmed match or a new active worker resets it. Before switching for a mismatch, the manager rechecks the original exit. A match or inconclusive geography cancels the switch. A reachability confirmation cannot clear country history. If a country trace times out but HTTPS responds, the first inconclusive lookup for a configured country gets an early retry on the next health interval. Further misses use the normal country schedule. The retry timer for partial connectivity is independent of country backoff.

## Applying worker updates

Updating the panel alone leaves running WARP workers on their existing code.
To activate relay, DNS and recovery changes, restart one location at a time
during a maintenance window. Active streams on that location can disconnect.
Check the actual exit country, WARP state and a real proxy request before
moving on. A worker can restore connectivity before the country matches.

## Reachability and DNS

Health probes reuse connections within one worker generation. At the first regular check and then on the first regular check at least 30 seconds after the previous fresh sample, the worker closes idle probe connections. This tests new connection setup without adding a polling loop or closing customer sockets. A slow HTTPS response establishes reachability, but repeated slow confirmations can trigger a comparison. Each round staggers two HTTPS destinations. The first tries example.com and the confirmation tries api.country.is. Both use www.cloudflare.com as the alternate. A failed local SOCKS negotiation can request an early fresh check, but cannot force a restart. After a 2–4 second miss, the manager schedules a fresh confirmation after 250 ms. Requests still in flight retain their place in the queue while the independent confirmation starts with a 4-second budget. The first valid response from either round establishes reachability only. It cannot verify WARP or the country. Worker exit or replacement cancels outstanding checks.

When the current worker reports at least 64 KiB of relay progress during confirmation (both directions combined), pending HTTPS requests get up to 10 extra seconds once. TCP counts each relay write. Small transfers across clients contribute immediately, without waiting for a per-connection byte threshold or EOF. Each TCP relay direction starts with a 4 KiB buffer that can grow to 64 KiB when full. Bulk TCP can then use Linux splice, counting completed writes. Each location allows up to GOMAXPROCS simultaneous splice pipes (two descriptors each). Other flows continue with buffered I/O. Progress already reported before confirmation and reports from other workers do not count. Progress can reflect buffering and never establishes health. Both rounds still require a real HTTP response. Explicit failures can finish earlier. Worker exit, listener loss and inactive WARP retain their separate recovery paths.

From the first ordinary reachability check, silent failure normally takes 6.25–8.25 seconds to confirm, or about 16.25–18.25 seconds with grace, excluding polling, country checks and scheduling. Increasing the Health check interval only spaces out checks. The journal distinguishes grace, delayed responses and misses. After a failed two-round check it records aggregate bytes sent and received for that cycle without client or destination details.

### When probes disagree with customer traffic

- If both rounds fail but this WARP engine reports downstream data during the cycle, it stays available for existing and new clients. The next check uses a fresh connection. The journal records the inconclusive result. The last successful check, exit and geography stay unchanged.
- If two such cycles in a row also see failed client connection setups without a successful TCP setup, the manager prepares a verified replacement while continuing to serve. Setup failures between polls count once. A successful setup breaks a failure streak. Canceled setup contexts, explicit SOCKS refusals, policy denials, unsupported requests and losing cached-IP attempts do not count as route failures. A configured country must match. A new successful setup can cancel this early recovery.
- Independently, three consecutive impaired cycles trigger a comparison even if some TCP setups succeed. Each cycle requires an initial miss followed by failed HTTPS confirmation or a winning HTTPS request taking over four seconds. A timely success clears the streak. After an impaired cycle the next poll starts fresh. This evidence belongs to one worker. Silent failure retains its urgent path.
- For either partial recovery, the original keeps serving while a candidate starts through the usual group queue. After WARP and country verification, both routes try fresh HTTPS against the same staggered destinations in parallel for up to four seconds. Only a passing candidate and a failing original allow a switch. If both fail, the normal partial retry delay applies. A successful SOCKS setup alone cannot cancel sustained degradation. The journal includes aggregate connection outcomes, byte counts, timing, the stage reached by slow or failed fresh HTTPS attempts and the comparison result. These observations cannot identify packet loss or its physical location on their own.
- If two rounds fail without downstream progress, the manager reports reconnecting and starts urgent recovery. It continues offering the original WARP listener to clients while waiting in the group or starting a candidate. A dead path can still fail or time out. The manager checks the original again for up to four seconds before cutover. A fresh HTTPS response or new downstream data cancels a silent-route replacement. Idle sessions, successful SOCKS setup alone and uploads buffered locally do not prevent recovery. A verified replacement takes over new connections in one step. Buffered downloads can defer recovery. Counters are local evidence, not end-to-end acknowledgements.
- Active SOCKS TCP, UDP associations and HTTP streams retain their original WARP engine during recovery and country switches. Engines stop when their last session ends. Long-lived sessions can keep multiple engines resident after actual switches. Engine failure, listener loss, inactive WARP, fallback teardown and service shutdown can still interrupt traffic. Restart workers individually to activate the change.

For hostname-based SOCKS5 CONNECT and HTTP traffic, each verified WARP worker caches IPv4 answers in memory by default. Queries go to 1.1.1.1 via that worker's SOCKS5 UDP relay. No system resolver is needed. A worker change, observed exit IP or country change, or shutdown invalidates the cache. Psiphon fallback, literal IPs and client UDP bypass it.

The cache holds up to 1,024 names. Concurrent misses for one name share a query, with at most 32 queries pending. Entries expire at the shortest applicable TTL including aliases, capped at one hour. Requests in the last 20% of that lifetime (up to 30 seconds) trigger background refresh. Cold queries can add up to 1.5 seconds. Unusable answers or capacity pressure leave resolution to Aether. An explicit IP failure triggers a hostname retry. If the IP request is still pending after three seconds, the same worker starts the hostname retry while allowing the original CONNECT up to ten seconds in total. The first successful socket carries the traffic. The other socket closes before any client payload is forwarded. This can briefly open two TCP connections to the destination on slow routes.

This can reduce repeated connection setup time. Client TLS, established streams and physical route latency are unchanged. Measure cold and warm requests separately and check sustained throughput before rollout.

For the Cloudflare connectivity check host `cp.cloudflare.com`, hostname
CONNECT first looks up AAAA through the same worker (up to 900 ms inside
the existing 1.5 s DNS budget). A missing or unusable IPv6 answer falls
back to A. A slow or failed cached connection follows the same hostname retry rules.
The original destination, port and TLS verification stay with the client.
RegionHop never synthesizes a 204 or moves the probe to another exit.
Literal IP requests, UDP, Psiphon and other hosts keep their existing
behavior. A destination can challenge both families while WARP remains
healthy. A challenge is not a reason to restart the location.

## Isolated WARP engine build

The [upload isolation patch](../release/warp-engine/isolate.patch) keeps the existing
per-stream byte budget. A busy sender waits for space on its own stream
before joining the shared channel, so its backlog cannot suspend unrelated
TCP or UDP submissions. It sets no speed limit and changes no health timers.
Network congestion can still delay packets.

From the repository root, run `release/warp-engine/build.sh /tmp/regionhop-candidate`
with a new output path. Use native Linux with a recent stable Rust toolchain
(tested on x86_64 with Rust 1.99), Cargo, C/C++ build tools, CMake, libclang
and headers, Perl, Python 3, curl, patch and GNU tools. The first build
downloads the pinned upstream archive and locked Cargo dependencies.
Use a fresh absolute `CARGO_TARGET_DIR` for an optional build cache.

The build runs in-memory stream tests and upstream proxy and transport tests.
It writes `regionhop-warp`, the modified source archive, licenses, notices,
build information and `SHA256SUMS` into the new directory. It uses the
default upstream features for RegionHop's H3 path. It does not build Tor
or install or start a service. No production profile is required. See
[changes and source rebuild](../release/warp-engine/CHANGES.md).

### Refreshing the static packages

Use a Linux x86_64 builder with the native prerequisites, Rust 1.99,
binutils, qemu-user and the three Rust targets below. Set `MUSL_ROOT` to
the absolute unpacked [gcc-15 cross toolchain](https://github.com/AmanoTeam/musl-gcc-cross/releases/tag/gcc-15)
directory (x86_64 GNU host archive SHA-256
`998dcf53e2ee6769390138bfcef1bef34079e2bb78f8cff166f2948f3f568020`).
Supply Linux UAPI headers for each target under `$MUSL_ROOT/<target>/include`
including the corresponding architecture's `asm`, `asm-generic` and `linux`.
Run as an unprivileged builder.

```bash
set -e
rustup target add x86_64-unknown-linux-musl aarch64-unknown-linux-musl armv7-unknown-linux-musleabihf
export CARGO_PROFILE_RELEASE_LTO=off CARGO_PROFILE_RELEASE_CODEGEN_UNITS=16
dist=$(mktemp -d)
export CARGO_TARGET_DIR="$dist/target"
for arch in amd64 arm64 armv7; do
  release/warp-engine/build.sh "$dist/$arch" "$arch"
done
cat "$dist"/{amd64,arm64,armv7}/pins > "$dist/aether.sha256"
```

Review the new pins in `release/aether.sha256` together with the engine
source and the hosting `WARP_ENGINE_TAG` in `release/dependencies.env`.
Attach all three `regionhop-warp-*.tar.gz` files to that draft release and
verify each using those pins before publication. They have their own
manifest, separate from the main bundles' `SHA256SUMS`. Later panel
releases reuse the pinned engine. Keep its assets and tag available.
