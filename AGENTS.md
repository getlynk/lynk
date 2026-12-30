# Changing LYNK

- [docs/design.md](docs/design.md) is the contract: how it is built, who owns what, which commands exist.
- Testing stays fast:
  - Most changes need no new test. Write one only for a real bug or: losing or overwriting data, leaking a secret, making something private public, starting two agents for one task, or running a cron or hook twice or not at all. First look for a test to extend. Stay inside the CI time limit.
  - While working, test only the package you changed. Once at the end: `go vet ./... && go test -short ./...`. Run full package tests (without `-short`) once when you changed how data is moved, restored or deleted.
  - CI runs `gofmt`, `go vet` (Linux and macOS), cross-builds (`darwin/arm64`, `linux/arm64`), `go test -short ./...`, and `go test -race -short` on concurrent packages, and fails if either exceeds its duration limit.
  - A test that takes over 2 seconds, needs Docker or waits for a fixed time starts with the `testing.Short()` skip.
  - After two failed tries to fix something, find the cause before running anything again. Never weaken a test to make it pass.
- Several machines on one computer: `internal/testnet`. Test with disposable data and folders of your own, never with `~/.config/lynk` or running services.
- Linux and macOS alike, `CGO_ENABLED=0`. No Python, no build step for the page, few dependencies.
- Plain, short English in messages, help, docs and skills. Never a secret value in output, logs, commits or tests.
