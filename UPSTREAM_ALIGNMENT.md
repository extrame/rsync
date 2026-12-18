# Upstream Alignment Baseline

This document records gosync's **alignment progress and the baseline commit** relative to upstream rsync, enabling incremental alignment next time: only review new commits after the baseline instead of re-evaluating history.

## 1. Baseline info (as of 2026-12-14)

| Item | Value |
|---|---|
| Upstream repo | `https://github.com/WayneD/rsync` (use mirror `https://gitee.com/mirrors/rsync.git` when GitHub is unreachable) |
| Alignment baseline commit | `ccd9b8b75319c06ed53067c3ff56159914478b3d` (`ccd9b8b7`, 2026-12-15) |
| Review scope | The 25 commits `df0bb4e..e72a464`: 16 skip / 8 port / 1 backlog (tables in §2b & §2c), plus 1 follow-up commit `e72a464..ccd9b8b7` (docs only, skip) |
| Local C source tree | `../c-rsync/`, `RSYNC_VERSION = 3.5.0dev` (from an early source tarball, not a git clone) |
| Persistent upstream clone | `../rsync-upstream/` (full git clone of the official repo; replaced the old throwaway `/tmp/rsync-official`) |
| gosync version | `v0.22.0` |

> Next incremental alignment starting point: after `git -C ../rsync-upstream fetch origin`, run `git log --date=short --pretty=format:"%h %ad %s" ccd9b8b7..origin/master` (use `origin/master`, not `HEAD`).

## 2. Review of the last 10 upstream commits

| commit | date | subject | verdict | rationale |
|---|---|---|---|---|
| `df0bb4e` | 11-27 | ci: isolate Ubuntu package sources | skip | CI config only, no protocol/feature relevance |
| `ca3f068` | 11-27 | alt-dest: per-directory compare/copy bases | skip | gosync has no alt-dest foundation |
| `30f649d` | 11-26 | receiver: log successful file placement | **ported (WIP at the time)** | maps to `--placement-log`, receiver logs placed files |
| `4f993ff` | 11-26 | flist: skip marked source dirs in local copies | skip | local-copy path only; gosync uses SSH remote mode |
| `1915782` | 11-26 | progress: exclude skipped files from progress2 totals | **landed (v0.4.0)** | gosync implements `--info=progress2` (v0.4.0) with this commit's semantics: only generator-confirmed transfers (ITEM_TRANSFER) count toward progress2 totals |
| `02cfb76` | 11-25 | fake-super: `--chmod-dest` for backup perms | skip | gosync had no fake-super / backup system at review time |
| `cc4eed0` | 11-25 | daemon: named Unix sockets in module access rules | **ported (v0.18.0)** | gosync daemon gained module `hosts allow` / `hosts deny` ACL with the `unix:` peer rule, address/CIDR/mask and hostname matching, deny/allow precedence and forward-DNS fail-closed (§2c item 9 closed) |
| `ebe5e2d` | 11-24 | backup: preserve deleted dirs, fail on copy errors | **landed (v0.3.0)** | incremental patch to the C backup system; gosync built its basic `--backup` system accordingly (backup-dir precedence, default `~` suffix, `--backup --delete` routes deletions to the backup dir, internal backup-dir auto-excluded) |
| `0efa098` | 11-23 | sockopts: more socket options incl. strings | skip | transport-layer tuning, no functional semantics |
| `88610d3` | 11-23 | generator: preserve newer dest symlinks with `--update-links` | **ported (verified)** | maps to `--update-links`, skip semantics for symlinks independent of `-u` |

**Summary**: of the 10 commits, 8 were skipped due to missing foundation capabilities; backup landed as v0.3.0 and progress2 landed as v0.4.0; 2 were ported and verified (below).

## 2b. Review of the 25 commits `df0bb4e..e72a464` (reviewed 2026-12-14, re-triaged 2026-12-14)

**Corrected criterion** (user directive 2026-12-14): a missing gosync foundation is a **backlog item to close, never a skip reason**. Skipping every feature whose foundation is absent would freeze gosync permanently behind upstream. Three buckets:
- `skip` — **not rsync feature semantics**: CI/build/docs/testsuite; C-internal refactors with no wire/behavioral change; deliberately-excluded protocol boundaries (e.g. `inc_recurse`).
- `port` — feature semantics **and gosync has the foundation**: land it in this pass.
- `backlog` — feature semantics **but gosync lacks the foundation**: record in §2c and schedule the port (this is a gap, not a dismissal).

| commit | date | subject | verdict | rationale |
|---|---|---|---|---|
| `e72a464` | 12-11 | auth: match group rules only for exactly username spelling | **ported in v0.15.0** | rsyncd auth group-rule matching — real auth semantics; gosync daemon auth existed but had no rule engine, now ported in `authgroup.go` (username/`@group` wildcards, `:deny`/`:ro`/`:rw`, `@group` secrets + e72a464 exact-spelling / group-lookup-failure refusals) |
| `f8e37d9` | 12-06 | ci: fix setup warnings and flakes | skip | CI scripts/workflows only |
| `85591d0` | 12-06 | build: eliminate compiler and CI warnings | skip | warning cleanup across C sources + CI; no protocol/feature semantics |
| `298c429` | 12-06 | fileflags: rename the option to `--preserve-nodump` | backlog | nodump/fileflags preservation is a real feature; gosync has no fileflags layer |
| `70a6dff` | 12-05 | options: reject integer overflow in `--stop-at` | **ported (v0.14.0)** | `--stop-at` + full `parse_time` port incl. this `INT_MAX` overflow guard |
| `0cf652c` | 12-05 | receiver: simplify device writes and pathname handling | skip | internal C refactor; no wire-format change, gosync device path is independent |
| `3a2df68` | 12-05 | fileio: retain unwritten bytes after a failed flush | skip | C fileio write-buffer robustness + test hooks; no wire/behavioral change on the wire, gosync uses Go's io.Writer |
| `7677386` | 12-05 | ci: share VM host package setup | skip | CI scripts/workflows only |
| `305e73b` | 12-04 | generator: add a logical file transfer budget | **ported in v0.16.0** | `--file-transfer-budget` — local-copy budget on admitted regular-file length; ported in `budget.go` plus a local quick-check (`entryNeedsTransfer`) so only files that actually transfer are counted; exit 23 on refusal, local-only with the upstream incompatibility set |
| `a9770f5` | 12-05 | fileflags: preserve nodump on local FreeBSD transfers | backlog | same fileflags/nodump feature family as `298c429`; FreeBSD-specific |
| `769e0ab` | 12-05 | ci: queue master runs | skip | CI config only |
| `e7fc45e` | 12-04 | testsuite: make full-write block count deterministic | skip | testsuite only |
| `1be121c` | 12-04 | testsuite: avoid preserving daemon module root time | skip | testsuite only |
| `aee8f3d` | 12-04 | receiver: preserve destination prefixes during sparse append | **ported in v0.21.0** | `--sparse` (`-S`) sparse-file writing via `syscompat.WriteSparseFile` (zero-run holes + ftruncate), with append-prefix preservation: prefix bytes written verbatim / holes start at `prefixLen` (aee8f3d `sparse_past_write=offset`), and no ftruncate-to-zero of the append prefix. OS layer (`SparseSupported`: unix true, windows/other stubs), option forwarded in push server commands and parsed by gosync daemon. See `docs/sparse.md`. |
| `adfb1e8` | 12-04 | daemon: support PROXY protocol on filesystem Unix sockets | **ported in v0.17.0** | full PROXY protocol (v1/v2 parse + `proxy protocol` / `proxy protocol hosts`) in `proxyproto.go`; peer verification split into the OS layer (`syscompat.DescribePeer`: inet / unix-path / unix-abstract, Windows & other OS stubs), see `docs/proxy-protocol.md` |
| `970ade5` | 12-04 | syscall: use getentropy for temporary file names | skip | C temp-name safety hardening; no functional/protocol semantics |
| `94c4b53` | 12-04 | daemon: pad module names in the module list | skip | daemon module-list cosmetic |
| `60b2ccf` | 12-04 | sender: support exact-size local FIFO transfers on Linux | port | `--stream-source` landed in v0.20.0 (backlog closure 7): FIFO exact-size + EOF gate, staged temp file + atomic rename, Linux platform gate; delta reuse intentionally omitted (gosync local path is io.Copy) |
| `46c031c` | 12-04 | options: reject trailing text and overflow in `--stop-after` | **ported (v0.14.0)** | `--stop-after` incl. trailing-text/overflow validation |
| `17c055d` | 12-04 | generator: create child dirs before restoring read-only permissions | skip | depends on `inc_recurse` + `FLAG_DIR_WRITE_TWEAKED`; deliberately excluded protocol boundary (gosync never advertises `CF_INC_RECURSE`, §6) |
| `b2abe58` | 12-04 | docs: add SLES and openSUSE to the package summary | skip | docs only |
| `c662571` | 12-04 | docs: clarify `--relative` behavior with `--files-from` | skip | docs only |
| `a6e63c3` | 12-04 | syscall: restore nested Unix sockets through checked parents | skip | C path-safety (`O_NOFOLLOW`/bindat) for nested sockets; gosync socket handling independent, no wire change |
| `02e630a` | 12-03 | progress: show unknown ETA when data remains at zero rate | skip | gosync progress2 column 4 shows **elapsed**, not ETA (model choice since v0.4.0); this commit patches C's ETA zero-rate corner case, which has no counterpart field in gosync. Not a capability gap — progress2 itself is present. (A future "align progress2 ETA column" enhancement could be filed separately.) |
| `4da5640` | 11-28 | ci: restore LLVM packages and verify blocked endpoint reporting | skip | CI scripts/workflows only |
| `ccd9b8b7` | 12-15 | docs: set maintainer funding and contribution expectations | skip | docs only (`.github/FUNDING.yml`, `AGENTS.md`, `CONTRIBUTING.md`, `README.md`); no code or protocol/feature semantics. Baseline advanced to this commit. |

**Summary**: 25 commits → 16 `skip` (CI/build/docs/testsuite + C-internal no-wire changes + `inc_recurse` boundary + progress elapsed-vs-ETA model difference), 8 `port` (`70a6dff`, `46c031c` landed in v0.14.0; `e72a464` landed in v0.15.0; `305e73b` landed in v0.16.0; `adfb1e8` landed in v0.17.0; `cc4eed0` landed in v0.18.0; `60b2ccf` landed in v0.20.0; `aee8f3d` landed in v0.21.0), 1 `backlog` still open (fileflags/nodump ×2). Plus 1 follow-up commit `ccd9b8b7` (docs only, skip) after `e72a464`; baseline advanced to `ccd9b8b7`. The ported commits are backlog closures under the corrected criterion. Two foundation gaps discovered while porting were also closed: the daemon inetd/Unix-socket listener in v0.19.0 and module ACLs in v0.18.0. Remaining gaps are tracked in §2c.

## 2c. Backlog — feature gaps to close (as of 2026-12-14)

These are genuine rsync features that gosync does not yet implement. Per the corrected criterion they must be closed to converge with upstream, not dismissed. Ordered by foundation dependency / estimated cost:

| # | feature family | commits | gosync foundation needed | est. cost | status |
|---|---|---|---|---|---|
| ~~1~~ | ~~`--stop-at` / `--stop-after` time-bounded transfer~~ | `70a6dff`, `46c031c` | CLI option + transfer-loop deadline check | — | **closed in v0.14.0** |
| ~~2~~ | ~~daemon auth group rules~~ | `e72a464` | daemon auth (exists) + group-rule parsing in uidlist | — | **closed in v0.15.0** |
| ~~3~~ | ~~transfer budget (`--file-transfer-budget`)~~ | `305e73b` | options + admit-file accounting + local quick-check | — | **closed in v0.16.0** |
| ~~4~~ | ~~PROXY protocol (daemon side)~~ | `adfb1e8` | — | — | **closed in v0.17.0** |
| 5 | fileflags / `--preserve-nodump` | `298c429`, `a9770f5` | fileflags layer on top of xattr wire format (§5) | large, FreeBSD-specific | open |
| ~~6~~ | ~~sparse files (`--sparse` + append)~~ | `aee8f3d` | — | — | **closed in v0.21.0** |
| 7 | `--stream-source` (FIFO exact-size) | `60b2ccf` | stream-source option + poll/select-based FIFO reader | large, Linux-specific | closed in v0.20.0 |
| ~~8~~ | ~~daemon inetd / Unix-socket listener~~ | — (found in `adfb1e8` analysis) | — | — | **closed in v0.19.0** |
| ~~9~~ | ~~`hosts allow` / `hosts deny` module ACL~~ | `cc4eed0`, `adfb1e8` | — | — | **closed in v0.18.0** |

> Sequence: pick from the top (cheapest foundation first), but items 8/9 were done in reverse order per user request, then item 7, then item 6 (user: "先做6"). After each port, update §2c status and advance the baseline in §1. A `backlog` item stays open until ported or explicitly reclassified with a documented protocol-boundary rationale. Closures so far: item 1 (`--stop-at`/`--stop-after`) in v0.14.0; item 2 (daemon auth group rules) in v0.15.0; item 3 (`--file-transfer-budget`) in v0.16.0; item 4 (PROXY protocol) in v0.17.0; item 9 (module `hosts allow`/`hosts deny` ACL) in v0.18.0; item 8 (daemon inetd/Unix-socket listener) in v0.19.0; item 7 (`--stream-source`) in v0.20.0; item 6 (sparse files + append prefix preservation) in v0.21.0. Items 8 and 9 were **discovered** while porting item 4; both are now closed — the `unix:` ACL rule from v0.18 fires over a real named-Unix-socket inetd session in v0.19. Remaining open: item 5 (fileflags/nodump).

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

## 5. Protocol alignment for v0.8 (metadata: `-D` / `-X` / `-A`)

Like v0.6, v0.8 is not a port of individual upstream commits but a source-level port of
the metadata wire formats (reference: rsync 3.2.7 `/tmp/rsync-3.2.7`).

| C source reference | gosync-side implementation | status |
|---|---|---|
| `flist.c:621-635` (send) / `904-922` (recv) device entry encoding (`XMIT_SAME_RDEV_MAJOR`, `write_varint30` major, always-written minor, no rdev for `IS_SPECIAL` on proto>=31) | `lib/rsync/sender.go` (`sendOneFileEntry`), `lib/rsync/flist_reader.go` (`readOneFileEntry`), `lib/syscompat/node_unix.go` (`StatRdev`) | ✅ verified (FIFO both directions vs. real 3.2.7) |
| `generator.c:1615-1673` node materialization (`do_mknod` / `do_mkfifo`, `quick_check_ok`) | `lib/rsync/receiver.go` device/special branch, `lib/syscompat/node_unix.go` (`Mknod` / `Mkfifo`) | ✅ verified (non-root degrades to a warning like upstream) |
| `xattrs.c:receive_xattr` / `send_xattr_request` / `recv_xattr_request` | `lib/rsync/sender.go` (`collectXattrs`, `readXattrRequest`, `writeXattrResponse`, `ForwardToReceiver`), `lib/rsync/flist_reader.go` (`readXattrs`), `lib/rsync/receiver.go` (`sendXattrRequest`, `recvXattrResponse`, 4d landing) | ✅ verified — full abbrev round trip both directions vs. real 3.2.7: >32-byte values send a bare-MD5 digest, the receiver requests and lands the complete value; xattr response sits **before** sum_head per `sender.c:191` (the old after-sum_head position only worked by accident in whole-file mode) |
| `xattrs.c` index dedup (`varint(ndx+1)`, literal `varint(count)` list) | same files, per-ACL-style cache | ✅ verified |
| `acls.c:send_rsync_acl` / `recv_rsync_acl` / `recv_acl_access` (`XFLAG_NAME_IS_USER=0x0002`, `XFLAG_NAME_FOLLOWS=0x0001`, `XMIT_*_OBJ` flags, `NO_ENTRY=0x80`) | `lib/rsync/acl.go` (`writeRSyncACL` / `readRSyncACL`), unit tests in `lib/rsync/acl_test.go` | ✅ verified |
| `acls.c:rsync_acl_strip_perms` / `rsync_acl_fake_perms` / mask back-fill in `recv_rsync_acl` | `lib/rsync/acl.go` (`stripACL`), `lib/rsync/receiver.go` (mode-derived object bits before landing) | ✅ verified |
| `acls.c:id_access_sorter` (users first, then by id — required by `SMB_ACL_NEED_SORT`) | `lib/rsync/acl.go` (`sortACLNames`, called from `CollectFilesToSend`) | ✅ verified (was a real bug: user entries landed as group entries) |
| `lib/sysacls.c` `HAVE_OSX_ACLS` branch (`acl_get_entry` / `acl_get_qualifier` + `mbr_uuid_to_id`; `sys_acl_set_info` via `acl_create_entry` + `mbr_uid_to_uuid` + `acl_set_file(ACL_TYPE_EXTENDED)`) | `lib/syscompat/acl_darwin.go` (cgo, read + write) | ✅ verified (macOS → Linux → macOS round trip preserves named ACEs) |
| Linux POSIX ACL xattr binary layout (`linux/posix_acl_xattr.h`: version 2 + `{u16 tag, u16 perm, u32 id}` entries) | `lib/syscompat/acl_linux.go` (pure Go, keeps `CGO_ENABLED=0` for linux builds) | ✅ verified |

### Documented divergences

1. **macOS xattr names gain a `user.` namespace on the wire.** macOS xattr names carry no
   namespace prefix, while Linux `setxattr` rejects names without one. `XattrNameForWire`
   adds `user.` on darwin (and `XattrNameFromWire` strips it back), so `tag` ↔ `user.tag`
   round-trips. Upstream sends names verbatim and therefore loses macOS→Linux attributes.
   `system.*` names are filtered on Linux, matching upstream's "non-root can only save the
   user namespace" behavior.
2. **macOS ACLs are extended (NFSv4-style) ACLs, not POSIX ACLs.** Only allow ACEs are
   mapped; deny ACEs have no POSIX counterpart and are dropped, and the POSIX object
   bits (`user_obj`/`group_obj`/`mask_obj`/`other_obj`) are carried by the file mode
   instead (`GetFileACL` reports `NO_ENTRY` for all four). macOS↔macOS and
   macOS↔Linux round trips preserve named user/group entries; deny semantics do not
   survive a cross-platform hop. This is a **protocol boundary, not a gosync defect**:
   upstream rsync 3.2.7 encodes macOS named ACEs as a 25-bit access value (bit0 =
   allow/deny, bits 1–11 = flags, bits 12–24 = perms), but a POSIX receiver's
   `recv_acl_access` rejects any `access & ~SMB_ACL_VALID_NAME_BITS` (where the POSIX
   mask is `7`). Verified against a real rsync 3.2.7: `rsync -a -A` from macOS to Linux
   with a deny ACE aborts with `recv_acl_access: value out of range: 2000` (code 12).
   gosync deliberately drops deny ACEs so the rest of the transfer still succeeds.
3. **Abbreviated xattr values on non-transfer entries are not requested.** Regular
   files that are actually transferred request and land the complete >32-byte value
   via `send_xattr_request`. Directory/symlink/device entries that generate only a
   non-transfer NDX echo keep the 16-byte digest in the file list and are skipped at
   landing time (writing a digest as a value would be wrong). Upstream's generator
   issues a request for these too; gosync's simplified generator does not. This is a
   narrow corner — long xattrs overwhelmingly live on regular files — and it never
   corrupts the stream.

## 6. Protocol alignment for v0.9 (performance: bwlimit / inplace / append)

Like v0.6/v0.8, v0.9 is a source-level port of the C reference tree (`../c-rsync/`, 3.5.0dev).

| C source reference | gosync-side implementation | status |
|---|---|---|
| `io.c:sleep_for_bwlimit` + `options.c:1713-1717` (`bwlimit = (size+512)/1024`) + `bwlimit_writemax = bwlimit*128` | `lib/rsync/bwlimit.go`: `BandwidthLimiter` (cumulative-average debt pacing, min 100 ms sleep threshold), `parseBwLimit` (KB/s default, K/M/G/T suffixes), `rateLimitedWriter` chunking inside the wire `countingWriter` | ✅ verified (e2e BW-3: 1 MB @128 KB/s takes the expected 8 s) |
| `options.c:2798-2800` (server_options forwards `--bwlimit=%d`) | `protocol.go` forwards the raw value to both `rsync --server` commands (push receiver / pull sender); client paces its own writes | ✅ verified both directions |
| `generator.c:786` (append: `write_sum_head` then return — no block-sum body) + `sender.c:89` (flength from head) + `match.c:404-424` (`last_match = s->flength; s->count = 0`) | pull: `Receiver.sendBlockMetadataAppendOnly` + tail-only token stream; push: `Sender.ReadBlockMetadata` append branch (skips body, derives `BasisLen`) + `SendTokens` append branch | ✅ verified (e2e AP-1/AP-2: literal bytes == total - prefix exactly) |
| `receiver.c:352-365` (append-verify sums existing bytes) + phase-2 retry | pull: token-stream file sum compared against `existing+tail` recomputation, mismatch → same-file re-request in non-append mode (wire-equivalent to C phase 2) | ✅ verified (e2e AP-4: corrupted prefix detected and repaired via full re-transfer) |
| `sender.c:318-330` (phase 2 flips `append_mode` for FLAG_FILE_SENT entries) | `Sender.SendFiles` NDX loop switches to regular delta from `phase >= 1` (append head parsing disabled) | ✅ verified (was a real desync: phase-2 sum_head with body read as append head → `ndx 9 out of range`) |
| `generator.c:1845` (skip when `st_size >= F_LENGTH`) | pull skips without NDX when destination ≥ source | ✅ verified (e2e AP-5 via unchanged mtime) |
| `options.c:2399-2440` (append implies inplace, conflicts) | `lib/cli/parser.go` conflict checks + implications | ✅ verified (unit tests) |
| `sender.c:229-238` / `io.c:754-775` / `flist.c` `NDX_FLIST_OFFSET`/`NDX_FLIST_EOF` (inc_recurse interleaved flist chunks) | **not ported — protocol boundary**. Requires select-driven multi-IO interleaving between NDX reads; gosync's sequential write model has no such point, and every e2e assertion depends on the batch flist semantics. gosync never advertises `CF_INC_RECURSE`, so real servers fall back to batch mode | 📋 documented divergence |

Baseline commit is unchanged: v0.9 ports options from the reference tree rather than commits newer than `df0bb4e`.

## 7. Protocol alignment for v0.9.1 (single-file push)

| Upstream reference | gosync implementation | Status |
|---|---|---|
| `main.c:755-769` (destination file requires `file_total == 1`; `> 1` → "destination must be a directory") | single-file sources omit the synthetic `.` top-dir flist entry (`Sender.omitTopDir`), so `file_total == 1` and the remote accepts an explicit destination filename | ✅ verified against real rsync 3.2.7 (single file → explicit name, rc=0, content overwritten) |
| `flist.c` traversal (single-argument source yields one entry named after the argument) | `CollectFilesToSend` no longer skips the `relPath == "."` callback when the source itself is not a directory (`os.Lstat` distinguishes; `Lstat` keeps symlink sources unfollowed); entry name is `filepath.Base(src)` | ✅ verified (unit tests + e2e SF-1..SF-4) |
| NDX indexing without a top-dir entry | the sender's NDX loop normalizes `fileIdx = ndx - topDirCount`; `ndx == 0` with a directory source still maps to the `.` entry and keeps its ITEM_TRANSFER desync guard | ✅ verified (directory push regression via full e2e) |

## 8. Next incremental alignment procedure

1. **Refresh the upstream repo**: `git -C ../rsync-upstream fetch origin` (persistent clone at `../rsync-upstream/`; fall back to re-cloning `https://gitee.com/mirrors/rsync.git` only if it is missing). `fetch` updates `origin/master` but does **not** move the local `HEAD` — always evaluate against `origin/master`, never `HEAD` (a bare `fetch` with `HEAD`-based `git log` silently reports no new commits and misses the alignment).
2. **List new commits**: `git log --date=short --pretty=format:"%h %ad %s" e72a464..origin/master`.
3. **Evaluate each commit** — classify into exactly one of three buckets (the missing-foundation case is NOT a skip reason):
   - **(A) skip — not rsync feature semantics**: CI / build / docs / testsuite, C-internal refactors with no wire-format or behavioral change, and deliberately-excluded protocol boundaries (e.g. `inc_recurse`). These do not create a gosync gap.
   - **(B) port now — feature semantics + gosync already has the foundation**: implement and verify in this pass.
   - **(C) backlog — feature semantics but gosync lacks the foundation**: **this is a gap to close, not a skip**. Record it in §2c with its dependency/cost, then schedule the port. Refusing to port purely because the foundation is missing would freeze gosync and leave it permanently behind.
4. **Port**: CLI option → `RsyncOptions` → sender/receiver propagation → `Receiver`/`Sender` implementation → unit tests + e2e (`test/e2e_ssh.sh`, target config in `test/.e2e_target.sh`).
5. **Update the baseline**: after porting and verifying, update the baseline commit in section 1 to the new upstream `origin/master`, refresh the section-2 review table, and clear WIP statuses in section 3. Always read `origin/master`, not local `HEAD` (step 1).

## 9. v0.22.0 — dir-merge filter rules + progress2 ETA

Two non-commit-tied alignments landed in v0.22.0 (both source-level ports of
the C reference tree / previously-deferred items):

| Feature | C reference | gosync implementation | status |
|---|---|---|---|
| per-directory merge files (`.` / `:` / `--filter=merge,dir-merge`) | `exclude.c:parse_rule_tok` (`FILTRULE_MERGE_FILE`/`PERDIR_MERGE`), `parse_merge_name`, `push_local_filters`/`pop_local_filters`, `parse_filter_file` | `lib/filter/merge.go` `MergeStack` (push/pop layers, child-rules-first, `n` no-inherit, `e` exclude-self, `w` word-split, `-`/`+` no-prefixes); `Rule` extended with merge flags; `WirePrefix`/`WireStrings` emit `:`/`n`/`w`/`e`; wired into `collectFilesToSendPolicy` | ✅ verified: parse unit tests + stack-semantics tests + gosync-push vs native 3.4.3 e2e (inherit / child-override / `e` / `n` / long form all match) |
| progress2 ETA column (`02e630a`, previously skip) | `progress.c:rprint_progress` `show_elapsed` + `??:??:??` for zero-rate ETA | `lib/rsync/progress.go`: `globalLine(final bool)` shows ETA on intermediate rows, elapsed on final; `formatETA` with zero-rate/unknown handling | ✅ verified: unit tests (`TestFormatETA`, `TestProgress2ETAMidVsFinal`, `TestProgress2ZeroRateUnknown`) |

Note: gosync local-copy path uses `flist.ScanDirectory` and does not apply
filter rules (pre-existing; filters are a sender/remote-mode feature — see §2
"gosync uses SSH remote mode"). dir-merge is therefore exercised on the push
(sender) path, which is where upstream applies it too.
