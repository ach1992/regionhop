# RegionHop maintained fork

## Purpose and scope

Maintain `ach1992/regionhop` as a small fork of `freeb5d/regionhop`, providing regional Psiphon egress for operators and external Xray nodes. Prefer the original Linux/systemd architecture and upstream implementation; make network binding, explicit access policy and operator-variable settings usable without requiring another proxy or arbitrary source changes. Keep existing installations, locations, credentials and useful management features functional. Distinguish implemented capabilities from isolated validation and actual provider qualification; do not promise unverified provider support, region availability or IP stability.

A location supports native SOCKS5, HTTP forward/CONNECT, or both, sharing the same tunnel and access/authentication policy. Managed HTTP must not expose direct URL relay. Local-only access remains the safe default; additional network exposure is an explicit operator choice. Preserve effective access controls, port/resource collision handling, data protection, honest diagnostic output and recoverability. Avoid unnecessary fixed limits or duplicate settings. Do not add a new framework, management service or separate Psiphon fork without evidence of need. Provide native SOCKS5 UDP forwarding, including DNS and QUIC, via supported upstream UDP carriers; keep TCP usable when the selected server lacks UDP support. Implement and test the feature independently of production-provider capability. Provider policy and protocol limits still apply; never bypass the selected tunnel with direct traffic.

Per-location throughput diagnostics distinguish measured success, incomplete or failed measurements, and single-flow versus aggregate capacity. Smart Optimization is optional and disabled by default; download and upload objectives are independent, never traffic-rate limits. Automatic selection evaluates eligible same-region alternatives and retains the best working connection, with established flows kept on their original tunnel where supported. The current automatic selection scope is one established native tunnel, not multi-profile management or automatic multi-tunnel pool optimization. Provider capacity and availability remain external constraints; a target is not a speed guarantee. Operators may override the native SSH channel window per location or inherit the deployment configuration; keep existing defaults, preserve the setting across edits and backups, and do not equate a larger window with guaranteed improvement.

Keep the native panel list-first, with on-demand Add/Edit and Settings disclosures, accessible responsive controls, essential endpoint information, honest diagnostic feedback and preservation of newer non-secret form drafts.

## Maintenance and delivery

- Preserve the GitHub fork relationship and original license/attribution. Keep custom changes focused and prefer upstream-compatible fixes. Pull upstream changes into an isolated sync candidate; examine effective changes, conflicts and tests before reviewed integration. Never automatically roll an upstream commit into production.
- The fork owns installer, update channel, release artifacts and its product work. Use `v<upstream-version>-ach.<revision>` for fork releases; compare upstream numeric versions then fork revision. Only published release source/artifacts are eligible for normal upgrades; local development builds are not production releases. Record exact dependency provenance and fulfill applicable MIT/GPL distribution obligations.
- Preserve the original on-host data, service configuration, selected ports and credentials on in-place upgrade. Do not silently fall back to an unreviewed upstream build. Validate the exact candidate and migration/rollback in an isolated environment before production.
- Independent review of code/behavior changes precedes integration/release; production mutations and user-visible design changes need the applicable scoped Owner approvals. Do not expose deployment credentials, private infrastructure, user data or raw runtime configurations in this public repository.

## Evidence and work

GitHub Issues own current outcomes and decisions; PRs/commits/checks own candidate identity and validation. This document owns durable intent, not a backlog or production inventory. See [Issues](https://github.com/ach1992/regionhop/issues) for implementation and acceptance.
