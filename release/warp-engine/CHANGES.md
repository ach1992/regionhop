# RegionHop WARP candidate

Modified by RegionHop on 2026-12-29 from CluvexStudio/Aether v2.5.0
(`88393a60b4976f334446ce59f125fa7426fa4ec7`). This independent build
isolates TCP upload backpressure, adds in-memory tests and changes the
display name. The original license and notices accompany the executable.

The accompanying `source.tar.gz` contains the modified source and Cargo
lockfile. For the native Linux build, unpack it into a new directory,
enter `aether`, run `cargo build --release --locked --bin aether` and copy
`target/release/aether` to `regionhop-warp`. Use the default features.
