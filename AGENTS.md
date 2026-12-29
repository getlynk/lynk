# Changing LYNK

- [docs/design.md](docs/design.md) is the contract: how it is built, who owns what, which commands exist.
- Testing takes less than a third of the time spent on a change:
  - While working, test only the package you changed. Once at the end: `go vet ./... && go test -short ./...`.
  - Run the slow tests of a package once, without `-short`, when you changed how it moves, restores or deletes data. Not `./...`, and no `-race` while working.
  - Write a test for new behaviour, a real bug, or a way to lose data, leak a secret or make something private public. First look for a test to extend. None for wording, constants or states that can't happen.
  - A test that takes over 2 seconds, needs Docker or waits for a fixed time starts with the `testing.Short()` skip.
  - After two failed tries to fix something, find the cause before running anything again. Never weaken a test to make it pass.
- Several machines on one computer: `internal/testnet`. Test with disposable data and folders of your own, never with `~/.config/lynk` or running services.
- Linux and macOS alike, `CGO_ENABLED=0`. No Python, no build step for the page, few dependencies.
- Plain, short English in messages, help, docs and skills. Never a secret value in output, logs, commits or tests.
