# Working on RegionHop

Read the [contract](PROJECT-SPEC.md) first. Use [open issues](https://github.com/ach1992/regionhop/issues?q=is%3Aissue+is%3Aopen) for accepted work, [PRs](https://github.com/ach1992/regionhop/pulls) for candidates and the [published release](https://github.com/ach1992/regionhop/releases/latest) for delivery. An installed worker may still be running older code. Check the live executable before diagnosing a regression. The transport findings in [#44](https://github.com/ach1992/regionhop/issues/44) are historical measurements.

## Before pushing

From a full checkout, fetch the target and run `bash tests/impact.sh origin/master`.
It prints a starting plan for committed, staged, unstaged and untracked paths.
Read the actual diff. Combine affected rows and include indirect consumers.
For pure prose, comments or display strings, review links, syntax, interpolation
and rendering as applicable. Ordinary branch pushes and PRs launch no Actions.
Treat directives, template actions, command examples and parsed labels as behavior.

| Plan | Where to look and what to run |
| --- | --- |
| docs | Verify examples against the current installer, flags and paths. Check links in all affected languages. |
| panel | Start in `panel/` with `go test -run 'TestAffectedName' .` using the actual test name. Expand to `go test ./...` for shared contracts. Use the pinned `XRAY_BIN` for upstream config tests. Use `-race` for lifecycle and concurrency. |
| browser | Run the affected `node tests/probe-dashboard.mjs` or `node tests/probe-settings.mjs` for async handlers. Inspect rendering separately. |
| warp | Follow listener → relay → runtime and probe. Run `python3 tests/warp-admission.py` for admission changes. For load behavior run `REGIONHOP_QUEUE_LAB=1 go test -count=1 -run TestWarpQueueLab .` in panel. |
| engine | Follow the [engine build and packaging checks](WARP.md#isolated-warp-engine-build). Check the extracted executable, source, notices and pins together. |
| native | [Patches](../release/core-patches/README.md) and panel/quality both enter Core. Apply with `bash release/apply-core-patches.sh /path/to/disposable-core` on the pinned clean checkout. Use full isolated native qualification for transport changes. |
| installer | Use `for t in checkout bundle upgrade; do bash "tests/release-$t.sh" || exit 1; done` for release changes and `bash tests/psictl-test.sh` for CLI changes. |
| host | Verify units, firewall and privileged helpers only in a disposable Linux environment. See the manual workflow for namespace and systemd requirements. |
| selection | Run `bash tests/validation.sh` and check the release workflow with actionlint. |
| full | Inspect unknown files and shared pins first. Trace consumers in install.sh, the release scripts and workflow. Use full qualification when impact crosses boundaries or remains uncertain. |

## Release evidence

The [workflow](../.github/workflows/release-binaries.yml) owns commands and ordering.
On a development branch, manual dispatch compares against master. Panel work
uses the amd64 Xray fixture and omits unrelated Core and cross-build work.
Documentation alone needs no build. Shared Core, host, engine, unknown and
empty plans expand to full qualification. Select `full` to force the same
dry run on any branch. Manual runs on master or tags always qualify the
complete stack without publishing. Release pushes rebuild versioned bundles.

The native server binary is compiled once. Four workers on the same runner
take isolated cases from one queue alongside panel tests. Each tuning mode
uses a fresh server pair. Compare timing only under controlled load.
A skipped case or failed worker fails the job.
Only isolated native
server tests can reuse a successful tag run. The evidence key covers the staged
Core source including shared quality code, pinned revision, harness, workflow,
selector, Go, image and kernel. A seven-day artifact records a fresh pass.
Check the run summary for the source run. Missing evidence runs the suite.

After review and release authorization, match VERSION, the release commit,
draft and tag. Stage any new engine assets as documented above. Verify CI,
bundle build identities, manifests and corresponding source before publishing.
Use the [upgrade procedure](../README.md#updating) with a verified rollback
and separate rollout authorization. Keep credentials and raw configs private.
