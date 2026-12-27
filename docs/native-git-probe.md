# Native Git snapshot probe

The experimental `git-snapshot-probe` command reads blobs from the stage-zero
index or a committed tree. The parity test stages an import of `auth.ts`,
replaces it with an unstaged import of `cache.ts`, and commits the staged
version. It also checks a linked worktree's independent index, a staged rename,
and a staged deletion.

## Build and run

Run these commands from the prototype worktree. Prepare the Watch frontend
bundle with `make build-web` so all three builds embed the same assets.

Build libgit2 v2.0.0 from its tagged source, with a local installation prefix.
This configuration includes local Git operations and disables network transports.

```sh
cmake -S "$LIBGIT2_SOURCE" -B "$LIBGIT2_BUILD" \
  -DCMAKE_INSTALL_PREFIX="$LIBGIT2_PREFIX" -DCMAKE_BUILD_TYPE=MinSizeRel \
  -DBUILD_SHARED_LIBS=OFF -DBUILD_TESTS=OFF -DBUILD_CLI=OFF \
  -DUSE_HTTP=OFF -DUSE_HTTPS=OFF -DUSE_SSH=OFF \
  -DUSE_AUTH_NTLM=OFF -DUSE_AUTH_NEGOTIATE=OFF -DUSE_SHA256=builtin
cmake --build "$LIBGIT2_BUILD" --target install --parallel
export PKG_CONFIG_PATH="$LIBGIT2_PREFIX/lib/pkgconfig"
go test -tags gitprobe,libgit2probe ./internal/gitprobe

mkdir -p "$PROBE_BIN"
go build -trimpath -buildvcs=false -ldflags='-s -w' -tags dev -o "$PROBE_BIN/clarity-base" .
go build -trimpath -buildvcs=false -ldflags='-s -w' -tags dev,gitprobe -o "$PROBE_BIN/clarity-cli" .
go build -trimpath -buildvcs=false -ldflags='-s -w' -tags dev,gitprobe,libgit2probe -o "$PROBE_BIN/clarity-native" .

python3 scripts/native_git_probe.py "$PROBE_BIN/clarity-base" "$PROBE_BIN/clarity-cli" "$PROBE_BIN/clarity-native"
```

The script warms the filesystem cache and shuffles backend order within each
trial. It times a fresh Clarity invocation, including reader initialization.
All backends consume the same bytes and produce the same digest. The per-path
CLI path runs a separate Git command for each file. The batched CLI reads the
whole path list with a single `git cat-file --batch -Z` invocation. Git process
counts come from a separate Trace2 run.

The reported CPU time includes user and system time. Peak RSS is the maximum
reported by `wait4`. Binary sizes cover the full stripped Clarity executables
and gzip-compressed copies of those executables.

## Measurements

Apple Silicon, macOS 26.6.2, Go 1.26.12, Git 2.54.0, and static libgit2
2.0.0. Each row has 15 warm-cache trials. Values are per snapshot read.

| Snapshot | Paths | Backend | Wall p50 ms | Wall p95 ms | CPU p50 ms | Peak RSS p50 MiB | Git launches |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: |
| staged | 1 | Git per path | 26.73 | 29.31 | 23.83 | 26.81 | 1 |
| staged | 1 | Batched Git | 26.50 | 29.05 | 23.91 | 26.89 | 1 |
| staged | 1 | libgit2 | 15.16 | 16.71 | 13.70 | 27.23 | 0 |
| staged | 128 | Git per path | 1455.94 | 3590.31 | 1315.02 | 32.58 | 128 |
| staged | 128 | Batched Git | 35.39 | 43.56 | 33.55 | 28.67 | 1 |
| staged | 128 | libgit2 | 21.61 | 26.53 | 18.96 | 27.91 | 0 |
| committed | 1 | Git per path | 27.96 | 31.54 | 24.78 | 26.95 | 1 |
| committed | 1 | Batched Git | 28.90 | 33.79 | 24.09 | 26.86 | 1 |
| committed | 1 | libgit2 | 15.59 | 22.05 | 13.81 | 27.28 | 0 |
| committed | 128 | Git per path | 1410.78 | 1820.27 | 1296.16 | 33.05 | 128 |
| committed | 128 | Batched Git | 28.60 | 52.73 | 26.03 | 28.61 | 1 |
| committed | 128 | libgit2 | 16.31 | 20.45 | 14.40 | 27.95 | 0 |

| Full Clarity build | Bytes | Gzip bytes |
| --- | ---: | ---: |
| Plain Clarity | 59,429,922 | 11,702,718 |
| CLI probe build | 59,446,466 | 11,699,562 |
| Static libgit2 probe build | 60,334,114 | 12,130,836 |

Relative to plain Clarity, the native probe adds 904,192 bytes to the
stripped executable and 428,118 bytes to its gzip copy. This includes the
probe command. Relative to the CLI probe build, the native backend adds
887,648 bytes raw and 431,274 bytes compressed. The native binary adds
links to macOS's system zlib and iconv and carries libgit2 inside the executable.

The measurements cover snapshot reads from a fresh CLI invocation. Full
graph construction, event handling, and repeated reads on a persistent
native repository handle or Git batch process need separate measurements.
