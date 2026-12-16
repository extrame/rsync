# rsync — a Go implementation of rsync

> **⚠️ Warning: this project is a Go rewrite of rsync and is not feature-complete yet. Do not use it in production. Use with care!**

## Overview

A pure-Go reimplementation of rsync providing cross-platform file synchronization. It speaks the rsync protocol and can talk to native rsync servers.

**Go module**: `github.com/extrame/rsync`

## Installation

### Using go install (recommended)

```bash
# Installs into $GOPATH/bin or $HOME/go/bin
go install github.com/extrame/rsync/cmd/rsync@latest
```

The `rsync` binary is then available on your command line.

### Building from source

```bash
git clone https://github.com/extrame/rsync.git
cd rsync
make
```

## Current status

The project is under active development. The core protocol stack has passed end-to-end testing against a real rsync 3.2.7 server (SSH mode): both push and pull, incremental delta transfer, compression, `--delete`, symlinks, mtime, and permission/ownership persistence (`-p/-o/-g`) all work. Functionality is still incomplete — not recommended for production.

`test/e2e_ssh.sh` passes 71/71 assertions against a real rsync 3.2.7 server (see "Testing" below).

## Implemented features

### Core protocol
- ✅ rsync protocol version 31/32 handshake
- ✅ Multiplexed data frame encoding/decoding
- ✅ File list generation and parsing
- ✅ Incremental checksum matching (delta transfer)
- ✅ Token stream encoding/decoding (literal and match tokens)
- ✅ Negotiated strings handshake (rsync 3.2+ `client_info` 'v'): compress/checksum algorithm negotiation
- ✅ MD5 file checksums

### Checksum algorithms
- ✅ MD5, xxhash64 (`xxh64` / `xxhash`), xxh3-64, xxh3-128 (`xxh128`)
- ✅ `--checksum-choice` explicit selection; otherwise negotiated with the server
- ⚠️ md4/sha1 intentionally not offered (not implemented in gosync)

### Compression
- ✅ `-z` compressed transfer (DEFLATED_DATA block format)
- ✅ zlib (deflate), zstd, and lz4 token streams (send/receive, including incremental delta transfer)
- ✅ `--compress-choice` explicit selection; otherwise negotiated with the server (zstd/lz4/zlib)

### Transfer modes
- ✅ Local file synchronization
- ✅ SSH remote sync (both push local→remote and pull remote→local)
- ✅ Symlink preservation (`-l` / `-a`, push and pull; link targets transferred per protocol)
- ✅ Hard link preservation (`-H` / `-a` includes `-H`): grouped by `dev:ino` and encoded with the proto>=30 `XMIT_HLINKED`/`XMIT_HLINK_FIRST` abbreviated entries; verified against real rsync 3.2.7 in both directions (push groups followers on the remote; pull links them locally; incremental updates re-link the whole group to the new inode, matching upstream behavior)
- ✅ Device and special file support (`-D` = `--devices --specials`; block/char devices encode major/minor, FIFOs and sockets carry no rdev on proto>=31 — verified bidirectionally against real rsync 3.2.7)
- ✅ Extended attribute support (`-X`): full `xattrs.c` wire format (index-based deduplication, `MAX_FULL_DATUM` abbreviated digests with the secondary request round-trip, including non-transfer entries — directories/symlinks/devices), both push and pull, over SSH and `rsync://`
- ✅ ACL support (`-A`): `acls.c` wire format (access ACL for every non-symlink, default ACL for directories, NO_ENTRY stripping, named-entry deduplication). Linux uses the `system.posix_acl_*` xattr layout directly; macOS maps to/from extended ACLs via `acl_get_file`/`acl_from_text`-free cgo (`acl_create_entry` + `mbr_uid_to_uuid`), so `-A` round-trips in both directions
- ✅ Go sender ↔ rsync 3.x server (SSH mode, with `--delete` and mtime preservation)
- ✅ Single-file push: the source can be a regular file or a symlink (not followed); the destination may be a directory (lands as `dest/basename`) or an explicit filename (`main.c:768` file_total==1 semantics — no synthetic `.` top-dir entry is sent for a single-file source)
- ✅ rsync 3.x server → Go receiver (SSH pull, with incremental delta and `-z` compression)
- ✅ Bandwidth limiting (`--bwlimit`): cumulative-average output throttle ported from `io.c:sleep_for_bwlimit` (bursts allowed, long-term rate capped; chunking mirrors `bwlimit_writemax`). The value is forwarded to the remote server as a server option (`options.c:server_options`), so pull (remote sender) is throttled on the remote side while push is throttled locally
- ✅ In-place updates (`--inplace`): the receiver writes the destination file directly instead of tmp+rename, preserving the inode (verified by e2e across an incremental update)
- ✅ Resumable append (`--append` / `--append-verify`): the destination file is treated as a prefix of the source; only the trailing bytes are transferred (generator sends a bare sum_head, the sender emits the tail as literal data — `generator.c:786`, `sender.c:89`, `match.c:match_sums` append branch). `--append-verify` validates existing bytes against the token-stream file sum and falls back to a full re-transfer on mismatch (upstream phase-2 semantics; push honors the generator's phase-2 re-send by switching back to regular delta). Files that are already at least as long as the source are skipped, matching `generator.c:1845`. Append implies inplace; both reject `--partial-dir` and `--append` rejects `--whole-file` (as upstream)

> Key protocol details learned from integrating with real rsync 3.2.7: file lists are received in wire traversal order and must be sorted with `f_name_cmp` to align with NDX indices; `read_ndx` incremental encoding starts with prev=-1; the generator also sends NDX for non-transfer entries such as directories (each needs an echo); push teardown requires reading the generator's final goodbye DONE, writing back the echo DONE, then reading the echo confirmation (`read_final_goodbye`) — otherwise the generator reports code 12; the sender unconditionally reads the filter list terminator; the SSH exec payload must be marshalled with `ssh.Marshal`.

### Command-line options
- ✅ `-r` recursive sync
- ✅ `-a` archive mode (-rlptgoD)
- ✅ `-z` compressed transfer
- ✅ `-v` verbose output
- ✅ `-u` update mode (skip older files)
- ✅ `-n` dry-run mode
- ✅ `--delete` delete extraneous files (push: executed by the remote server; pull: executed by the local receiver — both directions supported)
- ✅ `--checksum` skip based on checksums
- ✅ `-p` preserve permissions (chmod, including setuid/setgid/sticky bits)
- ✅ `-o` / `-g` preserve owner/group (chown/lchown; best-effort degradation without root, non-fatal)
- ✅ `--port` explicit SSH port (highest priority, overrides `~/.ssh/config`)
- ✅ `--backup` / `--backup-dir` / `--suffix` backups (existing files backed up before overwrite, default `~` suffix; `--backup-dir` keeps relative paths without suffix; with `--backup --delete`, deleted items go to the backup dir)
- ✅ `--progress` per-file live progress (size/percent/rate/elapsed refreshed via `\r` during transfer, upstream-style stats line on completion; automatically degraded on non-TTY output)
- ✅ `--info=progress2` global progress (single line refreshed for all files: cumulative bytes/percent/rate/`(xfr#, to-chk)`; skipped files excluded from totals, matching upstream rsync 1915782; one final line on non-TTY)
- ✅ `--stats` transfer statistics (push/pull; `Number of files` bucketed by type, `Matched data` reflecting actual delta hit bytes)
- ✅ `--checksum-choice=NAME` / `--compress-choice=NAME` explicit algorithm selection (default: negotiate with server)
- ✅ Full filter rule engine (`--exclude`, `--include`, `--exclude-from`, `--include-from`, `--filter`/`-f`, `--cvs-exclude`/`-C`, `--delete-excluded`): a faithful port of `exclude.c` rule parsing/matching (`-`/`+`/`H`/`S`/`P`/`R`/`!` prefixes with `/`, `!`, `r`, `s`, `p`, `C` modifiers), the `wildmatch` glob engine (`*` does not cross `/`, `**` does, `[...]` classes, `\` escapes), and first-match-wins semantics. Rules keep their command-line order across mixed flags, are transmitted over the socket (not argv) exactly like upstream, and protect/delete per rule with `--delete` / `--delete-excluded` in both directions.
- ✅ Transfer report (upstream rsync style per-file line by default: `1.43M 100% 339.02kB/s 0:00:04 (xfr#1, to-chk=3/5)`)

## Not implemented

### Protocol layer
- ❌ Batch mode
- ⚠️ Incremental recursion (inc_recurse): the client never advertises `CF_INC_RECURSE`, so real servers fall back to the batch file-list mode; gosync itself has no incremental file-list mode. Enabling it upstream requires select-driven interleaving of extra flist chunks between every NDX read (`sender.c:229-238`), which the sequential write model cannot express
- ⚠️ macOS deny ACEs are dropped — upstream rsync 3.2.7 itself rejects them on a POSIX receiver (`recv_acl_access: value out of range`), so this is a protocol boundary, not a gosync defect. Local→local sync (`syncLocal`) does not apply `-X`/`-A` at all; remote transfers (SSH and `rsync://`) do

### Compression algorithms
- ❌ zlibx compression variant
- ⚠️ SHA1 checksum (not implemented; not offered in negotiation)

### Networking
- ✅ rsync daemon client & server mode (`rsync://host:port/module` / `host::module`, module list, MD5 challenge-response auth, `--daemon --config=<file>` endpoint). The server honours `auth users` rules (v0.15): ordered username / `@group` wildcard rules with `:deny` / `:ro` / `:rw` options and `@group:password` secrets, including the upstream `e72a464` protections (an alias whose system spelling differs, or a failed group lookup, is refused rather than falling through to a later rule). `:ro`/`:rw` are parsed but module `read only` is not yet enforced in the transfer phase. Module `hosts allow` / `hosts deny` ACLs (v0.18) are checked before auth: literal IP, IPv4/IPv6 CIDR, dotted netmask, hostname wildcards and the `unix:` named-socket rule, with global→module inheritance and `reverse lookup` / `forward lookup` controls; PROXY-forwarded clients are matched on the forwarded address. An inetd / socket-activation entry (v0.19) accepts an already-connected stdin socket so a named Unix socket can actually reach the daemon and the `unix:` rule fires; normal operation still uses the TCP listener
- ✅ PROXY protocol in the daemon (v0.17, upstream `adfb1e8`): `proxy protocol = true` makes the daemon consume a PROXY v1/v2 header before the `@RSYNCD` greeting, and `proxy protocol hosts` lists the trusted proxies (`*`, exact address, CIDR, netmask, and the `unix:` peer token). Only a verifiable peer may inject a header — a filesystem-named Unix socket matches `unix:` / `*`, while abstract and unnamed Unix sockets are refused even under `*`. Peer classification lives in the OS layer (`syscompat.DescribePeer`, with fail-closed stubs on Windows/other platforms); see `docs/proxy-protocol.md`
- ✅ IPv6 support (`rsync://[::1]:port/module`, `[::1]::module`, and IPv6 SSH hosts)
- ✅ `--partial` / `--partial-dir` (pull: interrupted transfers keep received bytes; without `--partial-dir` the partial is kept under its real name and automatically serves as the delta basis on the next run; push forwards the option to the remote receiver)

### Advanced options
- ✅ `-L` / `--copy-links` (v0.11): dereferences symlinks to their referent — regular files *and* directories (the sender collector recurses into linked dirs, with ancestor-chain cycle protection).
- ✅ `-k` / `--copy-dirlinks`, `-K` / `--keep-dirlinks`, `--safe-links`, `--copy-unsafe-links` (v0.11): the full link-policy family, sender- and receiver-side as upstream assigns them, verified against a local rsync 3.4.3 daemon in both directions (push and pull).
- ✅ `--link-dest` / `--copy-dest` / `--compare-dest` (v0.11): incremental-backup basis directories — hardlink / copy / skip files that already match a prior snapshot. Repeatable; bases tried in order. Verified against rsync 3.4.3 locally (28/28) and via daemon push (17/17).
- ✅ `--files-from` / `--from0` (v0.12): transfer only the listed paths. NUL-separated with `--from0`, otherwise line-based; blank lines and `#`/`;` comments are skipped, any `..` segment is rejected, and implied parent directories are added automatically. Verified locally and over rsync:// (18/18).
- ✅ `--max-size` / `--min-size` (v0.12): a faithful port of `options.c:parse_size_arg` (unit suffixes `b/k/m/g/t/p`, `KB`=1000 vs `KiB`=1024, trailing `+1`/`-1`). Filtering happens where upstream does it: in the *generator*. For a push that generator lives on the remote side, so the daemon receiver applies the filter too. Verified against rsync 3.4.3 (26/26).
- ✅ `--modify-window` / `-@` (v0.12): mtime comparison tolerance (`util1.c:same_time` — negative = exact, 0 = whole seconds, positive = `|Δ| <= window`). Applied to the directory/device quick-checks and to `--link-dest` basis matching; forwarded as `-@N` / `--modify-window=N`. Verified against a native daemon with in-window and out-of-window targets (5/5).
- ✅ `--timeout` (v0.12): I/O idle timeout on the transfer connection. The deadline is anchored to the last successful I/O in *either* direction (`io.c:check_timeout`'s `MAX(last_io_in, last_io_out)`), so a busy direction keeps the session alive; SSH channels — which cannot carry deadlines — are covered by a watchdog that closes the connection. Forwarded as a server option, and a trip exits with code **30** (`RERR_TIMEOUT`) like upstream. Verified against a deliberately-stalled daemon: gosync aborts at 2.0 s, native at 3.0 s, both with rc=30 (20/20).
- ✅ `--delete-before` / `--delete-during` / `--delete-delay` / `--delete-after` and `--delay-updates` (v0.12): mutually exclusive (as upstream), any timing implies `--delete`, and when a timing is given only the timing flag is forwarded. The local path and the daemon receiver both honour before/after ordering. Verified locally and over rsync:// (40/40).
- ✅ `--stop-at` / `--stop-after` (`--time-limit`) (v0.14): wall-clock time-bounded transfer. Both reduce to an absolute deadline (`options.c:stop_at_utime`); `--stop-at` accepts the full range of upstream date forms with today/tomorrow field completion, and carries the upstream `70a6dff` / `46c031c` overflow + trailing-text guards (oversized or malformed values are rejected). A trip prints `stopping at requested limit` and exits **30** like upstream. Client-side only (upstream does not forward these through `server_options`). On remote paths the deadline is checked on every protocol read; on local→local transfers it is checked at file boundaries.
- ✅ `--file-transfer-budget=SIZE` (v0.16): bound the total admitted regular-file length in a local copy (upstream `305e73b`). Counts logical file lengths of files that actually need transferring (a new local quick-check skips already-matching files, mirroring `generator.c`'s `destination_quick_check_ok`); exact fits are admitted, a zero budget admits empty files, and the first file that does not fit leaves its target untouched, stops all later scheduling and exits **23** (`RERR_PARTIAL`). Local copy only — rejected for remote/daemon endpoints and with deletion/backup/partial/in-place/basis/device/hard-link modes. Native 3.4.3 predates the option, so it is validated against the upstream manpage/testsuite semantics rather than a native cross-check.
- ✅ `--stream-source` / `--stream-size=SIZE` / `--stream-timeout=SECONDS` (v0.20): copy one local FIFO as a regular file with exact-size + EOF gating (upstream `60b2ccf`, Linux-only like upstream). Reads exactly `--stream-size` bytes and requires EOF before publishing; short/exceeds/non-FIFO exit **11** (`RERR_FILEIO`), timeout exits **30** (`RERR_TIMEOUT`). Stages into a same-directory temp file and atomically renames only on success, so a failed or interrupted stream leaves the destination untouched. The wait uses `poll()` on Linux/most *BSD and `select()` on darwin/netbsd (XNU `poll()` does not wake on empty-FIFO EOF); non-Linux platforms report `not supported on this platform` at option validation, matching upstream. Delta block reuse is intentionally omitted (gosync's local path is `io.Copy`). See `docs/stream-source.md`.
- ❌ Merge-file filter rules (`.` / `:` / merge modifiers); `.cvsignore` files are read only via `--cvs-exclude`'s built-in default list

> `--delay-updates` is accepted and forwarded to the remote rsync (which stages into `.~tmp~` and renames), but the local and Go↔Go paths do not stage — the final tree is identical, only the intermediate visibility differs. And unlike upstream, gosync does not emit keep-alive frames while a peer is busy elsewhere, so a legitimate long pause (very large file list, slow disk) can trip `--timeout` where C rsync would have kept the session alive.

### `--delete` notes

`--delete` works in both directions:

- **push** (local→remote): deletion is performed by the remote `rsync --server` process. The protocol layer sends the `--delete` option, the filter list terminator, the `XMIT_TOP_DIR` flag on directory entries, and consumes the trailing `NDX_DEL_STATS`.
- **pull** (remote→local): deletion is performed by the local receiver. [receiver.go](lib/rsync/receiver.go) compares the local tree against the received file list and removes local files/directories/symlinks that are absent from the list (mirroring the C generator's delete pass with delete-before semantics), then reports counts via `NDX_DEL_STATS(-3)` + 5 varints; the teardown handshake consumes the forwarded del_stats correctly.

> Note: the native server mode ([server.go](lib/rsync/server.go), i.e. a real rsync client pushing into a Go server) does not yet implement receiver-side deletion; the daily SSH push/pull paths are fully supported. Filter rules are applied to deletion (local tree walk) on both directions, and hard links are not yet linked in native server mode.

## Project layout

```
rsync/
├── cmd/
│   └── rsync/             # main CLI entry point
├── lib/
│   ├── cli/               # command-line parsing
│   ├── checksum/          # checksum implementations (MD4/MD5)
│   ├── compress/          # compression helpers
│   ├── flist/             # file list handling
│   ├── match/             # matching algorithms
│   ├── remote/            # remote connections
│   ├── rsync/             # core protocol implementation
│   │   ├── compressed.go    # compressed token stream
│   │   ├── flist_reader.go # file list reading
│   │   ├── multiplex.go    # multiplexing
│   │   ├── progress.go     # live progress (--progress / --info=progress2)
│   │   ├── receiver.go     # receiver side
│   │   ├── sender.go       # sender side
│   │   └── ...
│   ├── ssh/               # SSH connection library
│   └── syscompat/         # system compatibility layer (uid/gid extraction, chown/lchown, terminal detection, ssh-agent — all platform differences centralized here; business code only depends on abstract interfaces)
└── Makefile
```

## Basic usage

```bash
# Local sync
rsync -avz /path/to/source/ /path/to/dest/

# SSH remote sync
rsync -avz /path/to/source/ user@host:/path/to/dest/

# Dry run (no files transferred)
rsync -avzn /path/to/source/ /path/to/dest/

# Delete extraneous files on the destination
rsync -avz --delete /path/to/source/ /path/to/dest/

# Show version
rsync --version
```

## Using as a Go library

```go
import (
    "github.com/extrame/rsync/lib/rsync"
)

opts := &rsync.RsyncOptions{
    Archive:     true,
    Compress:    true,
    Source:      []string{"/path/to/source/"},
    Destination: "/path/to/dest/",
}

sync := rsync.NewRsync(opts)
if err := sync.Sync(); err != nil {
    panic(err)
}
```

## Testing

```bash
# Unit tests
go test ./lib/rsync/ ./lib/checksum/

# Compression-related tests
go test ./lib/rsync/... -v -run TestCompressed
```

### End-to-end tests against a real rsync

`test/e2e_ssh.sh` connects to an SSH host running rsync 3.2.7 (the target is read from the script's top-level `HOST` / `PORT` / `USER` environment variables or built-in defaults — substitute your own server), covering push/pull, incremental delta, compression, `--delete` (both directions), symlinks (push preservation + pull `-r` skip / `-a` persistence), mtime, `-p/-o/-g` metadata persistence, `--backup` (including `--backup-dir` + `--delete`), dry-run, v0.6 algorithm negotiation (explicit `--checksum-choice` / `--compress-choice` plus a compressed-delta assertion), v0.7 filter rules (push/pull `--exclude`, ordered `--filter` combinations, `--delete --exclude` protection, `--delete-excluded`) v0.7 hard links (`-H` push grouping + incremental re-grouping, `-H` pull local linking + incremental re-linking), v0.8 metadata (`-D` FIFO in both directions, `-X` xattr in both directions, `-A` ACL wire parse + landing, plus >32-byte abbreviated xattr values in both directions), v0.9 performance (`--bwlimit` rate assertion with content check, `--append` tail-only transfer, `--append-verify` fallback to full re-transfer, `--inplace` inode preservation), and v0.9.1 single-file push (→ directory with `Files scanned=1`, → explicit filename, with `--bwlimit`, with `--inplace`, symlink sources kept unfollowed in both destination shapes) — 112 assertions total, verified with md5 checksums and remote/local inode comparison:

```bash
./test/e2e_ssh.sh
# Latest run: PASS=71 FAIL=0
```

The test target is read from `test/.e2e_target.sh` (local private config, not committed; e.g. `HOST=1.2.3.4 PORT=22 RUSER=root`), and can be overridden with the `HOST` / `PORT` / `USER` environment variables.

Debug output is disabled by default; set `GOSYNC_DEBUG=1` to print protocol interaction details to stderr for troubleshooting. Errors from the real server (e.g. `[rsync-stderr]`) are always shown.

> Push teardown implements the full goodbye two-way handshake (`ReadFinalGoodbye`): read the generator's final DONE, write back the echo DONE, then read the echo confirmation. The server generator no longer prints `connection unexpectedly closed` (code 12); server stderr is clean and the client exits 0 across basic/incremental/`--delete`/`-z`/`-a` scenarios.

## Tech stack

- **Go 1.26**
- **cobra** — CLI framework
- **compress/flate** — pure-Go DEFLATE compression (no cgo dependency, cross-compilable)

## Compatibility with native rsync

| Scenario | Status | Notes |
|------|------|------|
| Go sender → rsync 3.x server (push) | ✅ Works | SSH mode, incremental delta, `-z`, `--delete`, mtime, `-p/-o/-g` metadata (chown correct when remote is root); full goodbye handshake, no code 12 |
| rsync 3.x server → Go receiver (pull) | ✅ Works | SSH mode, incremental delta, `-z`, `--delete`, mtime, `-p/-o/-g` metadata; file list sorted with `f_name_cmp` to align NDX |
| rsync daemon client → rsync 3.x daemon | ✅ Works | `@RSYNCD` handshake with subprotocol + digest list, MD5 auth (`RawStdEncoding`, pad=0), push/pull/incremental, cross-verified against rsync 3.4.3 |
| rsync 3.x client → gosync `--daemon` server | ✅ Works | module list + auth, server-side push/pull; goodbye/stats sequence aligned with native rsync (`do_server_sender`), inc_recurse not advertised |
| IPv6 endpoints | ✅ Works | `[::1]` in daemon URLs and SSH hosts; daemon endpoint listens dual-stack |

## License

Released under the same license as rsync (see [LICENSE](LICENSE)).

## Contributing

Contributions are welcome! Please make sure existing tests pass and add test cases for new features.

> **Language policy: commit messages and documentation must be written in English.** See [CONTRIBUTING.md](CONTRIBUTING.md).

## Roadmap

1. **v0.1** ✅ — core protocol stack + two-way integration with real rsync 3.2.7 (delta transfer, compression, SSH push/pull)
2. **v0.2** ✅ — alignment with common native rsync features (`--delete` receiver side, symlinks, `-p/-o/-g` metadata, upstream-style transfer report)
3. **v0.3** ✅ — backup options (`--backup` / `--backup-dir` / `--suffix`, push/pull)
4. **v0.4** ✅ — live progress (`--progress` / `--info=progress2`) + system compatibility layer `lib/syscompat`
5. **v0.4.1** ✅ — `--stats` transfer statistics + **fixed bidirectional delta degrading to full transfer** (block strong-sum seed order mismatched the peer; Matched data was always 0 and incremental transfers always sent everything)
6. **v0.5** ✅ — transfer reliability: `--partial` / `--partial-dir`, pull `--delete` auto-creates the destination directory, fixed a basis-out-of-range panic in the pull signature generator (silent transfer loss when the basis file was smaller than the remote file), and e2e delta-effectiveness assertions (`Matched data > 0` on both push and pull)
7. **v0.6** ✅ — algorithm negotiation (zstd/lz4/zlib compression + MD5/xxhash checksums via the rsync 3.2+ negotiated-strings handshake), `--checksum-choice` / `--compress-choice`, and delta transfer over all three compression codecs
8. **v0.7** ✅ — full filter rule engine (exclude.c rule syntax + wildmatch port, socket-side rule transfer, delete protection/`--delete-excluded` in both directions) and hard link preservation (`-H`, proto>=30 abbreviated entries, verified bidirectionally against real rsync 3.2.7)
9. **v0.8** ✅ — metadata completeness: ACL (`-A`), xattr (`-X`), device/special files (`-D`). Merge-file filter rules are deliberately dropped (rarely used; the v0.7 engine covers practical usage)
10. **v0.9** ✅ — large-scale performance: `--bwlimit` (cumulative-average throttle, both directions via server-option forwarding), `--inplace` and `--append(-verify)` (bare-sum_head tail transfers, append-verify fallback, upstream phase-2 handling). Incremental recursion (inc_recurse) was evaluated and deliberately kept out — its sender-side interleaved flist chunks require the select-driven multi-IO loop that gosync's sequential write model cannot express; documented as a protocol boundary (real servers fall back to batch mode since gosync never advertises `CF_INC_RECURSE`)
11. **v0.10** ✅ — beyond-SSH: rsync daemon client mode (`rsync://` handshake with subprotocol + digest list, MD5 challenge-response auth), a native gosync `--daemon` server endpoint (module list + auth, server-side sender/receiver), and IPv6 endpoints. Both cross-combinations (C client ↔ Go daemon, Go client ↔ C daemon) verified locally against rsync 3.4.3 — push, pull, auth, incremental delta all match native rsync byte-for-byte. Batch mode, zlibx and SHA1 stay out of the roadmap (low value)
12. **v0.11** ✅ — link policy & destination-anchored sync: link-policy family (`-L`, `-k`, `-K`, `--safe-links`, `--copy-unsafe-links`; verified both directions) and dest-basis family (`--link-dest` / `--copy-dest` / `--compare-dest`; local 28/28 + daemon-push 17/17 against rsync 3.4.3). Merge-file filter rules stay out (rarely used)
13. **v0.12** ✅ — transfer selection & timing: `--files-from` / `--from0` (18/18), `--max-size` / `--min-size` (26/26), `--modify-window` (5/5), `--timeout` (20/20), and the delete-timing family + `--delay-updates` (40/40) — all cross-checked against rsync 3.4.3 locally and over rsync://. Verification surfaced one self-inflicted regression (the `SizeFilter` zero value silently meant "only zero-length files", which made a daemon push drop every non-empty file when no size option was given) and one genuine gap (in a push the generator lives on the *receiver* side, so the daemon receiver now applies the size filter too)
14. **v0.13** ✅ — residual-gap cleanup: abbreviated xattr secondary requests for non-transfer entries (directories / symlinks / devices), plus the **`-X`/`-A` daemon argument chain** that had silently made both flags no-ops over `rsync://` in either direction. A directory carrying a >32-byte xattr with no transfer-file twin to fill the shared `xattrCache` used to land with `skip unresolved abbrev`; it now issues the same `ITEM_REPORT_XATTR` request the transfer path does. Fixing the sender's request trigger (it keyed off `ITEM_TRANSFER` as well, deadlocking every `-X` pull once the daemon sender actually enabled xattrs) surfaced as `read sum_head: unexpected EOF`. Cross-checked against rsync 3.4.3 — **25/25** (pure-dir 60 B/80 B, shared-cache, dir+symlink+fifo, pull and push in both client pairings, `-X -A`). Incremental recursion (inc_recurse) remains a documented protocol boundary — enabling it would require rewriting the sequential write model, and its benefit does not justify that risk
15. **v0.14** ✅ — first upstream-alignment backlog closure under the corrected criterion ("missing foundation = gap to close, not a skip"): `--stop-at` / `--stop-after` (`--time-limit`), from upstream commits `70a6dff` + `46c031c`. Faithful `parse_time` port covering all upstream date forms with the `INT_MAX` overflow guard and `--stop-after` trailing-text/overflow validation; deadline enforced on every protocol read (remote) and at file boundaries (local), tripping with rc=30. Cross-checked against native rsync 3.4.3 (all date formats rc=0, trees identical; rejection semantics validated against upstream since 3.4.3 predates the two fixes).

16. **v0.15** ✅ — second backlog closure: rsyncd `auth users` group rules (upstream `e72a464`). The daemon's auth went from exact single-username matching to a full ordered rule engine — username / `@group` wildcards, `:deny` / `:ro` / `:rw` options, `@group:password` secrets, and the `e72a464` protections (a spelling that resolves to a different system account, or a failed group enumeration, is refused instead of falling through to a later permissive rule). System group lookup via `os/user`; wildcard reuse via exported `filter.WildMatch`. Verified 8/8 by protocol handshake against a live daemon plus unit tests.

17. **v0.16** ✅ — third backlog closure: `--file-transfer-budget=SIZE` (upstream `305e73b`). Bounds the total admitted regular-file length in a local copy. Required adding a local quick-check (`entryNeedsTransfer`, mirroring `generator.c:destination_quick_check_ok`) so the budget counts only files that actually need transferring; exact fits admitted, zero budget admits empty files, first over-budget file leaves its target untouched and stops all later scheduling with exit 23 (`RERR_PARTIAL`). Local-only, with the upstream incompatibility set rejected. Validated against the upstream manpage/testsuite scenarios (native 3.4.3 predates the option). Remaining backlog (PROXY protocol, fileflags/nodump, sparse, `--stream-source`) is tracked in `UPSTREAM_ALIGNMENT.md` §2c.

18. **v0.17** ✅ — fourth backlog closure: rsync daemon PROXY protocol (upstream `adfb1e8`). Adds `proxy protocol = true` + `proxy protocol hosts` (hosts-allow token syntax incl. `unix:`), PROXY v1/v2 parsing with upstream's bounds and the unsigned-length hardening, and a new OS adaptation layer for peer identity (`syscompat.DescribePeer`: inet / filesystem-named Unix / abstract Unix / other, with fail-closed stubs on Windows and non-Unix platforms). Trust requires a verifiable peer: abstract and unnamed Unix sockets are refused even under `*`, and the header read is bounded to 60 s. Remaining backlog (fileflags/nodump, sparse, `--stream-source`, daemon inetd/Unix-socket listener, module ACLs) is tracked in `UPSTREAM_ALIGNMENT.md` §2c.

19. **v0.18** ✅ — fifth backlog closure, done in reverse order per request: rsyncd module `hosts allow` / `hosts deny` ACLs (upstream `cc4eed0` + the `UNIX_ACCESS_*` refinement from `adfb1e8`). Ported `access.c`'s engine: literal IP / IPv4+IPv6 CIDR / dotted netmask, case-insensitive hostname wildcards (matching C's `strlower`+`iwildmatch`), the `unix:` named-socket rule, allow-wins-then-deny precedence, and forward-DNS fail-closed on deny lists. Global→module config inheritance plus `reverse lookup` / `forward lookup` switches; the check runs before auth and PROXY-forwarded clients are matched on the forwarded address with `unix:` disabled. 7/7 end-to-end handshake scenarios pass. The `unix:` rule is implemented but cannot fire until a Unix-socket listener exists (backlog item 8). Remaining backlog (fileflags/nodump, sparse, `--stream-source`, daemon inetd/Unix-socket listener) is tracked in `UPSTREAM_ALIGNMENT.md` §2c.

20. **v0.19** ✅ — sixth backlog closure (reverse order): the daemon inetd / Unix-socket listener, the foundation gap that kept v0.18's `unix:` rule from ever firing. `syscompat.InetdConn()` checks whether stdin is an already-connected stream socket (`SO_TYPE` + `getpeername`; named/abstract Unix accepted, unnamed socketpair and pipes rejected) and wraps it for full-duplex I/O; Unix is fully implemented, Windows/wasm are fail-safe stubs (see `docs/daemon-socket.md`). `runDaemon` probes this before listening and runs one `ServeConn` session over the socket when present (no TCP banner on the protocol stream), otherwise keeps the TCP accept loop. The inetd session reuses the same peer-identity path, so a named Unix socket with `hosts allow = unix:` now returns `@RSYNCD: OK` end to end. Remaining backlog (fileflags/nodump, sparse, `--stream-source`) is tracked in `UPSTREAM_ALIGNMENT.md` §2c.

21. **v0.20** ✅ — seventh backlog closure (last item, reverse order): `--stream-source` / `--stream-size` / `--stream-timeout` (upstream `60b2ccf`), local-FIFO exact-size transfer on Linux. `syscompat.ReadStreamExact` does a non-blocking open, bounded wait via `poll()` (Linux/most *BSD) or `select()` (darwin/netbsd — XNU `poll()` does not wake on empty-FIFO EOF), exact read and EOF gate with typed errors; `SyncStreamSource` verifies FIFO source + regular destination, stages to a same-directory temp file and atomically renames only on success so any failure leaves the destination untouched. CLI enforces the upstream `check_stream_options` exclusion set and Linux platform gate; exit codes 11 (`RERR_FILEIO`) for short/exceeds/non-FIFO and 30 (`RERR_TIMEOUT`) for timeout. Delta reuse intentionally omitted (gosync local path is `io.Copy`). See `docs/stream-source.md`. Remaining backlog: fileflags/nodump, sparse files.

See [CHANGELOG.md](CHANGELOG.md) for the full change history.
