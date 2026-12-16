# Changelog

All notable changes to this project are documented here. Versioning follows [Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.20.0] - 2026-12-16

Seventh backlog closure (last item, done in reverse order): `--stream-source`,
the local-FIFO exact-size transfer from upstream `60b2ccf`. The core contract —
"require an exact byte count and EOF before replacing a regular destination" —
is fully aligned; delta reuse is intentionally omitted (gosync's local path is
`io.Copy`, so FIFO and ordinary local files behave identically).

- `lib/syscompat/streamsource.go` + platform files (new): `IsFIFO` and
  `ReadStreamExact(path, size, timeout)` with typed errors (`ErrStreamShort`,
  `ErrStreamExceeds`, `ErrStreamTimeout`, `ErrStreamNotFIFO`). Non-blocking
  open so an absent writer never blocks, bounded wait via `poll()` on Linux /
  most *BSD and `select()` on darwin/netbsd (XNU `poll()` does not wake on
  empty-FIFO EOF — reproduced and fixed, matching upstream's `__APPLE__`
  fallback). Platform gate `StreamSourceSupported()` is Linux-only, matching
  upstream `SUPPORT_STREAM_SOURCE`.
- `lib/rsync/streamsource.go` (new): `ParseStreamSource` (size/timeout parsing
  and range checks) and `SyncStreamSource` — verify the source is a FIFO and
  the destination is a regular file in an existing directory, read exactly
  `size` bytes + EOF gate, stage to a same-directory temp file and atomically
  `rename` on success; any failure leaves the destination byte-for-byte and
  metadata unchanged. `Rsync.Sync` routes `StreamSource.Enabled` through this
  dedicated path.
- `cmd/rsync/main.go`: `buildStreamSource` implements `check_stream_options`
  validation (single local source+destination, platform gate, budget/partial/
  backup/deletion/selection/metadata/timeouts exclusions), new exit codes
  (short/exceeds/non-FIFO → 11 `RERR_FILEIO`, timeout → 30 `RERR_TIMEOUT`).
- Tests: real-FIFO unit tests for success boundaries (0/1/4/32767/32768/32769/
  262144), short, exceeds, absent-writer timeout, idle-after-data timeout,
  and destination-preservation on every failure; CLI validation tests for the
  platform gate and all exclusion branches.
- New doc `docs/stream-source.md` (layering, platform matrix, poll-vs-select
  rationale, semantic alignment, architecture-difference boundaries,
  verification).

Remaining backlog: fileflags/`--preserve-nodump`, sparse files.

## [0.19.0] - 2026-12-15

Sixth backlog closure (done in reverse order): the daemon inetd /
Unix-socket listener — the foundation gap that prevented v0.18's `unix:` ACL
rule from ever firing. Upstream's `daemon_main()` checks whether stdin is
already a connected stream socket and, if so, runs one daemon session over it
instead of listening on TCP. This makes named Unix sockets actually reach the
daemon (inetd / systemd socket activation / testsuite-style launch).

- `lib/syscompat/inetd.go` + platform files (new): `InetdConn()` decides
  whether fd0 is a connected stream socket (`SO_TYPE=SOCK_STREAM` +
  `getpeername`, named/abstract Unix accepted, unnamed socketpair and pipes
  rejected) and wraps it via `net.FileConn` for full-duplex I/O. Unix is fully
  implemented; Windows / plan9 / js / wasip1 are fail-safe stubs that return
  false and fall through to TCP listen. Cross-platform plan in
  `docs/daemon-socket.md`.
- `cmd/rsync/main.go:runDaemon`: probe inetd stdin before listening; on a hit,
  run a single `ServeConn` session and exit (no TCP banner printed, avoiding
  protocol-stream pollution); otherwise keep the original TCP accept loop.
  The inetd session shares `ServeConn` with TCP sessions, so peer identity
  from `DescribePeer` drives PROXY trust and the `unix:` ACL unchanged —
  a named-Unix `hosts allow = unix:` module now returns `@RSYNCD: OK`.
- Tests: `inetd_test.go` covers TCP / named Unix / abstract Unix detection and
  pipe rejection; end-to-end handshakes over a real named Unix socket confirm
  `allow unix:` → OK, `deny unix:` → denied, IP-only allow → denied (no IP
  identity), and inetd TCP + `allow 127.0.0.1` → OK. Session-level errors are
  logged to stderr with a normal exit, matching upstream's inetd behaviour.

Remaining backlog: fileflags/nodump (`298c429`, `a9770f5`), sparse files
(`aee8f3d`), `--stream-source` (`60b2ccf`).

## [0.18.0] - 2026-12-15

Fifth upstream-alignment backlog closure: module `hosts allow` / `hosts deny`
access rules on the rsync daemon (upstream `cc4eed0`, "daemon: match named Unix
sockets in module access rules", plus the `UNIX_ACCESS_*` refinement from
`adfb1e8f`). The daemon previously had no module ACL at all.

- `lib/rsync/access.go` (new): the access-rule engine ported from
  `access.c:allow_access`/`access_match`/`match_hostname`/`match_address`.
  Token forms: literal IP, IPv4/IPv6 CIDR and dotted netmask, rsync-style
  hostname wildcards (case-insensitive, matching C's `strlower` + `iwildmatch`),
  and `unix:` for a directly-accepted named Unix socket. `allow` wins, then
  `deny`, then default-allow. Unresolvable hostname tokens fail closed on
  deny lists (CVE-2026-43617 follow-up) and do not grant access on allow lists.
  Reverse hostnames are forward-confirmed before use (`clientname.c:check_name`).
- `daemon_server.go`: parse global and per-module `hosts allow`, `hosts deny`,
  `reverse lookup`, `forward lookup` with global→module inheritance; run the
  ACL check after module lookup and **before** authentication, with the same
  `@ERROR: access denied to <module> from <host> (<addr>)` reply as upstream.
  PROXY-forwarded clients are matched on the forwarded address with `unix:`
  disabled, matching `start_daemon_session`'s `named_unix = False`.
- daemon config keys are now case-insensitive (matching `params.c`).
- Unit tests cover address/CIDR/netmask (incl. the no-mask exact match), `unix:`
  three-state, hostname wildcards, allow/deny precedence, forward-DNS
  fail-closed, reverse-lookup-off placeholder, and global→module inheritance.
  End-to-end: 7 TCP handshake scenarios against a real gosync daemon all pass,
  including verification that the ACL denial precedes AUTHREQD.

Note: the `unix:` rule is implemented and unit-tested but cannot yet fire in
practice because `--daemon` still listens TCP-only (backlog item 8).

## [0.17.0] - 2026-12-14

Fourth upstream-alignment backlog closure: rsync daemon PROXY protocol
(upstream commit `adfb1e8f`, "daemon: support PROXY protocol on filesystem Unix
sockets"). gosync's daemon had no PROXY support at all, so this milestone adds
the header parser, the trusted-proxy list, and — because peer identity is
platform-specific — a new OS adaptation layer for socket peers.

### Added

- **PROXY protocol v1/v2** (`lib/rsync/proxyproto.go`): parsed before the
  `@RSYNCD` greeting when `proxy protocol = true`. v1 (`PROXY TCP4|TCP6|UNKNOWN`)
  and v2 (binary signature, `PROXY`/`LOCAL` commands, TCPv4/TCPv6 families) are
  both supported. Parsing is bounded exactly like upstream — v1 line ≤107 bytes
  including `\n`, v2 payload ≤92 bytes — and the v2 length field is read as an
  **unsigned** 16-bit value, so a negative-length header cannot slip past the
  bound check (upstream `5da17c57`).
- **`proxy protocol hosts` global parameter**: token syntax of `hosts allow`
  (space/comma separated, `*`, exact address, CIDR, dotted/IPv6 netmask, and the
  upstream `unix:` peer token). Matching lives in `proxyPeerAllowed`, mirroring
  `access.c:allow_proxy_protocol_peer` with `allow_forward_dns = 0`, so hostname
  tokens only ever match the `UNDETERMINED` placeholder as in upstream.
- **OS-layer peer identity** (`lib/syscompat/socketpeer*.go`): new
  `SocketPeer`/`PeerKind` abstraction plus `DescribePeer(conn)`, classifying a
  connection as `inet`, `unix-path`, `unix-abstract`, or `other`. The Unix
  implementation distinguishes a filesystem-named Unix socket (trustable via
  `unix:` / `*`) from an abstract or unnamed one (always refused). Windows and
  other platforms ship fail-closed stubs. Cross-platform plan:
  `docs/proxy-protocol.md`.

### Behaviour notes

- `proxy protocol = true` without `proxy protocol hosts` rejects every
  connection (fail-closed, as upstream); the daemon now prints the same startup
  warning so the operator does not mistake it for a client bug.
- The header read is bounded to 60 s (upstream `DAEMON_HANDSHAKE_TIMEOUT`), so a
  peer can no longer hold a handshake open by connecting and staying silent.
- Unsupported v2 families (e.g. UDP) and `LOCAL` connections are accepted with
  the forwarded address ignored, matching upstream's "keep `ipaddr_buf`" path.
- Known boundary: `gosync --daemon` still listens TCP only, so a
  filesystem-named Unix socket cannot yet reach the daemon even though peer
  classification for it is implemented and unit-tested. Tracked in
  `UPSTREAM_ALIGNMENT.md` §2c item 8 (with module ACLs as item 9).

## [0.16.0] - 2026-12-14

Third upstream-alignment backlog closure: `--file-transfer-budget` (upstream
commit `305e73b`, "generator: add a logical file transfer budget"). Bounds the
sum of the full lengths of regular files admitted for data transfer in a local
copy. gosync's local path had no budget concept and no generator-style
quick-check, so this milestone adds both.

### Added

- **`--file-transfer-budget=SIZE`**: size syntax reuses `parseSizeArg` (same
  suffix rules as `--max-size`, `defSuffix='b'`). Admission counts logical file
  lengths (`entry.Size`), not socket traffic, bytes written or unmatched delta.
  Unchanged files do not count; a file that fits exactly is admitted; a zero
  budget admits empty files. At the first file that does not fit, gosync leaves
  that entry untouched, prints `file transfer budget cannot admit <name>; no
  further files will be scheduled`, stops scheduling all later entries
  (directories/symlinks included) and finishes already-admitted work, then exits
  with **23** (`RERR_PARTIAL`). Local copy only; the option is rejected for
  remote/daemon endpoints and when combined with deletion, backup, partial,
  in-place, basis (`--link-dest`/`--copy-dest`/`--compare-dest`), device or
  hard-link modes.
- **Local quick-check (`entryNeedsTransfer`)**: the budget only counts files that
  actually need transferring — mirroring upstream `generator.c`'s
  `destination_quick_check_ok` (missing/non-regular target, `-u` newer target,
  size/mtime difference within `--modify-window`, or content difference under
  `--checksum`). Previously the gosync local path copied every regular file
  unconditionally, so this check is what makes the budget semantically correct
  (an already-matching file neither counts nor transfers).

### Notes

- `--file-transfer-budget` landed in upstream after rsync 3.4.3, so native 3.4.3
  does not recognise the option (`unknown option`). Behaviour is validated
  against the upstream `rsync.1.md` description and the
  `file-transfer-budget*.py` testsuite scenarios rather than a native
  cross-check.

### Tests

- Unit tests (`budget_test.go`): disabled budget admits everything; exact-fit and
  over-budget refusals; once-refused semantics; zero budget admits empty only;
  negative-size defensive refusal; `ParseTransferBudget` (empty / plain bytes /
  `1KiB`=1024 / `1KB`=1000 / invalid / negative); `IsBudgetRefused` with `%w`
  wrapping.
- End-to-end against the testsuite scenarios: `--file-transfer-budget=4` with an
  already-matching file, a 4-byte exact fit, a 5-byte refusal (destination
  symlink left intact) and a later file (not scheduled) → rc=23, exact fit
  installed, symlink preserved, later file absent; dry-run rc=23 leaving the
  destination untouched; zero budget installs only the empty file; incompatible
  modes and remote endpoints rejected; sufficient / exact-total budgets rc=0 with
  all files present. `go test ./...` and `go build ./...` green.

## [0.15.0] - 2026-12-14

Second upstream-alignment backlog closure: rsyncd **auth users group rules**,
including upstream commit `e72a464` ("auth: match group rules only for exactly
username spelling"). gosync's daemon already had MD5 challenge-response auth,
but only exact single-username matching — no rule engine, no `@group`, no
wildcards, no `:deny`/`:ro`/`:rw`, and no `@group:password` secrets. This
milestone closes that gap.

### Added

- **auth users rule engine** (`authgroup.go`, faithful port of `authenticate.c:auth_server`): `auth users` is now parsed into an ordered rule list (upstream `conf_strtok` semantics — a leading comma splits on commas alone, so a rule name may contain spaces). Each rule is a username pattern or an `@group` pattern (both rsync wildcards), optionally suffixed `:deny` / `:ro` / `:rw`. Rules match in order, first hit wins, mirroring upstream. `@group` resolves the authenticating username through the OS account database (`os/user`: `Lookup` + `GroupIds` + `LookupGroupId`) and matches the group name against the pattern; a matched group looks up `"@" + group` in the secrets file. Wildcard matching is reused from `lib/filter` via a newly exported `filter.WildMatch`.
- **e72a464 security fixes**: a `@group` rule now resolves the client spelling with `Lookup` and, if the canonical account name differs from the supplied spelling (macOS case-folded lookup, shared-UID alias), **refuses the login instead of falling through** to a later permissive rule; a group-enumeration failure for a real account also refuses rather than falling through. An unresolved (non-system) username is treated as having no groups and may still match later rules. This closes the `@group:deny` / `@group:ro` bypass that the old exact-match-plus-fallback model could not express at all.

### Notes

- `:ro` / `:rw` are parsed and carried on the match result, but gosync's daemon does not yet enforce module `read only` in the transfer phase, so the access-level override is not applied (documented boundary). `deny`, group matching, secrets-by-group and the e72a464 refusals are fully enforced.

### Tests

- Unit tests (`authgroup_test.go`): rule tokenisation (whitespace / leading-comma / spaced group names / uppercase opts / unknown opts), username + wildcard matches, `@group` match with lazy-once lookup, and all four e72a464 cases (spelling mismatch hard-reject, group-enum failure hard-reject, unresolved-user falls through, canonical group member still denied).
- End-to-end protocol handshake against a live gosync daemon (8/8): canonical staff user + correct password → OK; case-variant spelling → refused; wrong password → refused; explicit username rule → OK; `liuming:deny` rule → refused; fallback `*:rw` rule → OK; nonexistent user with no fallback → refused. `go test ./...` and `go build ./...` green.

## [0.14.0] - 2026-12-14

First upstream-alignment backlog closure: `--stop-at` / `--stop-after` time-bounded
transfer (upstream commits `70a6dff` and `46c031c`, both within the `df0bb4e..e72a464`
window). This is the first feature ported under the corrected alignment criterion —
"gosync lacks the foundation" is a backlog item to close, not a skip reason.

### Added

- **`--stop-at=y-m-dTh:m` and `--stop-after=MINS`** (alias `--time-limit`): both reduce to an absolute deadline (`options.c:stop_at_utime`). `parseTime` is a faithful port of `options.c:parse_time`, covering the bare-time (`HH:MM`, `T` / `:` prefixes), `yy-mm-dd`, `mm-dd` and full `yyyy-mm-ddThh:mm` forms with today/tomorrow field completion. It carries the `INT_MAX` overflow guard from upstream `70a6dff`, so oversized values such as `20270101000000` or `2147483648-01-01T00:00` are rejected with `invalid --stop-at format` instead of wrapping into a bogus future date. `--stop-after` validates trailing text and overflow per `46c031c` (`2h`, `1.5`, `307445734561825861` all rejected with `invalid --stop-after value`). `--stop-at` in the past is rejected. The two options are mutually exclusive.
- **Deadline enforcement**: on remote paths the protocol read stream is wrapped in a `stopDeadlineReader` that checks `time.Now() >= deadline` on every read (mirroring upstream's `perform_io` read-loop check at `io.c:943`); on the local path each file's `syncFile` checks before starting. A trip prints `stopping at requested limit` and exits with code **30** (`RERR_TIMEOUT`) like upstream. This is a client-side-only option — upstream does not forward stop-at/stop-after through `server_options`, and gosync follows suit.

### Known limitations

- On the local→local path the deadline is checked at file boundaries, not mid-file (local copies use a single `io.Copy`); remote paths check on every protocol read, so a mid-transfer deadline is honoured there. This matches gosync's existing local-path simplifications.
- Like `--timeout`, gosync emits no keep-alive frames; a deadline is a wall-clock limit regardless of activity, matching upstream's absolute `stop_at_utime`.

### Tests

- Unit tests (`stoptime_test.go`): all `--stop-at` forms, the four `70a6dff` overflow/malformed values, three `46c031c` `--stop-after` invalid values, mutual exclusion, past-time rejection, deadline reach semantics, and a `stopDeadlineReader` integration test proving the read stream returns `ErrStopLimit` at the deadline and that `IsStopLimit` unwraps `%w` chains (so the rc=30 mapping in `main.go` survives propagation).
- Cross-checked against native rsync 3.4.3: future `--stop-at` / `--stop-after=60` transfer normally with identical trees and rc=0; past time, overflow and invalid values are rejected by gosync with rc=1 (native 3.4.3 predates the two fixes and still accepts them, so the rejection behaviour is validated against the upstream semantics, not against 3.4.3). All three date formats (`yyyy-mm-ddThh:mm`, `yy-mm-ddThh:mm`, `mm-ddThh:mm`) and the `T23:59` form match native rc=0. `go test ./...` and `go build ./...` green.

## [0.13.0] - 2026-12-13

Residual-gap cleanup for `-X` / `-A`. This milestone closes the last entries on
the roadmap: abbreviated xattr secondary requests for non-transfer entries, and
the daemon-mode argument chain that made `-X`/`-A` a no-op on `rsync://` in both
directions.

### Added

- **Abbreviated xattr secondary requests for non-transfer entries** (directories / symlinks / devices): `sendNonTransferRequest` — the generator request path for every entry that carries no file data — now mirrors the transfer path. When `-X` is on and an entry holds an abbreviated value (a value longer than 32 bytes is sent as a 16-byte MD5 digest), the generator sets `ITEM_REPORT_XATTR`, emits the `send_xattr_request` num list right after the iflags, and consumes the sender's full-value response right after the echo iflags (`generator.c:593-598`, `sender.c:197`). Previously this path sent no request, so a directory whose long xattr had no transfer-file twin to fill the shared `xattrCache` slot landed with `skip unresolved abbrev` and lost the attribute silently. Verified against a native rsync 3.4.3 daemon: pure-directory long xattrs (60 and 80 bytes, with no file sharing the cache) and mixed trees (dir + symlink + fifo) now match native byte for byte.
- **`-X` / `-A` over `rsync://`** (both directions): the daemon argument parser learned the `X` and `A` cluster letters (`daemonArgs.preserveXattrs` / `preserveAcls`), the daemon pull sender now calls `SetPreserveXattrs`/`SetPreserveAcls` so its flist carries the trailing xattr/ACL fields, and the daemon push receiver does the same so it can parse them, request full values and land them. The client already sent `-X`/`-A`; the server side was silently ignoring them.

### Fixed

- **Sender read an xattr request for every transferred file**: the sender's "did the generator request xattrs?" test included `ITEM_TRANSFER`, so a plain file transfer (which sets `ITEM_TRANSFER` but not `ITEM_REPORT_XATTR`) made the sender treat the following `sum_head` as an xattr request list. This never surfaced before because the daemon sender never enabled `preserveXattrs`; once it did, every `-X` pull deadlocked with `read sum_head: unexpected EOF`. The condition now matches upstream exactly — `generator.c:596` only writes request bytes when `iflags & ITEM_REPORT_XATTR` (with `fd = -1` upstream writes nothing at all), so `ITEM_REPORT_XATTR` is now the sole trigger on the sender side too.

### Known limitations

- Plain local→local sync does not apply `-X`/`-A`: `RsyncOptions` carries the flags and the protocol paths honour them, but `syncLocal` has no xattr/ACL landing step. Remote (SSH and `rsync://`) transfers are unaffected.
- On macOS the wire-name mapping is lossy for attributes the user set *with* a `user.` prefix: `XattrNameForWire` leaves the prefix alone while `XattrNameFromWire` strips it, so `user.foo` comes back as `foo`. The data is preserved; only the name differs. This is the v0.8 namespace design (macOS `com.apple.*` ↔ Linux `user.com.apple.*` round-trip), not a regression here.
- Symlink xattrs are skipped on landing (documented since v0.8; macOS symlink xattr support is limited and `Setxattr` follows links).

### Tests

- `TestParseDaemonArgsXattrsAcls` (separate flags, the real cluster form `-logDtpXAe.iLsfxCIvu`, none, `-X` only) and `TestAbbrevXattrNums` (only `Digest != nil` entries are requested) lock the two invariants that broke.
- Cross-checked against rsync 3.4.3 — **25/25**: gosync pull from a native daemon (pure-dir 60 B / 80 B, shared-cache, mixed dir+symlink+fifo), gosync pull from a gosync daemon, gosync push to a gosync daemon with a native push as the control, and `-X -A` combined. `go test ./...` green; v0.11 link-policy (28/28) and v0.12 selection/timing (26/5/18/40/20) regressions stay green.

## [0.12.0] - 2026-12-11

Transfer selection & timing. Every item below is cross-checked against a local
rsync 3.4.3, both on plain paths and over `rsync://`.

### Added

- **`--files-from` / `--from0`**: transfer only the listed paths. `--from0` reads a NUL-separated stream, otherwise the file is scanned line by line; blank lines and `#`/`;` comments are skipped, any path containing a `..` segment is rejected (`f_name_cmp`-grade refusal), and every implied parent directory is added to the allow-list so `sub/n.txt` works without listing `sub`. Filtering is applied to the sender collector and to the local directory walker. Verified locally and over rsync:// — **18/18** (comment/blank handling, implied parents, non-listed files excluded).
- **`--max-size` / `--min-size`**: a faithful port of `options.c:parse_size_arg` — decimal sizes, unit suffixes `b/k/m/g/t/p`, `KB`=1000 vs `KiB`=1024, a doubled `b` after a unit selects the 1000-based ladder, and the trailing `+1`/`-1` byte adjustment (`1K-1` = 1023). Comparison semantics match `generator.c:1707/1715`: `max` skips `size > max`, `min` skips `size < min`, boundaries are allowed, and only regular files are affected. Filtering happens in the **generator** — which for a push lives on the receiver side, so both the sender collector *and* the receiving generator apply it. Verified against rsync 3.4.3 — **26/26** (local max / min / range + daemon push).
- **`--modify-window` / `-@`**: mtime tolerance as a port of `util1.c:same_time` — negative means "require equality", `0` means whole seconds, positive means `|f1-f2| <= window`. Applied to the directory and device quick-checks, to the local file quick-check, and to `--link-dest` basis matching. Forwarded as `-@N` for negative values and `--modify-window=N` otherwise (`options.c:2872`). Verified against a native daemon with one target inside and one outside the window — **5/5** (only the out-of-window file re-transferred; resulting mtimes identical to native).
- **`--delete-before` / `--delete-during` / `--delete-delay` / `--delete-after`, `--delay-updates`**: the delete-timing family as `options.c:2209/2835-2843` defines it — specifying more than one timing is an error, any timing implies `--delete`, and when a timing is present only the timing flag is forwarded (never a bare `--delete`). `--delay-updates` is forwarded as its own option. The local path gained a real delete pass (`localDeleteExtraneous`, depth-descending so children go first) wired to before/after ordering, and the receiver runs its delete pass before the transfer unless the timing is `after`, in which case it runs after `progress.Finish()` and before the closing `NDX_DONE` sequence so the del-stats stay correct. Verified locally and over rsync:// — **40/40** across all four timings.
- **`--timeout`**: I/O idle timeout on the transfer connection. The deadline is re-anchored to the timestamp of the last successful I/O in *either* direction before every read and write, which reproduces `io.c:check_timeout`'s `chk = MAX(last_io_out, last_io_in)` rule: as long as one direction is moving, the session is alive. Applied to daemon sockets via `SetReadDeadline`/`SetWriteDeadline`; SSH channels cannot carry deadlines, so they get an activity watchdog that closes the connection when the window elapses and translates the resulting error. The daemon server applies the client's `--timeout` to its own socket as well, and the value is forwarded as a server option (`options.c:2792`). A trip exits with code **30** (`RERR_TIMEOUT`) with the upstream wording `io timeout after N seconds -- exiting`. Verified against a fake daemon that completes the handshake and then goes silent: gosync abandons at 2.0 s and native at 3.0 s, both rc=30, while neither exits without the flag — **20/20**.

### Fixed

- **`SizeFilter`'s zero value silently meant "only zero-length files"** (self-inflicted in this milestone): `{Max:0, Min:0}` is a *valid* filter — it is not the same as "unset" — so any construction site that forgot to initialise it dropped every non-empty file. The daemon argument parser was one such site: a push that carried no `--max-size`/`--min-size` had its entire payload filtered out. `NoSizeFilter()` now marks the unset state explicitly, is used by `BuildSizeFilter`, `NewSender`, `NewReceiver`, `parseDaemonServerArgs` and `NewRsync` (which normalises a zero-valued `RsyncOptions.SizeFilter` for library callers), and `TestNoSizeFilter` / `TestSenderDefaultSizeFilter` / `TestParseDaemonArgsSizeFilterUnset` lock the invariant down.
- **A daemon push ignored `--max-size` / `--min-size` entirely**: in a push the *receiver* is the generator, and the gosync daemon receiver applied no size filter, so oversized files were transferred even though the client had forwarded `--max-size=N`. `Receiver.SetSizeFilter` now skips out-of-range regular files before any NDX is sent — matching `generator.c`'s `goto cleanup`, which emits nothing on the wire — and is wired into both the daemon push path and the client pull path.

### Known limitations

- `--delay-updates` is forwarded and accepted, but the local and Go↔Go paths do not stage files into a temporary directory and rename them at the end; the final tree is identical, only intermediate visibility differs.
- gosync does not emit keep-alive frames while a peer is busy elsewhere, so a legitimate long pause (huge file list, slow disk) can trip `--timeout` where C rsync would have kept the session alive.

### Tests

- `TestParseSizeArg` (17 forms incl. `1K-1`, `1KB`, `1KiB`, `1.5K`), `TestSizeFilterAllows`, `TestNoSizeFilter`, `TestSenderDefaultSizeFilter`, `TestParseDaemonArgsSizeFilterUnset`; `TestSameTime` (8 cases), `TestTryBasisModifyWindow`; `TestCleanFilesFromName`, `TestReadFilesFrom`, `TestReadFilesFrom0`, `TestFilesFromFilter`; `TestIdleConnReadTimeout`, `TestIdleConnWriteTimeout`, `TestIdleConnActivityKeepsAlive`, `TestIdleConnDisabled`, `TestSSHIdleGuardFires`, `TestSSHIdleGuardStops`, `TestIsIOTimeoutStringFallback`, `TestDaemonServerArgsTimeout`, `TestParseDaemonArgsTimeout`.
- `go test ./...` green; local + rsync:// cross-checks against rsync 3.4.3: size filter 26/26, modify-window 5/5, files-from 18/18, delete timing 40/40, timeout 20/20.

## [0.11.0] - 2026-12-11

### Added

- **`-L` / `--copy-links` (link-policy family, part 1)**: symlinks are dereferenced into their referent (regular file *or* directory). The sender-side collector was rewritten as a custom recursive walker (`collectFilesToSendPolicy` + `derefForPolicy`) because `filepath.Walk` never descends into symlinked directories; cycle protection tracks the *ancestor chain* `(dev,ino)` (not a global visited set, so the same real dir may legitimately appear under several link names, matching rsync). Broken links stay symlinks. `L` is forwarded as a server option in both SSH and daemon sessions (push receiver / pull sender).
- **`-k` / `--copy-dirlinks`**: only symlinks whose referent is a directory are dereferenced; file links stay links. Sender-side, forwarded as `k` to the remote sender on pull.
- **`-K` / `--keep-dirlinks`**: receiver-side. When the destination already holds a symlink-to-directory and the source entry is a directory, the link is kept and the contents are written through it instead of replacing it with a real directory. Without `-K` the link is replaced (upstream behaviour). Forwarded as `K` to the remote receiver on push.
- **`--safe-links`**: receiver-side filter — a symlink whose target escapes the transfer tree is ignored (`unsafeSymlink`, a faithful port of `util1.c:unsafe_symlink`, incl. the "no `/../` except leading" and trailing `/..` rules). Applied on both the push receiver and the local pull receiver; forwarded as the long option in both directions.
- **`--copy-unsafe-links`**: sender-side — escaping symlinks are dereferenced to their referent instead of being sent as links. Forwarded as the long option in both directions.

  Verified end-to-end against a local rsync 3.4.3 daemon in **both directions** (28/28 assertions): `-L`/`-k`/`-K`/`--safe-links`/`--copy-unsafe-links`, push and pull; `--safe-links` push is additionally compared item-by-item with native rsync (daemon munges link targets, so native also drops them all — gosync matches exactly).

- **`--link-dest` / `--copy-dest` / `--compare-dest` (dest-basis family)**: incremental-backup basis directories. A `DestBasis` entry (`Kind` + `Dir`) is resolved relative to the destination root (absolute dirs used as-is); `TryBasis` walks the entries in order and quick-checks each basis file (size + mtime; content compare when `--checksum` and a local source is available), applying the first hit:
  - `--link-dest` → hardlink the basis file into the destination (`nlink>=2`, no bytes transferred),
  - `--copy-dest` → copy its contents and backfill mtime so a later quick-check matches (not a hardlink),
  - `--compare-dest` → treat as "no transfer needed" and leave the destination absent (sparse-backup semantics).

  Wired through CLI (`StringArrayVar`, repeatable) → `RsyncOptions.DestBasis` → local `syncDirectory`, SSH push (`destBasisArgs`) and daemon push (`daemonServerArgs`, NUL-separated `--link-dest=…`); daemon-server arg parsing and the receiver generator/pull loops call `TryBasis` before transferring. Multiple bases are tried in order. Verified locally against rsync 3.4.3 (**28/28**, incl. sub-directory hardlinks, mtime backfill, compare leaving gaps, quick-check mismatches) and via daemon push against a native C daemon (**17/17**, incl. a real `/basL` basis where both native and gosync hardlink to the same inode and skip unchanged files).

### Fixed

- **`-l` was not forwarded to a daemon peer** (`daemon.go` / `coordinator.go`): the daemon argument builder expands `-a` into individual short flags but never emitted `l`, and the push path never populated `protocol.preserveLinks` at all. A daemon push or pull that carried symlinks therefore sent a file list without `symlink_name` while the other side parsed it as if present — the entry stream desynchronised and the transfer either silently skipped most files or hung reading the list. Both directions now emit `-l` whenever links are preserved (and never when `-L` already dereferenced everything). Found while validating `-k` (push) and `pull -k`.
- **Remote errors were silently dropped** (`multiplex.go`): `MSG_ERROR` / `MSG_ERROR_XFER` / `MSG_WARNING` frames from the peer were only `debugf`'d and discarded, so a push where the server could not write (permission denied, `mkstemp` failure) reported `rc=0` with "Files copied: N" while nothing landed. Errors are now accumulated, echoed to stderr (C `rwrite(FERROR,...)` semantics), and turned into a non-zero exit at transfer completion. Also corrected the `MSG_*` constants to the real `enum msgcode` values from `rsync.h` (they were previously unused in logic). Verified: a forced permission-failure push now prints the real errors and exits 1; normal transfers unaffected.
- **`MSG_WARNING` was miscounted as a fatal remote error** (`multiplex.go`): C rsync sets `got_xfer_error` (→ exit 23) only on `rwrite(FERROR_XFER)`; `FWARNING` is written to stderr but does not affect the exit code. gosync had folded warnings into `HasServerError()`, so a harmless daemon warning such as `--link-dest arg does not exist` made it exit 1 while native rsync exits 0. Warnings are still echoed to stderr but no longer counted as failures; only `MSG_ERROR` / `MSG_ERROR_XFER` are. Found while cross-checking `--link-dest` over rsync://.
- **Local recursive sync flattened subdirectories** (`flist.ScanDirectory`): `AddEntry` used `filepath.Base(path)` as the entry name, so `sub/nested.txt` became `nested.txt` and `syncDirectory` re-joined it against the source root → `stat` failure plus a spurious `dst/<root-name>/` directory (the walk root itself was emitted as an entry). Relative-to-root names are now computed with `filepath.Rel` and the walk root is skipped, matching native rsync's file list. Found while validating `--link-dest` on local paths with a sub-directory.

### Tests

- `TestMultiplexedReaderCollectsServerErrors` / `TestMultiplexedReaderNoServerErrorsOnInfoOnly` (mplex error accumulation), `TestCollectFilesCopyLinksDereference` (dereference + broken-link retention).
- `TestUnsafeSymlink` (absolute / `/../` / trailing `/..` / depth-margin cases), `TestCollectCopyLinksDir` (`-L` recurses into a linked dir), `TestCollectCopyDirLinks` (`-k` derefs only dirlinks), `TestCollectCopyUnsafeLinks` (only escaping links deref'd), `TestCollectDirlinkCycle` (ancestor-cycle guard terminates), `TestReceiverSymlinkAllowed` (`--safe-links` decision), `TestLinkPolicyFlags` (CLI binding).
- `TestTryBasisLink` / `TestTryBasisCopy` / `TestTryBasisCompare` / `TestTryBasisQuickCheckMismatch` / `TestTryBasisChecksum` (dest-basis actions + quick-check), `TestMultiplexedReaderWarningIsNotServerError` (FWARNING non-fatal regression).
- `go test ./...` green; SSH e2e 112/112; local dest-family cross-check 28/28; daemon-push dest-family cross-check 17/17.

## [0.10.0] - 2026-12-10

Beyond-SSH: rsync daemon client and server, with full local cross-verification against native rsync 3.4.3.

### Added

- **Daemon client mode**: `rsync://[user@]host[:port]/module[/path]` and `host::module[/path]` targets now connect via TCP and perform the `@RSYNCD` greeting. The greeting carries the subprotocol version and digest list (`@RSYNCD: 32.0 md5 md4`) — native 3.x servers reject a bare version with "omitted the subprotocol value" (`clientserver.c:exchange_protocols`). MD5 challenge-response auth (`--password-file`) uses `RawStdEncoding`, matching upstream `base64_encode(..., pad=0)`; `StdEncoding` padding caused "password mismatch". Push and pull, incremental delta and auth are all verified against rsync 3.4.3.
- **Daemon server mode** (`gosync --daemon --config=<file>`): gosync now serves as an `rsyncd` endpoint. `ParseDaemonConfig` reads global `port` plus `[module]` sections with `path`, `read only` and `auth users`/`secrets file`. The session performs the daemon greeting, args parse (including merged short-option clusters such as `-vlogDtpre.iLsfxCIvu`), bare-stream `setup_protocol` (compat_flags varint → negotiated strings → checksum seed) then switches to multiplexed transfer. Server-side sender and receiver follow native `do_server_sender`/`do_server_recv`: phase-aware NDX_DONE echo, a real stats frame (5× varlong30), and goodbye via EOF-based half-close. `MultiplexedReader` now handles `MSG_ERROR_EXIT` (type 86) with an empty reply, matching `io.c:1666`.
- **IPv6 endpoints**: daemon URLs accept `[::1]:port/module` and `[::1]::module`; a dedicated `daemonDoubleColon` skips the IPv6 literal when locating the `::` separator. SSH host parsing (`NewSSHConfig`, `ParseHostString`, `ParseRemotePath`) handles `[IPv6]:port`. The daemon endpoint listens dual-stack.

### Fixed

- `remote.go` daemon push/pull direction branches were reversed (push took the download path).
- Server-side `MultiplexedReader` was double-wrapped in the receiver path, demuxing an already-demuxed payload and desynchronizing the file list after the first entry.

### Tests

- New `TestParseDaemonTargetIPv6` (rsync URL + `::` forms with/without user/port) and IPv6 cases in `lib/remote` (`NewSSHConfig`, `ParseHostString`, `ParseRemotePath`).
- Local cross-verification matrix against rsync 3.4.3: C client ↔ Go daemon and Go client ↔ C daemon, each covering push, pull, auth and incremental delta — all `rc=0` with byte-identical content.
- `go test ./...` green; SSH e2e unchanged at 112/112.

## [0.9.1] - 2026-12-06

Follow-up to v0.9.0: single-file push, a pre-existing gap surfaced by the new `--bwlimit` e2e scenarios, where a single-file source produced an empty file list (`Files scanned: 0`, nothing transferred).

### Fixed

- **Single-file push**: `CollectFilesToSend` (and the coordinator-side collector) treated the `filepath.Walk` callback for the source itself — `relPath == "."` — as the top-level directory and skipped it. A single-file source now yields one entry named `filepath.Base(src)`; directory sources are unchanged. Both regular files and symlink sources (kept via `Lstat`, not followed) are supported; unit tests cover all three shapes plus the coordinator collector.
- **Single-file push to an explicit destination filename** (e.g. `rsync src.txt host:/dir/newname.txt`): `SendFileList` no longer emits the synthetic `.` top-dir entry for a single-file source — upstream `main.c:768` requires `file_total == 1` when the destination is not a directory, so the extra entry made the remote fail with "destination must be a directory when copying more than 1 file". The NDX loop normalizes indexes by the top-dir entry count (`omitTopDir`), preserving the `.`-entry guard for directory sources. Behavior verified against real rsync 3.2.7 (single file → explicit name, rc=0).

### Tests

- e2e grows from 95 to 112 assertions: SF-1 (single file → dir, `Files scanned=1` + content), SF-2 (single file → explicit filename, file overwritten), SF-3 (single file with `--bwlimit`, the scenario that originally surfaced the gap), SF-4 (single file `--inplace` → explicit name, inode preserved), SF-5 (single-file symlink → dir: remote lands a symlink with the exact target, destination target file untouched — verified against real rsync), SF-6 (single-file symlink → explicit filename).

## [0.9.0] - 2026-12-06

Large-scale performance: bandwidth limiting, in-place updates and resumable append. Incremental recursion (inc_recurse) was evaluated and is deliberately kept out (protocol boundary, see below). Also fixes the CLI version string, which had been stale since v0.8.

### Added

- **Bandwidth limiting (`--bwlimit`)**: a cumulative-average output throttle ported from `io.c:sleep_for_bwlimit` — write bursts are allowed but a sleeping "debt" is accrued so the long-term rate stays at or below the configured bytes/second. Large buffers are split into paced chunks mirroring `options.c:bwlimit_writemax` (rate/8, min 512 bytes). The value is forwarded to the remote `rsync --server` command as a server option (`options.c:2798`), so pull (remote sender) is throttled on the remote side while push is throttled locally; the limiter sits inside the wire `countingWriter`, keeping `--stats` byte counts intact and the `Flush` chain (interface-based) transparent. Default unit is KB/s with K/M/G/T suffixes, matching `parse_size_arg(..., 'K', ...)`. Verified by e2e: a 1 MB push at `--bwlimit=128` takes the expected 8 s (asserted >= 5 s) with byte-identical content.
- **In-place updates (`--inplace`)**: the pull receiver writes the destination file directly instead of tmp+rename, preserving the inode across incremental updates (e2e-verified via inode identity). Push forwards the option so the remote C receiver updates in place.
- **Resumable append (`--append` / `--append-verify`)**, both directions:
  - pull (gosync = generator + receiver): a destination file that is shorter than the source gets a bare sum_head describing the existing prefix, with **no block-sum body** (`generator.c:786`); the remote sender derives the basis length from the head (`sender.c:89`) and sends only the trailing bytes as literal data (`match.c:match_sums` append branch). Landing writes the destination file directly (append implies inplace).
  - push (gosync = sender): `ReadBlockMetadata` skips the block-sum body in append mode and derives `flength`; `SendTokens` emits the tail literal plus the file sum over the whole source.
  - `--append-verify` validates existing bytes against the token-stream file sum (`receiver.c:352` semantics) and falls back to a full re-transfer of the same file on mismatch — the gosync pull loop simply re-issues the NDX request in non-append mode (upstream does it via phase 2; the wire effect is identical).
  - **Phase-2 handling on push**: upstream append/inplace is a two-phase protocol — the generator re-sends transfer requests for phase-1-transferred files with append disabled (`sender.c:318-330`, `append_mode = -append_mode`), expecting a regular delta. gosync's sender now switches to normal delta semantics from the second phase; before this, phase-2 sum_heads with a body were parsed as append heads, desynchronized the NDX stream (`ndx 9 out of range`) and aborted the transfer.
  - Files already at least as long as the source are skipped without an NDX, matching `generator.c:1845` (e2e-verified via unchanged mtime).
  - CLI conflicts mirror `options.c:2399-2440`: append implies inplace, append/append-verify reject `--whole-file`, inplace/append reject `--partial-dir`.
- e2e suite grows from 71 to 95 assertions: BW-1..3 (bwlimit accepted both ways + throttle effectiveness), IP-1 (inplace inode preservation + content), AP-1..5 (append tail-only transfer with exact literal-byte accounting, push append, append-verify round trip, verify-failure fallback to full transfer, skip semantics).

### Fixed

- **`cli.Parser` never called `cobra.Command.SetArgs`**: cobra was silently parsing `os.Args[1:]` instead of the argv handed to `NewParser`. Interactive CLI runs worked only by coincidence (os.Args *is* the CLI argv); library and test callers got the wrong argument source outright.
- `cmd/rsync` reported `version 0.7.0` — stale since v0.8; now reports the real release.

### Evaluation: inc_recurse kept out (protocol boundary)

Incremental recursion was evaluated against the 3.5.0dev reference tree and deliberately **not** implemented in this release. Enabling it requires the sender to interleave extra file-list chunks into the socket *between* every `read_ndx_and_attrs` call (`sender.c:229-238`, `io.c:754-775` `extra_flist_sending_enabled`), which upstream implements on its select-driven multi-IO loop; gosync's single-threaded sequential write model has no such interleaving point, and the generator side additionally needs `NDX_FLIST_OFFSET`-based chunk requesting plus `maybe_flush_socket` lookahead flow control. Porting this safely means reworking the core I/O layer that every one of the 95 e2e assertions depends on — disproportionate risk for this release, so the batch file-list mode remains the documented boundary (and gosync continues to interoperate with real rsync servers, which fall back to batch mode whenever the client does not advertise `CF_INC_RECURSE`).

## [0.8.1] - 2026-12-06

Closes the two metadata gaps that v0.8.0 left open: abbreviated xattr values now round-trip in both directions, and macOS deny ACEs are documented as an upstream protocol boundary.

### Added

- **Full abbreviated-xattr round trip (`-X`, both directions)**: values longer than `MAX_FULL_DATUM` (32) are no longer skipped. The sender emits a bare-MD5 digest (16 bytes) in the file list; the generator requests the complete value with `send_xattr_request`, and the sender replies with `varint(num delta) + varint(len) + data ... + varint(0)`. The receiver applies the complete value at landing time. Push and pull both work against a real rsync 3.2.7, including delta transfers.
- `lib/rsync/xattr_test.go` covering the request-response wire format and the bare-MD5 digest invariant.

### Fixed

- **xattr response was written after `sum_head`**: upstream's `write_ndx_and_attrs` writes the abbreviated-value response *before* `read_sum_head`, but gosync appended the terminating byte after the 16-byte sum header. This only worked in whole-file mode, where `sum_head` is all zeros (the receiver consumed the first zero as the "empty request" terminator and the trailing zero restored the header). With a delta transfer (`count != 0`) the first sum byte was misread as an xattr number and the stream desynchronized. The response is now written in the correct position, verified with a 580 KB delta push and pull carrying a 40-byte xattr.
- Abbreviated values that never get a complete value (directory/symlink/device entries, which gosync's simplified generator does not request) are no longer written to disk as their 16-byte digest — they are skipped at landing instead.

### Documentation

- macOS ACL deny ACEs are recorded as a **protocol boundary, not a defect**: upstream rsync 3.2.7 encodes macOS named ACEs as a 25-bit access value (bit0 = allow/deny), but a POSIX receiver's `recv_acl_access` rejects `access & ~7`. Verified against real rsync 3.2.7: `rsync -a -A` from macOS to Linux with a deny ACE aborts with `recv_acl_access: value out of range: 2000` (code 12). gosync keeps dropping deny ACEs so the transfer still completes.

### Compatibility

- `test/e2e_ssh.sh` still passes 71/71 assertions; X-3 (pull) and X-4 (push) now assert the complete 40-byte value lands instead of asserting the skip warning.

## [0.8.0] - 2026-12-05

Metadata completeness: devices and special files (`-D`), extended attributes (`-X`) and ACLs (`-A`).

### Added

- **Device and special file support (`-D` = `--devices --specials`)**: `flist.c` wire encoding (major via `write_varint30` guarded by `XMIT_SAME_RDEV_MAJOR`, minor always as `write_varint`; on proto>=31 FIFOs and sockets carry no rdev at all), `st_size` forced to 0 for node entries, and generator-side materialization (`mknod` for char/block devices, `mkfifo` for FIFOs, `mknod(S_IFSOCK)` for sockets) including `quick_check_ok` type/mtime skip logic and non-root degradation to a warning instead of aborting.
- **Extended attribute support (`-X`)**: full `xattrs.c` entry format — index-based list deduplication (`varint(ndx+1)`), per-entry `varint(name_len) + varint(datum_len) + name\0 + datum`, `system.*` filtered on Linux, applied after the file transfer in both directions.
- **ACL support (`-A`)**: `acls.c` wire format — access ACL for every non-symlink entry (placed between the checksum and the xattr field), default ACL for directories, `rsync_acl_strip_perms` NO_ENTRY stripping of mode-derivable object bits, and ACL list deduplication. Linux uses the `system.posix_acl_access` / `system.posix_acl_default` xattr binary layout (a pure-Go implementation, so the Linux build stays `CGO_ENABLED=0`); macOS maps to and from extended ACLs through cgo (`acl_get_file` / `acl_create_entry` + `mbr_uid_to_uuid`, allow ACEs only).
- `lib/syscompat` gains `node_unix.go` (`StatRdev` / `Mknod` / `Mkfifo`), `xattr_unix.go`, `acl_linux.go`, `acl_darwin.go` and no-op stubs for unsupported platforms, keeping every platform difference behind the adapter layer.
- `-D`, `-X` and `-A` CLI options; `-a` continues to expand to `-rlptgoD`.

### Fixed

- **Push NDX stream desynchronized with `-X`** (`protocol incompatibility (code 2)`, `Invalid remainder length 218103808`): when the generator itemizes a file with `ITEM_REPORT_XATTR` it also writes an xattr request payload (a varint index list terminated by a zero byte) on the same channel. The push loop now consumes that request and forwards an empty request to the receiver, matching `sender.c:280` / `receiver.c:607`.
- **`-A` push aborted with `recv_acl_access: value out of range: ffffffff`**: the named-entry user flag is `XFLAG_NAME_IS_USER = 0x0002` (low 2 bits of the access varint, `acls.c:53`); it was encoded as `1<<31`, which sign-extended into `0xffffffff` and tripped the receiver's range check.
- **`-X` pull aborted on any file with an xattr value longer than 32 bytes** (`invalid xattr name (missing trailing NUL)`): upstream's abbreviated form writes only the `xattr_sum_len` digest bytes (`write_buf(f, rxa->datum + 1, xattr_sum_len)`), while `dget_len` (`1 + xattr_sum_len`) is merely the receiver's buffer size. We consumed one byte too many, so every following file-list entry was parsed from the wrong offset. Also pinned the digest length to the constant 16: upstream uses `parse_csum_name(NULL, 0)`, which is `implied_checksum_md5` for proto>=30 regardless of the negotiated transfer checksum, so using the negotiated length (8 for xxh64/xxh3) would have mis-read that path too. Such values are now skipped with a warning and the rest of the list stays aligned.
- **`-A` push turned `user:<id>` entries into `group:<id>`**: `unpack_smb_acl` sorts named entries with `id_access_sorter` (users first, then by id) and the receiver's `SMB_ACL_NEED_SORT` path splits the list by breaking at the first group entry. Sender-side entries are now sorted the same way; before the fix a macOS ACL whose ACE order was group-first landed as a group entry (verified: `user:501:rw-` is now correct).
- **xattr names were translated on the wrong platform**: the `user.` namespace mapping is a macOS-only concern (Linux names already carry their namespace). It used to also strip `user.` on Linux receivers, which made `setxattr` fail with `EOPNOTSUPP`; the mapping now lives in `xattr_ns_darwin.go` / `xattr_ns_other.go`.
- **macOS ACL reads reported `GroupObj: -1`** instead of `NO_ENTRY` (0x80), so `strip_perms` never cleared the group/mask bits and the transmitted flags were wrong; macOS now returns NO_ENTRY for all four object slots, since object permissions are expressed by the file mode there.
- `-X`/`-A` landing failures are now reported as `rsync warning:` lines (first 20, then a suppressed-count summary) instead of debug-only output; xattr values longer than 32 bytes are skipped with an explicit warning instead of silently disappearing.

### Compatibility

- `test/e2e_ssh.sh` grows from 47 to 71 assertions: `-D` FIFO push/pull, `-X` xattr push/pull (namespace-checked local landing, plus >32-byte abbreviated values in both directions asserting stream alignment and the skip warning), and `-A` both ways (remote `acl_to_text` inspection after a push, local extended-ACL landing after a pull).
- The e2e harness now multiplexes its SSH connections (`ControlMaster`/`ControlPersist`) and retries connection-level drops. A busy test host whose sshd `MaxStartups` budget is consumed by unrelated clients used to fail random assertions with `Connection closed by <host> port <port>`, which looked like a gosync regression.

## [0.7.0] - 2026-12-04

Filter rule engine (full exclude.c syntax) and hard link preservation.

### Added

- **Full filter rule engine** (`lib/filter`): a faithful port of upstream `exclude.c`. Rule prefixes `-`/`+` (both sides), `H`/`S` (sender-side only), `P`/`R` (receiver-side only), `!` (clear list) and long names (`exclude`/`include`/`hide`/`show`/`protect`/`risk`/`clear`), modifiers `/` (absolute anchor), `!` (negate), `r`/`s` (side), `p` (perishable), `C` (CVS default list). Matching semantics port `rule_matches`/`trailing_N_elements`: basename-only rules for slash-free patterns, trailing-element matching, `**`-suffix scanning, anchoring, directory-only rules, first-match-wins. `wildmatch.go` ports `dowild` (`*` does not cross `/`, `**` does, `?` never matches `/`, `[...]` classes with POSIX classes, `\` escapes, ABORT_TO_STARSTAR propagation).
- `--exclude`, `--include`, `--exclude-from`, `--include-from`, `--filter` (`-f`), `--cvs-exclude` (`-C`) and `--delete-excluded` CLI options. Mixed filter flags preserve their command-line order (a pflag-arity-preserving pre-scan of the raw arguments, supporting `--name=value`, `--name value`, `-fvalue`, bundled short booleans and `--`).
- Rules travel over the socket, not argv (matching upstream `send_rules`/`recv_filter_list`): push sends them before the file list when `--delete` is active, pull always sends them (the C sender unconditionally consumes the terminator). Elision follows upstream (`H`/`S`/`P`/`R` side rules and `--delete-excluded` interactions).
- **Hard link preservation (`-H`)**: push groups files by `dev:ino` after sorting and encodes proto>=30 `XMIT_HLINKED`/`XMIT_HLINK_FIRST` entries (followers are abbreviated to `varint(group-leader ndx)`); pull parses the abbreviated entries (attributes copied from the leader) and materializes `os.Link` after the main loop. The remote receiver then links the whole group, exactly like upstream. Incremental updates re-link the whole group to the leader's new inode (verified to match real rsync 3.2.7).

### Fixed

- The `.` top-dir entry is now sent with `HlinkLeaderNdx = -1`; its zero value was previously misread as a hard-link follower reference, aborting the remote flist receive with `hard-link reference out of range: 0 (0)`.
- The push NDX loop now consumes the optional `ITEM_BASIS_TYPE_FOLLOWS` (1-byte `fnamecmp_type`) and `ITEM_XNAME_FOLLOWS` (vstring) payloads after `iflags` (matching `sender.c:read_ndx_and_attrs`). Hard-link itemize always carries `ITEM_LOCAL_CHANGE|ITEM_XNAME_FOLLOWS`, so without consumption the NDX stream desynchronized (`ndx 8 out of range`).
- The pull echo/response readers also consume `fnamecmp_type` and the xname vstring (`sender.c:write_ndx_and_attrs` forwards them on non-transfer echoes).

### Compatibility

- `test/e2e_ssh.sh` grows from 34 to 47 assertions: filter rules (push/pull `--exclude`, ordered `--filter` combinations, `--delete --exclude` protection, `--delete-excluded`) and hard links (`-H` push grouping + incremental re-grouping, `-H` pull local linking + incremental re-linking) are asserted against a real rsync 3.2.7 server, including remote/local inode identity checks.

## [0.6.0] - 2026-12-03

Algorithm negotiation: zstd/lz4 compression and xxhash checksums, aligned with rsync 3.2+.

### Added

- **Negotiated strings handshake** (rsync 3.2+, `client_info` 'v'): the client and server exchange their supported checksum and compression name lists and pick the first client name the server also supports. The exchange happens after `compat_flags` and before `checksum_seed`, matching `compat.c:negotiate_the_strings`.
- **xxhash checksums**: `xxh64` (alias `xxhash`), `xxh3`, and `xxh128` for both block strong sums and file sums, via `cespare/xxhash` and `zeebo/xxh3`. Seed semantics and wire lengths (8 bytes for xxh64/xxh3, 16 for md5/xxh128) follow `checksum.c:csum_len_for_type` / `get_checksum2`. md4/sha1 are intentionally not offered.
- **zstd and lz4 compression token streams**: full send/receive support including incremental delta transfer. zstd uses a session-level stream across files (matching `token.c:send_zstd_token`); lz4 compresses each block independently. `--compress-choice=zstd|lz4|zlib` selects explicitly; otherwise the algorithm is negotiated.
- `--checksum-choice=NAME` and `--compress-choice=NAME` CLI options for explicit algorithm selection; both are forwarded to the remote server via argv.

### Fixed

- **Compressed delta transferred short files** with zlib/zstd/lz4: the compressed match-token decoder returned the run length `n` instead of `n+1` tokens, dropping the first match block of every run; combined with a `parseCompressedMatchToken` case that returned 0 for a non-run token, incremental transfers silently lost bytes. Corrected to upstream `recv_compressed_token_num` / `recv_compressed_token_run` semantics.
- **Deflate decoder deadlock** on delta transfers: feeding many fake stored blocks into an unbuffered channel blocked the inflater goroutine; replaced with a blocking byte source where `Feed` is non-blocking. Sync-flush padding is now emitted only after a DEFLATED_DATA block (upstream `r_inflated` state), preventing `flate: corrupt input`.
- **zstd push teardown** emitted a frame trailer after the final END_FLAG, causing a remote generator `code 12` warning; the encoder output is now discarded at close, matching upstream (no `ZSTD_e_end`).
- Explicit `--checksum-choice` no longer left the local checksum algorithm at md5 when negotiation was active, which caused protocol incompatibility against the server.
- **Remote command layout**: `--server` (and `--sender`) now lead the command instead of trailing it, and a space separates `-e.Cv` from the option bundle. Trailing `--server` made rsync 3.2.7 fall back to legacy argument parsing so `-z` never set `do_compression`; the server then omitted the compression negotiate list while the client waited to read it, deadlocking every `-z` transfer. A missing space fused `-e.Cv` and `-rtz` into one `-e` argument, dropping `-r` (broke `--delete`) and `-z`. Both push and pull paths are fixed.

## [0.5.0] - 2026-12-03

Transfer reliability: `--partial`, destination auto-creation, and a pull signature bugfix.

### Added

- `--partial` / `--partial-dir` (pull side; push forwards the options to the remote receiver):
  - without `--partial-dir`, an interrupted transfer keeps the bytes received so far
    under the file's real name — the next run automatically uses it as the delta
    basis (official rsync semantics);
  - with `--partial-dir=DIR` (relative paths resolve against the destination root),
    partials are kept at `DIR/<relative path>`;
  - compression-path interruptions discard partial data (per-token capture is not
    possible on the deflated stream).
- Pull `--delete` now creates the destination directory when it does not exist
  (aligned with rsync), instead of failing with an lstat error.

### Fixed

- **Pull signature generator panic** (`slice bounds out of range`): the block
  checksums were computed with `count` derived from the *remote* file size while
  slicing the *local basis* data, so pulling into a file smaller than the remote
  version crashed the whole transfer. `count`/`remainder` are now derived from
  the basis length, matching `generator.c:generate_and_send_sums(fd, st_size)`.
  The panic also silently zeroed `Matched data` in affected scenarios — the same
  symptom that v0.4.1's delta fix had masked.

### Tests

- e2e: new delta-effectiveness assertions (`PUSH-3b` / `PULL-3b`: `--stats`
  `Matched data > 0`) guard against strong-checksum regressions; 27/27 pass.
- Unit tests for `strongChecksum` partial-return semantics and `--partial`
  retention (real-name, partial-dir, disabled, empty-data cases).

## [0.4.1] - 2026-12-03

`--stats` transfer statistics + **fixed bidirectional delta degrading to full transfer**.

### Added

- `--stats` upstream-style transfer statistics (push/pull): `Number of files` (bucketed by reg/dir/link/special), `Number of created/deleted files`, `Total file size`, `Literal data`, `Matched data`, `File list size`, `Total bytes sent/received`, `speedup`, etc. — output format matches upstream rsync.
- Implementation: `sender` and `receiver` maintain `SyncStats`; wire bytes are counted via `countingWriter`/`countingReader` wrappers (flush assertions switched to interface style to pass through the wrappers); `printStats` switches to the upstream format when `--stats` is set.

### Fixed (critical)

- **Bidirectional delta transfer had always degraded to full literal transfer** (present since v0.1.0): the block strong checksum seed was written in the wrong order relative to the peer — gosync unconditionally prefixed the 4-byte seed (`md5(seed||block)`), while upstream `checksum.c:get_checksum2` uses seed-**last** (`md5(block||seed)`) when `proper_seed_order` (compat flag `CF_CHKSUM_SEED_FIX`) is not requested. Result: weak checksums matched but strong checksums never did, `Matched data` stayed at 0, and every "incremental" transfer actually sent all bytes. File contents were still correct, so content-based e2e assertions never caught it.
- Added a shared package-level `strongChecksum(seed, block, seedFirst)` in `blocksum.go`, used by both the sender (matching the remote receiver's block sums) and the receiver (producing block sums for the remote sender to match), adapting seed order from `compatFlags & CF_CHKSUM_SEED_FIX`; seed=0 omits the seed, matching upstream.
- Also fixed a constant collision: gosync defined `0x20` as `CF_COMPRESS_LEVEL`, colliding with upstream `CF_CHKSUM_SEED_FIX (1<<5)` (there is no such compat flag in the upstream protocol; compression level negotiation goes through negotiated strings). Two permanently-unreachable branches were cleaned up accordingly.
- Verified against a real server: push incremental `Matched data: 524,160` / `Literal data: 255` (previously the full 524KB); pull `Matched data: 524,300` / `Literal data: 137`. Added 4 `strongChecksum` unit tests (seed-first/seed-last/seed=0/order difference) as a regression guard.

## [0.4.0] - 2026-12-02

Live progress output (`--progress` / `--info=progress2`) + system compatibility layer `lib/syscompat`.

### Added

- `--info=progress2` global progress: single line refreshed globally (`\r` overwrite), cumulative bytes/percent/rate/elapsed/`(xfr#, to-chk)` across all files, final line on completion; adopts upstream rsync `1915782` semantics — only files the generator confirms for transfer (ITEM_TRANSFER) count toward the totals, skipped files stay out of the denominator.
- `--progress` per-file live progress: filename line at transfer start, size/percent/rate/elapsed refreshed via `\r` during transfer (100ms throttle), upstream-style stats line on completion.
- Hook points: push hooks `Sender.SendToken` / `writeSumTokensAllLiteral` chunked writes (precise counting on both compressed and uncompressed paths); pull hooks `Receiver.receiveTokensForPull` per-token counting. The compressed pull path cannot count per-chunk post-decompression bytes, so it degrades to per-file granularity refresh (reconciled at `FileDone`).
- Non-TTY (pipe/redirection/e2e) automatic degradation: `--progress` outputs only the filename line + completion stats line (identical to the existing default output); `--info=progress2` outputs one final line at completion. This matches upstream rsync disabling live refresh on non-terminals (`--info` parsing accepts comma/space separation, progress2 takes precedence over progress).
- Added 7 progress unit tests (format, throttling, 1915782 semantics, percent clamping, non-TTY degradation, `\r` line overwrite padding).

### Refactoring

- **New system compatibility layer `lib/syscompat`**: all platform-specific implementations are centralized into one package; business packages (`lib/rsync`, `lib/ssh`) depend only on platform-agnostic interfaces and no longer scatter `//go:build` files:
  - `IsTerminal` (terminal detection, ioctl implemented per linux/BSD/windows/others build tiers);
  - `StatOwner` (numeric uid/gid extraction from `*syscall.Stat_t` — worked around macOS lacking `Uid()` methods);
  - `ChownPath` / `ChmodPath` / `Euid` (POSIX ownership/mode persistence, Windows no-op degradation);
  - `SSHAgent` (merged duplicate implementations from `lib/rsync` and `lib/ssh`: Unix reads `SSH_AUTH_SOCK`, Windows uses the OpenSSH named pipe client).
- Business code retains only pure logic (`applyFileMetadata` call ordering, `unixModeToOSFileMode` bit mapping); platform syscalls all moved down.

## [0.3.0] - 2026-12-02

Backup capability aligned with upstream rsync: `--backup` / `--backup-dir` / `--suffix`, available in both push and pull.

### Added

- `--backup` option: existing items are moved to a backup location before overwrite or deletion, matching upstream semantics:
  - default `~` suffix (`--backup`, producing `a.txt~` in the same directory);
  - `--backup-dir=DIR` backs up into the given directory preserving relative paths without a name suffix; combinable with `--suffix=S`;
  - with `--backup --delete`, deleted files/directories go to the backup dir instead of disappearing.
- New cross-platform backup module `backup.go` (`BackupMode` strategy + `backupPathFor` path construction + `backupExisting` atomic move) with 5 unit tests; the `--delete` scan automatically excludes a backup-dir located inside the transfer tree to avoid `backup/backup` self-nesting.
- e2e adds `PULL-8` (default `~` suffix), `PULL-9` (`--backup-dir` + `--delete`), `PUSH-9` (remote C receiver performs the backup) — all passing (24 assertions total).

### Fixed

- CLI-exposed but previously dead `--backup` / `--backup-dir` flags: `main.go` did not pass them into `RsyncOptions` and the receiver had no implementation, so user input was silently ignored. Now wired end-to-end: CLI → `RsyncOptions` → receiver / push remote command.
- **Fixed a deadlock in `-r` pull containing symlinks** (legacy, present since v0.2.0): `FileListReader` unconditionally read the symlink target field, while the C sender writes it only with `-l/-a` (flist.c:829 `preserve_links && S_ISLNK`); when disabled, the reader swallowed bytes of subsequent entries, misaligned the file list parse, and blocked forever waiting for the next frame. Reading is now gated on `preserveLinks`; `-r` skips symlink persistence (matching the upstream "skipping non-regular file" semantics while still echoing NDX to keep the stream consistent); the pull remote command explicitly appends `-l` when `-l` is given without `-a`. Locked in by e2e `PULL-10` (`-r` skips / `-a` persists link targets exactly).

## [0.2.0] - 2026-12-02

Alignment with common native rsync features: `--delete` receiver side, bidirectional symlink preservation, `-p/-o/-g` metadata persistence, upstream-style transfer report.

### Added

- `-p/-o/-g` metadata persistence: new cross-platform metadata layer (`metadata.go` + `metadata_unix.go`/`metadata_windows.go`, Windows no-op, interfaces reserved for other platforms). The receiver applies attributes in the `rsync.c:set_file_attrs` order — chown first, then chmod (chown clears setuid/setgid); directory permissions are deferred to the deepest level to avoid read-only modes blocking child writes; symlinks go through lchown. Non-root chown failures degrade best-effort (debug log, non-fatal). Push-side sender now encodes numeric uid/gid per `XMIT_SAME_UID/GID` and sends id lists; the remote command automatically carries `-p/-o/-g`.
- Transfer report aligned with upstream rsync: after each file completes, print name + size/percent/rate/elapsed/progress (`big.bin` / `1.43M 100% 339.02kB/s 0:00:04 (xfr#1, to-chk=3/5)`) on both push and pull (`report.go`); push teardown stats now include "total size is N".
- Added metadata unit tests (mode conversion incl. setuid/setgid/sticky, persistence verification) and e2e `PUSH-8` / `PULL-7` scenarios (remote-root chmod/chown checks; local chmod 751/700/750 checks).

### Fixed

- Sender uid/gid always 0: `CollectFilesToSend` asserted the method interface `interface{ Uid() uint32 }`, but macOS/BSD `syscall.Stat_t` only has `Uid`/`Gid` fields, so the assertion always failed and fell back to a 0,0 stub. Added `owner_unix.go`/`owner_windows.go` reading the `*syscall.Stat_t` fields per platform. Push now chowns to the local uid/gid correctly when the remote is root.
- Symlink send path completed: `sendOneFileEntry` now writes link targets per `S_IFLNK` (varint30 length + raw bytes), fixing a deadlock where `-a`/`-l` push of symlink-containing trees misaligned the file list byte stream (the peer read a link target for the S_IFLNK entry and every subsequent entry went wrong). `CollectFilesToSend` uses `os.Readlink`; the receiver gained the `IsSymlink` branch and `LinkTarget` propagation.
- Added `TestFileListReaderSymlinkTarget` and e2e `PUSH-7`, regression-verifying link target equality and no subsequent-entry misalignment.
- Fixed "SSH port sometimes ignored": `--port` was parsed but never passed into `RsyncOptions`, so the port depended solely on `~/.ssh/config`; a failed config read (`operation not permitted`/sandbox/different HOME) was silently swallowed, falling back to port 22 — together producing intermittent behavior. `--port` is now wired with highest priority, and config-read failures log explicit debug messages.

### Known limitations

- `-o/-g` persistence requires the receiving side to be root (or have chown privileges); without root, owner/group preservation is best-effort, failures log debug only and never affect transfer results.
- When e2e test directories live under macOS `/tmp` (sticky), new files inherit group wheel(0) per BSD directory semantics; the `PUSH-8` assertion aligns with the source file's actual uid/gid.

## [0.1.0] - 2026-12-01

First interoperable release. Core protocol stack complete, verified bidirectionally end-to-end against a real rsync 3.2.7 server (SSH mode).

### Added

- rsync protocol 31/32 handshake, multiplexed frame encoding/decoding, file list generation and parsing.
- Incremental delta transfer (weak checksums + MD5 strong checksums), including match tokens within `-z` compressed streams.
- `-z` DEFLATE compressed transfer with per-file compression state reset.
- SSH remote sync both ways: push (local→remote) and pull (remote→local).
- CLI options: `-r`, `-a`, `-z`, `-v`, `-u`, `-n`, `--checksum`, `--delete` (client mode).
- Key protocol corrections discovered while integrating with real rsync 3.2.7:
  - file lists sorted with `f_name_cmp` to align NDX indices;
  - `read_ndx` incremental encoding starts at `prev=-1`, supports negative NDX (incl. `NDX_DEL_STATS=-3`);
  - the generator sends NDX for non-transfer entries (directories etc.), each needs an echo;
  - push teardown completes the goodbye two-way handshake (`ReadFinalGoodbye`), eliminating server-side code 12;
  - the sender unconditionally reads the filter list terminator; SSH exec payloads are wrapped with `ssh.Marshal`.
- Local cgo plaintext probe scaffolding for byte-level protocol debugging bypassing SSH encryption.
- `test/e2e_ssh.sh`: 14-scenario end-to-end regression covering push/pull, incremental, compression, `--delete`, mtime, dry-run, with md5 verification.

### Known limitations

- `--delete` only works when the client talks to a real rsync server; the project's own receiver/server side had no deletion logic yet.
- Not implemented: rsyncd daemon mode, hard link preservation, ACL/xattr, incremental recursion, zstd/lz4, xxhash checksums, bandwidth limiting, resumable transfer, stats/progress display, etc.

[0.4.1]: https://github.com/extrame/rsync/releases/tag/v0.4.1
[0.4.0]: https://github.com/extrame/rsync/releases/tag/v0.4.0
[0.3.0]: https://github.com/extrame/rsync/releases/tag/v0.3.0
[0.2.0]: https://github.com/extrame/rsync/releases/tag/v0.2.0
[0.1.0]: https://github.com/extrame/rsync/releases/tag/v0.1.0
