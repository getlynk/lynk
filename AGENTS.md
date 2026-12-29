# Changing LYNK

- [docs/design.md](docs/design.md) is the contract: how it is built, who owns what, which commands exist.
- Test: `go vet ./... && go test ./...`. Several machines on one computer: `internal/testnet`. Test with disposable data and folders of your own, never with `~/.config/lynk` or running services.
- Linux and macOS alike, `CGO_ENABLED=0`. No Python, no build step for the page, few dependencies.
- Plain, short English in messages, help, docs and skills. Never a secret value in output, logs, commits or tests.
