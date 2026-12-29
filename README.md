<div align="center">

**English · [Русский](README.ru.md) · [فارسی](README.fa.md) · [中文](README.zh.md)**

# regionhop

**Multi-region Psiphon and WARP tunnel manager for a single Linux server.**
Web panel + SSH CLI. Native SOCKS5 and HTTP proxies; local-only by default.

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)
[![Go](https://img.shields.io/badge/panel-Go-00ADD8)](panel)
[![Platform](https://img.shields.io/badge/platform-Debian%2FUbuntu%2FFedora%2FArch%20(systemd)-informational)](install.sh)
[![Release](https://img.shields.io/github/v/release/ach1992/regionhop)](https://github.com/ach1992/regionhop/releases/latest)

</div>

---

Maintained fork of [freeb5d/regionhop](https://github.com/freeb5d/regionhop). See the [fork project specification](docs/PROJECT-SPEC.md) for the maintenance boundary and release policy.

## Contents

- [What it does](#what-it-does)
- [Requirements](#requirements)
- [Install](#install)
- [Before you add a location](#before-you-add-a-location)
- [Using it](#using-it)
- [Throughput diagnostics and Smart Optimization](#throughput-diagnostics-and-smart-optimization)
- [SOCKS5 UDP, DNS and QUIC](#socks5-udp-dns-and-quic)
- [Available regions](#available-regions)
- [Exit region](#exit-region)
- [Upstream](#upstream)
- [HTTPS for the panel](#https-for-the-panel)
- [Telegram bot](#telegram-bot)
- [Managing it over SSH](#managing-it-over-ssh)
- [Updating](#updating)
- [How it's laid out](#how-its-laid-out)
- [Security model](#security-model)
- [Uninstall](#uninstall)
- [License](#license)

## What it does

regionhop runs several [`psiphon-tunnel-core`](https://github.com/psiphon-labs/psiphon-tunnel-core)
instances on one server, each configured to exit through a different Psiphon
region. Each instance exposes SOCKS5 (TCP and conditional UDP), HTTP CONNECT/forward proxy (TCP), or both.
Local-only is the default; allowlisted or public access is explicit. A small Go web panel
lets you add, remove, start/stop, and watch logs for each region and see
which one is actually connected; the same actions are available over SSH via
a `psictl` command.

- ⚡ **No Go install, one download** — the installer fetches one prebuilt file with everything already compiled (on `amd64`/`arm64`/`armv7`); nothing is built on your server, which matters a lot on slow or restricted networks where downloading a whole toolchain and compiling from source is the step most likely to fail
- 🌍 **Multiple regions, one server** — spin up as many location tunnels as you want, each isolated in its own systemd unit
- **Native UDP** — SOCKS5 UDP ASSOCIATE over the selected location’s upstream udpgw or Packet Tunnel when available; DNS and QUIC use the same datagram path, without an additional local TUN device or service
- 🔒 **Access policy** — local-only by default, explicit IP/CIDR allowlists or public access, optional shared authentication, native listener enforcement and per-port IPv4/IPv6 firewall rules
- 🖥 **Web panel** — bcrypt-hashed password, signed session cookies, login-attempt lockout, random listen port chosen at install time
- 📡 **Real connection status** — the dashboard shows *connecting* vs. *active* based on the tunnel's own notices, plus the exit region and flag once it lands
- 🕒 **Auto restart** — restart all your locations, or just the ones you pick, on a schedule you choose (every N hours, days or weeks) from the panel's Settings page, so connections don't go stale over days of uptime
- **Throughput and Smart Optimization** — on-demand Download/Upload tests and opt-in same-region quality selection with independent per-location speed objectives
- 🌐 **Exit IP check** — the latency test also shows the address websites see for traffic through each location
- 🔀 **Upstream proxy** — on servers whose network blocks Psiphon, send every tunnel through a SOCKS/HTTP proxy or a V2Ray link (VLESS/VMess/Trojan/Shadowsocks, run by a bundled Xray) first — see [Upstream](#upstream)
- 🤖 **Telegram bot** — manage the panel from Telegram with buttons: add a location, restart, test, remove, get the backup
- 🔐 **HTTPS for the panel** — use a certificate you already have by entering its file paths
- ⌨️ **SSH-side control** — `psictl list|locations|show|add|edit|start|stop|restart|remove|test|logs` for anyone who prefers the terminal
- ⚙️ **systemd-native** — every tunnel and the panel itself are ordinary systemd services: `systemctl status`, `journalctl`, auto-restart on failure, all work as expected
- 🔄 **Self-updating** — one command pulls the latest release and restarts the panel; the dashboard tells you when one's available
- 🌐 **Multi-language panel** — English, فارسی (Vazirmatn font, RTL), العربية (RTL), Русский, 中文; a switcher on every page, remembered per browser

## Requirements

- A systemd Linux server with `apt-get`, `dnf`, or `pacman`, reachable over SSH as root (or a user who can `sudo`). Expected to work on:
  - Debian 11 (Bullseye), 12 (Bookworm), and newer
  - Ubuntu 20.04 LTS, 22.04 LTS, 24.04 LTS, and newer
  - Fedora (current releases)
  - Arch Linux (and Arch-based derivatives like Manjaro)
  - Any derivative of the above with its package manager and systemd intact — e.g. Raspberry Pi OS (64-bit) on a Pi acting as the server
  - **Not supported:** distros without systemd (e.g. Alpine, which uses OpenRC) — the tunnel units, journal-based status/log reading, and sudoers-scoped `systemctl` control this project is built on all assume systemd is present
- `amd64`, `arm64`, or `armv7` for the fast path (one prebuilt bundle, no Go needed at all); any other architecture falls back to installing Go and building both the panel and the core from source automatically — everything else in the install works the same either way
- Your own Psiphon deployment config (see [Before you add a location](#before-you-add-a-location))

## Install

```bash
bash <(curl -Ls https://raw.githubusercontent.com/ach1992/regionhop/master/install.sh)
```

This opens an interactive menu. For a first run, pick **1) Full setup** — it
detects your server's architecture and downloads a single bundle containing
both the panel and `psiphon-tunnel-core`'s `ConsoleClient` from the
[latest release](https://github.com/ach1992/regionhop/releases/latest) (no Go
install needed on `amd64`/`arm64`/`armv7`; anything else falls back to
using an isolated pinned Go toolchain to build the pinned sources), installs the systemd units,
installs per-location firewall policy management, and
walks you through setting the panel's admin password. It prints the panel's
URL at the end — including a random path prefix (e.g.
`http://1.2.3.4:34521/a1b2c3d4e5f6/`), not just a random port. Save that
whole URL; the bare port with no path won't work, and (deliberately) won't
even tell a scanner anything is listening there — bare requests to the root
path get a generic 404, same as any other unknown path.

**Lost the address?** Run `sudo psictl panel-url` on the server, or open the
installer menu and choose **Show panel address** (option 11). It's built from
`PANEL_LISTEN` and `PANEL_PATH_PREFIX` in `/opt/psi-panel/panel/panel.env`.
(`psictl panel-url` is a shell command, not something to type into the menu —
the menu only takes numbers.)

You can re-run the same command any time to reopen the menu (reinstall the
core + panel, rotate the password, check status, uninstall, etc.) — it's
idempotent.

> Release bundles contain the panel, ConsoleClient and Xray for
> `amd64`, `arm64` and `armv7`. The installer verifies the archive against
> the release checksum manifest and checks its source/dependency identities
> before replacing installed binaries. A missing or invalid bundle on one of
> those architectures is an error, not a reason to silently build another
> version. Other architectures use the exact inputs recorded in
> [release/dependencies.env](release/dependencies.env). Releases include license
> notices and the corresponding Psiphon source archive.

## Before you add a location

Choose **Psiphon** (default) or **WARP** in Add/Edit. For WARP setup choose Psiphon, WireGuard, SOCKS5, HTTP or Xray. In **Settings → Connection groups**, use one group per account. Set concurrency to 1 to serialize setup. Active WARP connections release their slots. WARP with **Any** can connect directly. [Setup, automatic updates, recovery and trust requirements](docs/WARP.md).

A country mismatch on a custom bootstrap now displays a warning and setup continues. If Cloudflare reports a different WARP country than requested, two additional services check the same exit IP. Inconclusive results keep the working connection. Failed country corrections back off to hourly retries by default. See [country checks and worker updates](docs/WARP.md#applying-worker-updates) before upgrading running locations.

The [RegionHop WARP engine](docs/WARP.md#isolated-warp-engine-build) isolates upload queues so that one stalled TCP sender cannot block other flows at the shared input queue.

WARP periodically checks new connections even when existing ones work. During bulk transfers, slow checks can wait up to ten extra seconds once for an HTTPS response. Traffic alone never marks an exit healthy. If HTTPS checks fail while customer data is still arriving, WARP keeps serving on the same engine. Repeated failures to open new connections trigger a separate check before switching. During recovery from missed probes, the original WARP engine can still accept requests until a replacement is verified. Existing sessions can finish on the old engine. Each verified exit has its own DNS cache. If a cached IP is slow to connect, the same exit also tries the hostname after three seconds. Only the first successful connection carries client data. For hostname connections to `cp.cloudflare.com`, it tries IPv6 inside the same WARP exit first. A client that sends an IP directly keeps that address. See [probe and cache behavior](docs/WARP.md#reachability-and-dns).

Psiphon requires a config (`PropagationChannelId`, `SponsorId`, and usually
`RemoteServerListUrl`/signature public keys) issued to you by
[Psiphon Inc.](https://psiphon.ca) as a registered partner — regionhop has no
way to generate or fetch this, and doesn't ship any of it. Paste your own
config as a JSON object into **Settings → Psiphon config** in the panel (or via the
installer's **Set Psiphon PropagationChannelId/SponsorId** menu option)
before adding your first location; every location added afterwards picks it
up automatically.

`EgressRegion`, `LocalSocksProxyPort`, `ListenInterface`, and
`DataRootDirectory` always come from regionhop itself and can't be
overridden by what you paste. Managed protocol selection, ports, binding, access
policy and authentication also take precedence over global deployment JSON.

## Using it

Open the panel URL printed at the end of setup, sign in, and:

1. **Settings → Psiphon config** — paste your deployment config once for native Psiphon, Psiphon bootstrap or optional fallback.
2. Open **Add location** (collapsed by default). Set the name, region
   (ISO 3166-1 countries and territories or a custom two-letter code), output engine, SOCKS5 and/or HTTP, automatic or manual
   ports, network access and optional authentication. Existing locations stay
   the primary dashboard content; on narrow screens their endpoints and
   actions remain visible.
3. Watch the status badge go **connecting** → **active**, and the Exit
   column fill in with the observed exit country
4. **Edit** / **Restart** / **Stop** / **Remove** / **Logs** per location, as needed. Renaming changes the displayed label without changing the service ID, data path or Xray tag.
5. Use the ⚡ button (or **Test all**) to measure latency. The result also
   shows the exit IP under it, looked up through that location's tunnel via
   `api.ipify.org` (with `checkip.amazonaws.com` as a fallback) — those
   services see only the exit address, never your own. The **Google** tab
   instead checks whether Google serves Gemini to that exit IP: a green
   **OK** or a red **Blocked**, with the reason shown in the result.
   *Blocked* indicates a reached service that did not provide the expected
   Gemini app (for example, a `403`, CAPTCHA / `429`, or unexpected redirect).
   A failed connection is reported as a diagnostic error, not a confirmed
   Google block.
6. **Auto restart** (Settings page) restarts running locations on a
   schedule of 1 hour to 365 days — all of them, or only the ones you tick. It
   restarts one location at a time about 3 seconds apart, leaves stopped
   locations stopped, and shows the next restart time (UTC). Each restart
   briefly drops that location's connections. It can also **restart again
   until** a location comes back good: its real delay is under a limit you
   set, its exit IP differs from before the restart, and/or Gemini is not
   blocked on the new IP. After each restart the panel waits for the location
   to reconnect. It tries a second destination if the first TCP check
   fails. If the same WARP process is still queued or starting at the
   deadline, the panel preserves that attempt and moves on. Otherwise,
   a failed reconnect or selected check can trigger another restart up
   to the configured limit (default 5). The latency test keeps its usual
   target. Outcomes are logged (`psictl panel-logs`).

## Throughput diagnostics and Smart Optimization

For Download and Upload the dashboard keeps **Quick** as the default.
**Capacity** can saturate a busy link and affect existing connections. Select 1, 4 or 8 connections and a 3 or 5 second
window. Each flow reuses its own HTTPS transport through the selected
location. The first 1.5 seconds warm up the route. Average and peak use
complete one-second intervals after warm-up. Peak is the best aligned
one-second interval. The panel also shows measured payload and time,
then total transferred bytes and elapsed time including setup and drain.
Upload samples track application body reads, subject to subsequent HTTP
acceptance or receipt validation. They do not measure arrival time at the
remote host. Incomplete requests invalidate the speed.

Capacity starts with smaller requests on parallel connections and adjusts
each request to recent completion times. The maximum is 4 MiB per GET
and 1 MiB per POST. Changing the test selection cancels pending dashboard
speed requests and skips the rest of the old Test All queue. A waiting
message after the selected interval means the result is still pending,
including possible retries or final receipt checks. In-flight
requests finish validation after the window, within the overall timeout.
Set `REGIONHOP_SPEED_CAP_MIB` to change the total payload cap per exit
(default 128 MiB including warm-up, at most a quarter reserved during
warm-up). Test All runs sequentially and can consume this much per exit.
A capped window reports complete seconds only. If the cap is reached
before one complete second, use Quick or fewer flows. No rate is inferred
from unconfirmed bytes.
Manual Quick and Capacity (Auto) try speed.cloudflare.com first. If the
endpoint refuses the test (403, 429 or 5xx) or a request fails before any
payload, they can try the LibreSpeed servers ams.speedtest.clouvider.net
and amsspeed.sharktech.net in order through the same proxy. These public
services see the exit IP. Results identify the actual destination.
Compare rates for the same destination. Choose a specific URL
in the Capacity selector to pin it without retries.

When one parallel transfer fails, the panel cancels the remaining transfers.
Cancellation preserves the original error and allows eligible retries through
the same verified proxy. A real service change or failed ownership check
still invalidates the measurement.

Set `REGIONHOP_SPEED_ORIGIN` explicitly to pin the primary and disable
built-in alternatives. `REGIONHOP_SPEED_ORIGINS` adds comma-separated
trusted HTTPS endpoints implementing the controlled protocol below and
also disables built-in alternatives. The browser sends only auto or an
index. All attempts share one deadline. With alternatives, uploads first
probe with an empty POST. An explicit method refusal (405) skips that
upload destination. A server that requires a nonempty request can still
receive a payload. Measurement excludes rejected attempts and
preflight. No retry follows payload transfer or failed receipt validation.
LibreSpeed downloads require whole MiB per request. Incompatible Quick
sizes skip these servers and Capacity rounds the per-flow cap down to
whole MiB. Public uploads report HTTP acceptance only.

**Quick** and **Quick · Concurrent** retain fixed total payloads and include
HTTPS setup. CLI, Telegram and automatic optimization keep their existing
fixed-budget behavior. Neither mode measures the path from your device
to the panel host.

Manual proxy measurements do not assert Core protocol or region from
asynchronous journal notices. Native automatic comparisons report the
exact measured member/candidate diagnostic IDs, tunnel protocol and
provider-reported region. Upload bytes
are separated into attempted request-body bytes and completed/accepted
flows. The public test origin confirms HTTP
acceptance; a controlled origin can additionally return an exact receipt.

The maintained SOCKS listener negotiates accepted connections concurrently,
so a slow client negotiation does not delay the next client. This improves
connection establishment on high-latency paths; it does not guarantee a
higher sustained transfer rate. Authentication, access policy and existing
negotiation timeout remain unchanged. No tuning change is required.

In **Add location** or **Edit**, open **Advanced tuning → SSH channel window**
to optionally override the imported Psiphon `SSHChannelWindowSize` for that
location only. Leave the field blank or enter 0 to restore inheritance. The unit is a maximum-sized
32 KiB SSH packet (Core-supported values 1–128); with no override the imported
configuration is inherited, including the native default of 4 if unset.
Larger windows may improve high-latency download throughput, but can also
increase interactive latency or reduce upload performance. Leave inheritance
in place unless representative measurements justify a change. This is not a
rate limit, a tunnel-pool setting, or a guarantee of speed.

Two independent, opt-in native tuning options are available in the same
**Advanced tuning** section of Add/Edit and via the Location control JSON
(see [Managing it over SSH](#managing-it-over-ssh)). Open **Tunnel Pool** to
set the requested pool size (1–32, or blank/0 to inherit the imported
configuration) and enable quality-aware selection.
Existing locations retain their fixed/inherited window, pool size, and
round-robin selection unless explicitly changed.

- **Adaptive Window** adjusts the ordinary outbound SSH channel's receive
  credit using consumed bytes, credit pressure, and passive path latency.
  The configured/inherited window remains its initial and fallback value;
  adjustment stays within the Core's existing 1–128 packet window range.
  Reducing the target never revokes advertised credit. It does not change
  the peer's transmit credit, native packet-tunnel windows or server-side
  behavior.
- **Quality-aware Pool** weights new proxy connections among currently
  eligible, established tunnels using comparable recent native open/keepalive
  latency and outstanding channel ownership. Unknown/stale measurements
  fall back to the native round-robin order, which also provides learning turns.
  No tunnel is excluded merely
  because of its score. Existing connections and UDP associations stay on
  their original carrier; UDP carrier negotiation and fallback are preserved.
  The configured pool size is a request, not a guarantee of available tunnels.

These options require no extra speed-test traffic, new processes, or periodic
service restarts. They can be used independently of Smart Optimization,
including for multi-tunnel pools. Neither option guarantees bandwidth, IP stability, or provider availability.
Quality-aware Pool can improve some workloads and worsen others, including
aggregate throughput or loaded latency. Compare against the fixed/round-robin
baseline under representative workloads before enabling either option.
For enabled tuning, the native aggregate `RegionHopAdaptiveTuning` journal
notice summarizes observations, selection counts and window changes without
recording destinations, credentials or payloads.

Smart Optimization is opt-in for native Psiphon locations only. Speed targets do not select a WARP exit or its temporary bootstrap. Manual tests measure the active proxy, including WARP. In **Add location**
or **Edit**, enable automatic quality selection and open **Speed targets and
interval**. Set download and upload objectives independently (blank or zero
disables that objective), choose the check interval in minutes, and save.
These are objectives, never rate limits. Each scheduled location check measures
one established member using its exact native channels. Members are selected
in least-recently-checked order, with independent history for each tunnel
generation. For a stable pool of N eligible members, a full pass normally
requires N check intervals (plus diagnostic scheduling delays); the same
member must have two consecutive valid below-target observations. The existing
location interval and shared diagnostic budget are unchanged; pool size does
not multiply simultaneous speed tests.

The Core evaluates a distinct eligible alternative from the same provider-reported
region and repeats the comparison against that exact incumbent. Invalid or
insufficient improvements retain the working member. Promotion replaces only
that member's active slot. Other members and existing TCP, HTTP and UDP
associations are unaffected by the elective change. New connections use the
active pool; each retired member drains its existing channels naturally. While
a predecessor drains or completes native shutdown, its successor is not
replaced again. Finalization runs independently of pool management, so other
members can still be optimized or recovered. If a replacement fails, its own still-live
predecessor can be restored. Otherwise normal native recovery applies. Ordinary
pool establishment/recovery takes precedence over elective optimization.
Requested pool size is not a guarantee of actual availability, and new
connections may use different egress IPs.

Automatic selection supports established native single- and multi-tunnel pools;
split/direct routing, light proxy, packet TUN mode, and explicit target server
modes remain outside its scope. It does not change provider policy or guarantee
uninterrupted connectivity during ordinary network failures or operator
stop/restart. The existing scheduler coordinates checks across locations;
stopped locations are not started by optimization. Manual and automatic
throughput checks share a native-owner-backed diagnostic slot, including
across panel restarts. If a canceled check has a pending native SSH open,
bulk capacity becomes available to other locations only after its payload
work has stopped and no further measurement can start. The affected
location remains diagnostically busy until the late open is disposed or
the service exits; ordinary proxy traffic is unaffected. Native notices
identify pending cleanup and its completion. A normal stop, edit, restart
or removal cancels the check without imposing a drain deadline on ordinary
user connections.

Trusted host-side diagnostic settings (environment of the panel):
`REGIONHOP_SPEED_ORIGIN` (HTTPS origin, default
`https://speed.cloudflare.com`), `REGIONHOP_SPEED_DOWNLOAD_BYTES`
(default 3145728), `REGIONHOP_SPEED_UPLOAD_BYTES` (2097152),
`REGIONHOP_SPEED_TIMEOUT` (45s), and `REGIONHOP_SPEED_FLOWS` (3).
The byte budget is shared by concurrent flows. For automatic checks,
the settings are rendered into the location's Core configuration on
save/reconfiguration. A controlled origin implements GET
`/__down?bytes=N` and POST `/__up` with a complete upload response
header `X-RegionHop-Received-Bytes: N`. No diagnostic request can
choose an arbitrary origin. Larger budgets are appropriate for
sustained capacity tests, but use more provider traffic.

## SOCKS5 UDP, DNS and QUIC

SOCKS5 includes UDP ASSOCIATE on the maintained Core. It is enabled by default
on IP-based SOCKS listeners; no provider or country allowlist is built in.
HTTP CONNECT/forward proxies remain TCP-only.

The Core attempts to open the native upstream udpgw channel, then the native
Packet Tunnel if the first channel cannot be opened. Both carry traffic through
the selected location's authenticated Psiphon connection, never through a direct
local UDP socket or host DNS fallback. If neither channel opens, UDP ASSOCIATE
fails without stopping the TCP listener. An accepted channel alone does not prove
that a particular destination or UDP port is permitted or reachable. The Core
logs the selected carrier and its first actual datagram response. A dropped
carrier closes its UDP associations; a new association can open a fresh carrier.
Inactive individual UDP flows are reclaimed without closing the SOCKS control
connection. Activity in either direction, queued/in-flight writes and pending
internal DNS requests protect live flows. Idle reclamation follows the pinned
Core's 60-second flow idle interval. Retired identities become reusable after
a quiet interval (60 seconds for udpgw, the native default 300-second session
lease for Packet Tunnel); an observed late reply restarts that interval.
Packet identities persist across channel replacements. udpgw uses its native
discard/rebind flag for a new binding and prefers distinct, unambiguous wire
targets on reuse. Responses must match the current flow and endpoint. As with
ordinary UDP port reuse, the wire protocol cannot distinguish arbitrarily delayed
same-endpoint responses after a quiet interval, and custom server retention may
differ. Actual wire-ID pressure drops only the affected new datagram, not
unrelated associations. Invalid or unrepresentable local datagrams do not
terminate the shared carrier.

For deployments that need an explicit choice, the existing **Psiphon config**
JSON accepts these optional Core settings:

| Setting | Values |
|---|---|
| `RegionHopUDPTransport` | `auto` (default), `udpgw`, `packet`, `disabled` |
| `RegionHopUDPGatewayAddress` | The provider's udpgw interception endpoint; upstream generated configs default to `127.0.0.1:7300` |

Existing SOCKS location configuration and TCP access policy are retained.
After upgrading the Core, restart a running location to use the new capability.
The UDP relay address/port is negotiated per SOCKS5 association; clients must
honor the returned endpoint and keep the authenticated TCP control connection
open. The relay binds to the TCP connection's local address, accepts UDP only
from that control peer's IP and bound source port, and closes with the
association. A remote client must be able to reach the negotiated UDP relay
port under the host's firewall policy. RegionHop does not open a blanket UDP
port range or override the host firewall. Use a trusted network, especially for
clients behind a shared NAT: ordinary SOCKS5 datagrams are not individually
cryptographically authenticated.

Domain destinations use provider-side DNS through the carrier; explicitly
addressed UDP DNS traffic goes to its requested destination (the native Packet
Tunnel may rewrite a configured resolver’s reply address, which the relay
restores for that flow). QUIC datagrams
can transit this path, but the underlying Psiphon carrier may use a reliable
stream, so native QUIC transport performance is not implied. Upstream udpgw
has a 32768-byte datagram payload limit; the pinned Packet Tunnel uses a
1500-byte IP MTU (1472-byte IPv4 / 1452-byte IPv6 UDP payloads with standard
headers). Fragmented SOCKS5 messages are not supported. These are transport
constraints, not RegionHop country, destination-port or user quotas.

The isolated tests exercise actual UDP echo/DNS and QUIC streams. Actual
provider policy, server capability and destination reachability remain separate
deployment qualifications.

## Available regions

These are the regions you can pick when adding a location, plus **Any (no
preference)**, which lets Psiphon choose.

**Europe 🌍**

| | Region | Code |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e6-1f1f9.svg" width="20" alt="AT"> | Austria | `AT` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e7-1f1ea.svg" width="20" alt="BE"> | Belgium | `BE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e7-1f1ec.svg" width="20" alt="BG"> | Bulgaria | `BG` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e8-1f1ff.svg" width="20" alt="CZ"> | Czechia | `CZ` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e9-1f1f0.svg" width="20" alt="DK"> | Denmark | `DK` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ea-1f1ea.svg" width="20" alt="EE"> | Estonia | `EE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1eb-1f1ee.svg" width="20" alt="FI"> | Finland | `FI` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1eb-1f1f7.svg" width="20" alt="FR"> | France | `FR` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e9-1f1ea.svg" width="20" alt="DE"> | Germany | `DE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ee-1f1ea.svg" width="20" alt="IE"> | Ireland | `IE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ee-1f1f9.svg" width="20" alt="IT"> | Italy | `IT` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f1-1f1f9.svg" width="20" alt="LT"> | Lithuania | `LT` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f3-1f1f1.svg" width="20" alt="NL"> | Netherlands | `NL` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f3-1f1f4.svg" width="20" alt="NO"> | Norway | `NO` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f5-1f1f1.svg" width="20" alt="PL"> | Poland | `PL` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f7-1f1f4.svg" width="20" alt="RO"> | Romania | `RO` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f7-1f1f8.svg" width="20" alt="RS"> | Serbia | `RS` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ea-1f1f8.svg" width="20" alt="ES"> | Spain | `ES` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f8-1f1ea.svg" width="20" alt="SE"> | Sweden | `SE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e8-1f1ed.svg" width="20" alt="CH"> | Switzerland | `CH` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ec-1f1e7.svg" width="20" alt="GB"> | United Kingdom | `GB` |

**Asia 🌏**

| | Region | Code |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ee-1f1f3.svg" width="20" alt="IN"> | India | `IN` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ee-1f1e9.svg" width="20" alt="ID"> | Indonesia | `ID` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ef-1f1f5.svg" width="20" alt="JP"> | Japan | `JP` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f8-1f1ec.svg" width="20" alt="SG"> | Singapore | `SG` |

**North America 🌎**

| | Region | Code |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e8-1f1e6.svg" width="20" alt="CA"> | Canada | `CA` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1fa-1f1f8.svg" width="20" alt="US"> | United States | `US` |

**South America 🌎**

| | Region | Code |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e7-1f1f7.svg" width="20" alt="BR"> | Brazil | `BR` |

**Oceania 🌏**

| | Region | Code |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e6-1f1fa.svg" width="20" alt="AU"> | Australia | `AU` |

Psiphon picks the exit country only, not a specific city.

## Exit region

Once a location shows **active**, the dashboard's Exit column shows the
Psiphon server region it actually landed on, with a flag. This comes from
`psiphon-tunnel-core`'s own `ConnectedServerRegion` notice in the journal —
no outbound requests, no third-party service involved.

## Upstream

If the server's own network blocks or throttles Psiphon, configure
**Settings → Upstream**. Every location then connects to Psiphon through
it, and running locations are restarted to pick up the change:

- **SOCKS / HTTP proxy** — a URL like `socks5://127.0.0.1:1080` or
  `http://user:pass@host:3128` (passed to Psiphon's own `UpstreamProxyUrl`).
- **V2Ray** — paste a `vless://`, `vmess://`, `trojan://` or `ss://` link, or
  an Xray outbound JSON. regionhop runs it with a bundled Xray
  (`regionhop-upstream.service`) behind a SOCKS inbound on `127.0.0.1:18999`
  only, and checks the config with `xray run -test` before applying it.

**Test before you save.** The **Test** button next to *Save upstream* tries
the values currently in the form without saving them: it fetches your exit IP
through the proxy (or through a V2Ray link, run for a few seconds in a
temporary Xray on a spare local port) and shows ✓ with the exit IP and the
time, or ✕ with the reason. `socks4a://` can't be tested this way (Psiphon
itself supports it).

The upstream is included in the JSON backup available under **Settings → Backup**.

## Connecting external clients

Configure the client with the location’s SOCKS5 or HTTP address, port and credentials. Allow the client address in the location policy. External panel synchronization and certificate discovery have been removed. Existing external routes are left untouched. Revoke the old integration token if no longer used and remove the obsolete private settings file `/opt/psi-panel/data/xui.json` after upgrading. Xray runs only for V2Ray upstream mode.

## HTTPS for the panel

**Settings → SSL (HTTPS)** serves the panel over HTTPS with a certificate you
already have. Enter the full paths of the certificate file (full chain) and the
private key file on the server, for example `/root/cert/example.com/fullchain.pem`
and `/root/cert/example.com/privkey.pem`, tick *Enable SSL* and save.

The files are checked (a real certificate, an unencrypted key that matches it,
not expired), copied into the panel's data folder by a small root helper, and
copied again every 12 hours so a renewed certificate is picked up. HTTPS uses
the same port as before; while SSL is on, `http://` links redirect to
`https://`. Turn it off in the same place. The helper only accepts PEM
certificates and matching keys, so it can't be used to read other files.

## Telegram bot

Manage the panel from Telegram, with buttons.

1. In Telegram, talk to **@BotFather**, create a bot and copy its **token**.
2. Find your **numeric Telegram ID**: open your new bot and send `/start`. It
   replies with your number (a user name like `@name` does not work).
3. In regionhop open **Settings → Telegram bot**, tick *Turn on the Telegram
   bot*, paste the token and your ID (several admins: separate with commas), and
   save. The panel reads the bot's name from Telegram and shows it, and sends
   each admin a hello message. If an admin never opened the bot, press **Start**
   in it first.

What you can do in the bot:

- **Menu** (`/menu`): a main menu with 📋 Locations, ➕ Add location,
  🔄 Restart all, 💾 Backup and Help.
- **Locations**: every location with its status and exit country. Tap one for
  its card: 🔄 *New IP* (restart), 🧪 *Test* (delay and exit IP), 🔎 *Google*
  (is Google/Gemini open from that IP), ⏹ *Stop* / ▶ *Start*, 🗑 *Remove*. The
  card updates in place, so the chat stays tidy.
- **Add location**: pick a country from the buttons, confirm, done. The
  location is named after the country code (`gb`, `gb-2`, ...). You can also type
  `/add name REGION`, like `/add uk GB`.
- **Backup**: `/backup` sends the same JSON file as *Settings → Backup*.

Commands (most of them are also available as buttons):

| Command | What it does |
|---|---|
| `/menu` | main menu |
| `/list` | locations and their status |
| `/add` | pick a country from buttons and add a location |
| `/add <name> <REGION>` | add with your own name, e.g. `/add uk GB` |
| `/restart <name>` | restart a location (new IP) |
| `/on <name>  ·  /stop <name>` | start or stop a location |
| `/test <name>` | delay and exit IP |
| `/google <name>` | is Google/Gemini open from its IP |
| `/remove <name>` | remove a location (asks to confirm) |
| `/regions` | list of region codes |
| `/backup` | send the backup file |
| `/help` | help |

Only the admin IDs you list can use the bot, and only in a private chat with
it; anyone else is just told their own ID. Old messages are ignored after a
restart, and removing a location or restarting all asks for confirmation. The
panel only needs to reach `api.telegram.org` (it polls; there is no webhook and
no open port). The bot token is stored in `/opt/psi-panel/data/telegram.json`
(mode 0600) and is never shown again. Note that a backup sent through Telegram
contains your Psiphon config, so only add admins you trust.

## Managing it over SSH

```bash
psictl list                 # show all location units
psictl locations            # location settings (no passwords)
psictl show de-1            # effective location JSON (password omitted), suitable for editing
psictl add < location.json  # create through the local control socket
psictl edit de-1 < location.json
psictl remove de-1
psictl start de-1           # enable + start a location
psictl stop de-1
psictl restart de-1
psictl test de-1 download   # download Mbps (upload, download-aggregate, upload-aggregate)
psictl logs de-1            # last 200 journal lines
psictl panel-url             # print the panel's address again (run as root)
psictl panel-restart
psictl panel-logs
psictl check-update          # compare installed vs. latest GitHub release
psictl update                # update the installation to the latest qualified release
```

Create/edit JSON uses the same validation and lifecycle as the panel. For example:

```json
{"location":{"name":"de-1","region":"DE","protocols":["socks5","http"],"socks_port":0,"http_port":0,"network_access":"local"}}
```

Zero selects an automatic port (retains the current port on edit). Use
`network_access` = `local`, `allowlist`, or `public`; set `allowed_cidrs`
for an allowlist, and optionally `listen_interface`, `auth_required`,
`socks_username`, and `socks_password`. The latter two are shared by both
protocols. To set the optional native channel window, include
`"ssh_channel_window_size":8` inside `location`. Omit the field to inherit on
create or preserve its existing setting on edit; send `0` to restore inheritance.
The value is included in exported Location settings and backups when set.
Likewise, `"tunnel_pool_size":2` overrides the native pool size for that
location (1–32, the native supported maximum); omission preserves on edit
and inherits on create, and 0 restores inheritance. The effective number
of established tunnels depends on the provider.
To enable either native tuning option, include a complete
`"adaptive_tuning":{"adaptive_window":true,"quality_aware_pool":true}`
object in `location`. Omit the object to preserve it on edit; send false
for both fields to explicitly disable both. These settings are included
in Location backup/restore and preserved by older forms. Obtain the current
Location JSON with `psictl show` before editing and use the normal
`psictl edit` lifecycle (an edit may restart the affected service).
 A
blank password on an authenticated edit retains the current password. Public access without authentication additionally requires
`"confirm_public":true` at the top level. Keep input JSON containing secrets
private. The control socket is available only to its service account/root;
offline start/stop/restart remains available to root when the panel is stopped.

## Updating

The panel checks for a newer published release hourly and shows a dashboard
banner with **Update now** when one is available. For an on-demand check,
run `psictl check-update` or choose the check option in the installer menu.
**Update now** runs the update in the background and restarts the panel.

That button triggers a fixed, root-owned update helper through a narrowly
scoped NOPASSWD `sudoers` rule (see [Security model](#security-model)) —
not an open shell.
It runs the same flow as:

```bash
psictl update
```

or, without `psictl` installed:

```bash
bash <(curl -Ls https://raw.githubusercontent.com/ach1992/regionhop/master/install.sh) update
```

All three use the maintained fork's published releases. Full setup and
Reinstall use the same release-source qualification, including when the menu
is opened from the installed checkout. A Git tag alone or a matching local
`VERSION` does not qualify a source tree; the release must be published and
the selected source must match its exact commit. Local edits and extra files
are preserved by refusing the replacement until the operator reconciles them.
The updater verifies and stages the release before stopping the panel,
snapshots release-managed files, replaces the panel, ConsoleClient, Xray and
release metadata together, and checks readiness before recording the new
installed version. On failure it attempts to restore the preceding release;
if restoration fails, the root-only recovery snapshot is retained and
reported. The panel
button starts a separate systemd update unit so that restarting the panel
does not terminate its updater. Inspect its result with:

```bash
sudo journalctl -u regionhop-update.service -n 100 --no-pager
```

Running locations keep their current binaries until restarted from the
panel or via `psictl restart <name>`. The updater preserves location data.
For WARP, let active sessions finish before restarting one location at a
time. A service restart can interrupt streams even though an automatic
worker handoff lets them drain. Verify WARP, the actual exit country and
a transfer through that proxy before proceeding. See [worker updates](docs/WARP.md#applying-worker-updates).

## How it's laid out

For contributors, start with the [project contract](docs/PROJECT-SPEC.md) and
[validation and delivery guide](docs/DEVELOPMENT.md).

| Path | Purpose |
|---|---|
| `install.sh` | Interactive installer / menu, safe to re-run |
| `panel/` | Go web panel (auth, dashboard, settings) |
| `release/warp-engine/` | [Isolated WARP engine build](docs/WARP.md#isolated-warp-engine-build) and upload contention tests |
| `systemd/psi-tunnel@.service` | One systemd template, instantiated per region as `psi-tunnel@<name>` |
| `systemd/psi-panel.service` | The panel's own systemd unit |

On the server, everything lives under `/opt/psi-panel/`:

```
/opt/psi-panel/
├── core/aether              # RegionHop WARP
├── core/xray                # Xray
├── core/ConsoleClient       # built Psiphon tunnel-core binary
├── configs/<name>.json      # generated location configuration
├── data/<name>/             # per-location state and private identities
├── data/tunnels.json        # panel's registry of locations
├── panel/psi-panel          # panel binary (downloaded or built)
├── panel/extra-config.json  # your pasted Psiphon deployment config
└── VERSION                  # currently installed regionhop version
```

## Security model

- Native managed listeners enforce local-only, allowlist or public policy;
  managed HTTP rejects direct URL relay and uses the same access/authentication
  policy as SOCKS5. SOCKS5 UDP ASSOCIATE inherits the authenticated control
  connection’s access policy; see [UDP forwarding](#socks5-udp-dns-and-quic).
  An existing unmanaged local HTTP configuration
  is retained on upgrade, unrelated edits, CLI inspection and backup/restore.
  An explicit managed protocol selection (or changed access/authentication
  policy) can replace it. Backup format 3 records the effective legacy HTTP
  setting separately from global deployment JSON; formats 1 and 2 remain
  importable.
- Access changes update only managed per-port IPv4/IPv6 firewall rules. Allowed
  traffic returns to the host firewall rather than overriding its policy.
  Ports in use by unrelated processes are not claimed by RegionHop.
  Local diagnostics verify the current systemd invocation, listener and
  accepted socket ownership before any proxy authentication bytes are sent;
  conflicting or stale endpoints are rejected.
- Public access without credentials requires explicit confirmation. Prefer an
  allowlist with authentication for external nodes. SOCKS5 and HTTP Basic
  credentials are not transport encryption; use a trusted/private network.
  Registry and configuration files containing passwords are private, and
  backup exports must also be treated as secrets.
- **Ports.** The installer also asks for the web panel port (Enter = random). It asks which automatic port range to use for the managed proxies. Press Enter for the default (19000–19999) or type your own, e.g. `30000-30999`. It is saved as `SOCKS_PORT_RANGE` in `/opt/psi-panel/panel/panel.env`.
- The panel itself: bcrypt password hash, HMAC-signed session cookies,
  `HttpOnly`/`SameSite=Strict` cookies, and a 5-attempt login lockout per
  IP. Every tunnel-manipulating route requires an authenticated session.
  Changing the admin password also rotates the session secret, signing out
  every existing login. The server sets read/write/idle timeouts and request
  size limits, and sends `no-referrer`, `nosniff`, `X-Frame-Options: DENY`
  and `no-store` headers.
- **Plain HTTP is not encrypted.** Without panel HTTPS, your password and session cookie
  cross the network unencrypted, so anyone on the path between you and the
  server can read them. Use it only from a network you trust, or put an
  HTTPS reverse proxy in front of it, or bind it to `127.0.0.1` in
  `/opt/psi-panel/panel/panel.env` (`PANEL_LISTEN`) and reach it through an
  SSH tunnel.
- A backup file may contain your Psiphon config, location credentials and
  upstream credentials in plain text — treat it like a password.
- The panel runs as an unprivileged `psipanel` system user. Its scoped
  `sudoers` rule allows specific systemctl operations for the panel,
  dedicated upstream service, and explicitly enumerated location units
  (not a `psi-tunnel@*` wildcard). The root-owned management helpers cover
  updates (`self-update.sh`), regeneration of the per-location sudoers
  allowlist (`refresh-sudoers.sh`), and certificate/key installation
  (`install-cert.sh`, which validates the supplied certificate and key).
  See the generated rule in [install.sh](install.sh) for the exact command
  allowlist. These permissions do not grant an open root shell.
- Each location's own systemd service additionally runs with
  `NoNewPrivileges`, `ProtectSystem=strict`, and a scoped `ReadWritePaths`.

## Uninstall

Re-run the installer and choose **Uninstall everything** — it stops and
removes every unit, deletes `/opt/psi-panel`, and removes the `psictl`
helper, the sudoers rule, and the `psipanel` system user.

## License

[MIT](LICENSE) covers RegionHop. Distributed components retain their own licenses. See [Core patches](release/core-patches/README.md) and [WARP source and notices](docs/WARP.md#isolated-warp-engine-build).
