# Contributing

Thanks for your interest in contributing!

## Language policy

**Commit messages and documentation (README, CHANGELOG, design notes, etc.) must be written in English.**

- Commit messages: imperative mood, concise subject line (≤ 72 chars), optional body explaining the why.
  - Example: `fix(rsync): gate symlink target reading on preserve_links`
- Code comments: English is strongly preferred so the project stays accessible to international contributors; when touching existing code with Chinese comments, translate them in place if you are already editing that area (drive-by translation is fine).
- PR/issue discussions: English preferred; other languages are acceptable if English follow-up is provided.

## Development

```bash
# Build
make

# Unit tests
go test ./...

# Windows cross-compile check
GOOS=windows go build ./...

# End-to-end tests against a real rsync server
# (reads target from test/.e2e_target.sh or HOST/PORT/USER env vars)
./test/e2e_ssh.sh
```

## Guidelines

- Make sure existing tests pass before submitting; add unit tests and e2e scenarios for new features.
- Platform-specific code (syscalls, build-tagged files) belongs in `lib/syscompat/` — business packages should depend only on its abstract interfaces.
- Protocol behavior should reference the upstream C implementation (file/function names in comments) so future incremental alignment stays tractable. See [UPSTREAM_ALIGNMENT.md](UPSTREAM_ALIGNMENT.md).
- Do not commit private infrastructure details (hostnames, IPs, ports, credentials).
