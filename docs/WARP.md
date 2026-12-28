# Per-location WARP H3

## Choose an exit

In **Add location** or **Edit**, choose the output engine. Psiphon is the default for existing and new locations. WARP keeps the same Location ID, credentials, allowed addresses, and proxy ports. Use SOCKS5 (including UDP), HTTP forward/CONNECT or both. A switch can interrupt existing connections. If activation fails during a switch on a running location, the panel restores the previous configuration. Stopped locations are checked on startup.

- **Psiphon** carries customer traffic as before. Native Smart, pool and SSH controls apply to this mode.
- **WARP with a country** uses the selected bootstrap provider (Psiphon by default, or Hola) as a temporary regional proxy for the handshake. Aether moves the H3 connection onto direct UDP to Cloudflare. RegionHop releases the helper and verifies WARP before serving. A successful migration does not guarantee an exit country.
- **WARP with Any** connects without a regional helper. The host's default route stays unchanged.
- **Fallback to Psiphon** is off by default. Enabling it allows customer traffic through Psiphon during an outage. It requires a working Psiphon deployment. A verified fallback can bootstrap a replacement. The temporary provider interface is separate from the WARP engine.

Select the dashboard WARP badge for the actual exit, IP, uptime, last check, recovery and error. A working WARP exit stays available during country correction. Unknown geography alone never forces a restart. Recovery can initially restore another WARP country when the requested one is unavailable. Avoid this mode if the exit must always match.

## Hola bootstrap

Choose WARP and a specific country, then select **Hola**. The saved provider is used on initial connection and recovery. The CLI field is `warp.provider` with value `hola`. Omitting the setting defaults to Psiphon for new locations. Any skips the bootstrap step. Psiphon fallback remains independent and off by default.

RegionHop launches the pinned [hola-proxy client](https://github.com/snawoot-proxies-forks/hola-proxy/tree/0da041d7844a9ed4b14a97c20dcafbb83583d493) on a temporary loopback HTTP port. It checks the observed country before handing the proxy to Aether. A mismatch or unknown country aborts that attempt. This avoids treating a provider's default exit as the requested region. The helper stops before the WARP exit is verified for service. Hola never serves as the customer traffic fallback.

Concurrent Hola setups sharing one executable wait their turn because the service may reject simultaneous direct sessions from the same IP. This does not serialize established WARP traffic. Availability varies by country. The client is unofficial. Check provider terms before using it and isolate untrusted local workloads from bootstrap sockets.

## Recovery defaults

| Setting | Default | Behavior |
| --- | ---: | --- |
| Health check | 5 s | HTTPS through the active proxy, with a second destination on failure |
| Exit country | 60 s | Cloudflare trace through the proxy |
| Consecutive mismatches | 2 | Start a replacement while continuing to serve the current exit |
| Retry interval | 60 s | Retry correction or return from fallback. Offline attempts use increasing delays up to this interval or 60 s, whichever is shorter |

Engine exit and confirmed local stalls can trigger earlier recovery. A single failed geographic lookup does not count as a mismatch. Existing flows may need to reconnect on cutover. WARP requires usable UDP and Cloudflare connectivity. Check Psiphon availability, the activation error and the location log when regional setup fails. To return to native service, edit the engine back to Psiphon.

## Installation, identity and trust

RegionHop's install and update procedures fetch the pinned [Aether release](https://github.com/CluvexStudio/Aether/releases/tag/v2.5.0) directly from upstream on supported Linux targets (amd64, arm64, armv7). Archive and executable hashes are tracked in [the manifest](../release/aether.sha256). Upstream license and third-party notices are installed alongside the executable. Aether is AGPLv3. RegionHop does not bundle it into its binary release archives. A missing first download leaves Psiphon available. Retry the installation to repair missing files. An update that cannot stage the required replacement preserves the existing installation.

First WARP use registers a MASQUE device with Cloudflare. Its private identity is stored in the location data directory as warp.toml (0600), reused on restart and preserved on updates. Recovery can ask Aether to refresh an existing identity or replace a refused one. Failed repairs retain the previous file. The portable panel backup includes engine settings, not device keys. Restoring onto a fresh host can register a new device. Removing a location removes its local data, without remote device revocation. Do not post identities or deployment configs in support requests.

Use a trusted host. The temporary helper and Aether expose anonymous loopback sockets in the host network namespace. Isolate untrusted local users and workloads. Keep the existing firewall and service sandbox. No manual systemd override is needed. Remove any experimental per-instance ExecStart override before using the integrated mode.

Country checks use Cloudflare trace over the location proxy. If the first lookup fails, RegionHop tries a second trace endpoint and then api.country.is. Only Cloudflare trace can confirm WARP. A country lookup alone cannot authorize a cutover.
