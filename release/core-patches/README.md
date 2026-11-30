# Maintained Psiphon Core patches

The build applies these changes to the exact revision in
[dependencies.env](../dependencies.env), never to a running installation or
the upstream repository. The bundle and corresponding Core source archive
are produced from that patched tree.

- `0001-native-socks-auth.patch`: opt-in RFC1929 credential verification
  in the native SOCKS listener, including rejection of no-auth and SOCKS4
  bypasses. Empty credentials retain upstream behavior. The focused Core
  tests use a loopback echo origin, not an actual Psiphon provider.

Core modifications are distributed under the applicable upstream GPL-3.0
license; original notices are preserved. When updating the Core pin,
review/rebase the patch, rerun native listener tests, and validate the
remaining Location and provider acceptance. This patch does not implement
UDP ASSOCIATE.
