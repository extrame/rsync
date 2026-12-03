# Upstream Alignment Baseline

This document records gosync's **alignment progress and the baseline commit** relative to upstream rsync, enabling incremental alignment next time: only review new commits after the baseline instead of re-evaluating history.

## 1. Baseline info (as of 2026-12-02)

| Item | Value |
|---|---|
| Upstream repo | `https://github.com/WayneD/rsync` (use mirror `https://gitee.com/mirrors/rsync.git` when GitHub is unreachable) |
| Alignment baseline commit | `df0bb4e03a25fdd4fa2dddbbbb06fadd6f7d523d` (`df0bb4e`, 2026-11-27) |
| Review scope | The 10 commits immediately before the baseline (table below) |
| Local C source tree | `../c-rsync/`, `RSYNC_VERSION = 3.5.0dev` (from an early source tarball, not a git clone; this review used a temporary clone of the official mirror) |
| gosync version | `v0.4.0` |

> Next incremental alignment starting point: `git log --date=short --pretty=format:"%h %ad %s" df0bb4e..HEAD`

## 2. Review of the last 10 upstream commits

| commit | date | subject | verdict | rationale |
|---|---|---|---|---|
| `df0bb4e` | 11-27 | ci: isolate Ubuntu package sources | skip | CI config only, no protocol/feature relevance |
| `ca3f068` | 11-27 | alt-dest: per-directory compare/copy bases | skip | gosync has no alt-dest foundation |
| `30f649d` | 11-26 | receiver: log successful file placement | **ported (WIP at the time)** | maps to `--placement-log`, receiver logs placed files |
| `4f993ff` | 11-26 | flist: skip marked source dirs in local copies | skip | local-copy path only; gosync uses SSH remote mode |
| `1915782` | 11-26 | progress: exclude skipped files from progress2 totals | **landed (v0.4.0)** | gosync implements `--info=progress2` (v0.4.0) with this commit's semantics: only generator-confirmed transfers (ITEM_TRANSFER) count toward progress2 totals |
| `02cfb76` | 11-25 | fake-super: `--chmod-dest` for backup perms | skip | gosync had no fake-super / backup system at review time |
| `cc4eed0` | 11-25 | daemon: named Unix sockets in module access rules | skip | gosync has no rsyncd daemon mode |
| `ebe5e2d` | 11-24 | backup: preserve deleted dirs, fail on copy errors | **landed (v0.3.0)** | incremental patch to the C backup system; gosync built its basic `--backup` system accordingly (backup-dir precedence, default `~` suffix, `--backup --delete` routes deletions to the backup dir, internal backup-dir auto-excluded) |
| `0efa098` | 11-23 | sockopts: more socket options incl. strings | skip | transport-layer tuning, no functional semantics |
| `88610d3` | 11-23 | generator: preserve newer dest symlinks with `--update-links` | **ported (verified)** | maps to `--update-links`, skip semantics for symlinks independent of `-u` |

**Summary**: of the 10 commits, 8 were skipped due to missing foundation capabilities; backup landed as v0.3.0 and progress2 landed as v0.4.0; 2 were ported and verified (below).

### Critical bug found during alignment (fixed in v0.4.1)

While verifying `--stats` we discovered that **bidirectional delta transfer had degraded to full literal transfer ever since v0.1.0**:
gosync unconditionally prefixed the 4-byte `checksum_seed` when producing/matching block strong checksums
(`md5(seed||block)`), while upstream `checksum.c:get_checksum2` uses seed-last
(`md5(block||seed)`) when `proper_seed_order` is unset (compat flag `CF_CHKSUM_SEED_FIX`;
gosync's client_info never requested 'C', so the server's compat_flags lacked 0x20).
Weak checksums matched fine but strong checksums never did → `Matched data` stayed at 0 and
every incremental transfer actually sent all bytes; file contents remained correct, so
content-based e2e assertions never exposed it.

Fix: the package-level `strongChecksum(seed, block, seedFirst)` in `lib/rsync/blocksum.go`,
shared by both sides and adapting seed order from `compatFlags & CF_CHKSUM_SEED_FIX`,
omitting the seed when seed=0 like upstream; unit tests cover the four semantics.
Verified: push `Matched data: 524,160` / pull `Matched data: 524,300` — only the delta bytes are sent.
Also fixed a constant collision: upstream `0x20` is `CF_CHKSUM_SEED_FIX`; gosync had mistakenly
defined it as `CF_COMPRESS_LEVEL` (no such compat flag exists upstream; compression level
negotiation goes through negotiated strings).

## 3. Ported feature status

| Upstream commit | feature | gosync-side changes | status |
|---|---|---|---|
| `88610d3` | `--update-links` | CLI `UpdateLinks` → `RsyncOptions` → `Receiver.updateLinks`; receiver symlink branch compares mtime, prints `is newer` and skips when updated | ✅ verified (e2e regression) |
| `30f649d` | `--placement-log` | CLI `PlacementLog` → `Receiver.SetPlacementLog/recordPlacement`; appends one relative path per successful rename in `pullOneFile` | ✅ verified (e2e regression) |
| `1915782` | `--info=progress2` global progress (incl. skipped-file exclusion) | `progress.go` `ProgressReporter`: push hooks `SendToken`/`writeSumTokensAllLiteral`, pull hooks `receiveTokensForPull`; only ITEM_TRANSFER calls `ExpectFile` | ✅ verified (real-server push/pull + 7 unit tests) |

> A more fundamental root cause discovered while debugging "pull hangs" (deeper than the two features above): `FileListReader` unconditionally read the symlink target field, while the C sender writes it only with `-l/-a` (flist.c:829). A `-r` pull containing symlinks made the reader swallow subsequent bytes, misalign the file list parse, and deadlock. Fixed by gating on `preserve_links && S_ISLNK`, with `-r` skipping symlink persistence (matching upstream "skipping non-regular file" semantics) and the pull remote command explicitly adding `-l` when `-l` is given alone. Locked in by e2e `PULL-10` (`-r` skips / `-a` persists exactly).

## 4. Protocol alignment for v0.6 (negotiated algorithms)

v0.6 is not a port of a single upstream commit; it implements the rsync 3.2+ negotiated-algorithm machinery by following the C source of the reference tree (`../c-rsync/`, 3.5.0dev, protocol behavior identical to 3.2.7 for these paths):

| C source reference | gosync-side implementation | status |
|---|---|---|
| `compat.c:negotiate_the_strings` / `send_negotiate_str` / `read_vstring` | `lib/rsync/negotiate.go`: vstring exchange (all-send-then-all-read), `pickChoice` = first client name also in server list | ✅ verified against real rsync 3.2.7 |
| `compat.c:setup_protocol` (`CF_VARINT_FLIST_FLAGS` / `CF_CHKSUM_SEED_FIX` from `client_info` 'v'/'C') | `lib/rsync/protocol.go`: `-e.Cv` remote command, compat-flag-driven negotiation + varint file-list xflags | ✅ verified |
| `checksum.c:get_checksum2` / `parse_checksum_choice` / `csum_len_for_type` (CSUM_XXH64 / XXH3_64 / XXH3_128) | `lib/rsync/blocksum.go`: `ChecksumKind` abstraction, `strongChecksumFor` / `fileChecksumFor`, seed semantics + wire lengths (8/16) | ✅ verified (push/pull + delta, all 4 choices) |
| `token.c:send_zstd_token` / `recv_zstd_token` (session-level `ZSTD_e_flush` stream) | `lib/rsync/zstd_token.go`: `ZstdTokenWriter` / session reader, per-block synchronous decode in token order | ✅ verified (push/pull + multi-file delta) |
| `token.c:send_compressed_token` / `recv_compressed_token` (lz4, per-block independent) | `lib/rsync/lz4_token.go`: `Lz4TokenWriter` / `lz4ReadFile` | ✅ verified (push/pull + multi-file delta) |
| `token.c:recv_compressed_token_num` / `recv_compressed_token_run` (run = n+1 matches) | `lib/rsync/compressed.go:parseCompressedMatchToken` returns `n+1` for run, `1` for single | ✅ verified (fixed delta short-file bug) |

Baseline commit is unchanged: v0.6 added new protocol capability rather than porting commits newer than `df0bb4e`.

## 5. Next incremental alignment procedure

1. **Refresh the upstream repo**: `git -C /tmp/rsync-official fetch`; re-clone the mirror if the temp dir is gone.
2. **List new commits**: `git log --date=short --pretty=format:"%h %ad %s" df0bb4e..HEAD`.
3. **Evaluate each commit**: decide whether to port based on (a) whether gosync has the foundation capability and (b) whether it is protocol/feature semantics; CI / daemon / backup-class commits are generally skipped.
4. **Port**: CLI option → `RsyncOptions` → sender/receiver propagation → `Receiver`/`Sender` implementation → unit tests + e2e (`test/e2e_ssh.sh`, target config in `test/.e2e_target.sh`).
5. **Update the baseline**: after porting and verifying, update the baseline commit in section 1 to the new upstream HEAD, refresh the section-2 review table, and clear WIP statuses in section 3.
