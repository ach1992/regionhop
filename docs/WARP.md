# Optional WARP H3 for a SOCKS5 location

This experimental mode uses the existing Location service and the panel binary. Normal installs and Psiphon locations are unchanged. No WARP client, identity, registration or automatic download is bundled. Aether is a separate operator-supplied program (tested with [v2.5.0](https://github.com/CluvexStudio/Aether/releases/tag/v2.5.0), AGPLv3). Review upstream licensing and provider terms before distribution or deployment.

## Isolated evaluation

Use a trusted, isolated Linux host with a working Psiphon deployment, direct UDP, ss and readable /proc for the service user. Both temporary Psiphon and Aether use anonymous ephemeral IPv4 loopback listeners. Local processes with access to the same network namespace can reach them. Isolate untrusted local users and workloads. Keep the normal RegionHop firewall, authenticated SOCKS endpoint and access policy in place. Use a dedicated SOCKS-only Location with a specific country and native optimization settings off. HTTP and mixed locations remain on Psiphon. The panel's native Psiphon tuning controls do not tune WARP.

Build the candidate panel from panel/ with go build -o psi-panel . on an isolated installation. Install the verified aether executable beside ConsoleClient under /opt/psi-panel/core, owned by root and executable by psipanel. Supply an existing valid MASQUE identity outside the registry, backups and source tree, e.g. /etc/regionhop/nl.toml owned by psipanel mode 0600 in a protected directory. Keep a separate secure recovery copy. Automatic reprovisioning is disabled. The service copies the identity into a private temporary directory per engine and discards that copy on stop.

For an existing test location named nl, create only the instance drop-in /etc/systemd/system/psi-tunnel@nl.service.d/warp.conf:

```ini
[Service]
ExecStart=
ExecStart=/opt/psi-panel/panel/psi-panel -warp /opt/psi-panel/configs/%i.json /etc/regionhop/%i.toml /opt/psi-panel/core
UMask=0077
```

Run systemctl daemon-reload and restart only psi-tunnel@nl.service. Keep the template's PrivateTmp and control-group cleanup. Remove this specific drop-in before repurposing or deleting the name, restoring a different registry, enabling HTTP, or downgrading the panel. To roll back, remove the drop-in, reload systemd and restart the same instance. Its original generated config, credentials and ports remain in place. Identity and drop-in provisioning are separate from panel backups.

## Verification and recovery

Inspect journalctl -u psi-tunnel@nl.service and test via the authenticated Location from an allowed client. Check warp=on or plus and loc=NL via https://www.cloudflare.com/cdn-cgi/trace, plus an independent country lookup. Verify DNS through SOCKS UDP ASSOCIATE. Confirm the temporary ConsoleClient exits after handoff. Direct UDP carries the WARP tunnel only. The frontend never dials a customer destination directly.

A temporary provider supplies a loopback proxy URL and a release function. Only Psiphon is implemented. The manager verifies WARP again after releasing the helper. An engine exit triggers immediate bootstrap. HTTPS checks run about every five seconds, with a second check on failure. Country checks run roughly every minute. Unknown geography does not tear down working service. Two mismatches trigger a background replacement. A working tunnel stays available until a verified target is ready. When offline, a verified WARP exit with unknown or different country can serve while correction continues. A switch may interrupt existing flows. Explicit WARP-off results withdraw the tunnel. Bootstrap and provider availability determine actual recovery time.
