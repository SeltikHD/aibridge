# Contributing

Use Go 1.27+, a recent Git installation, and ordinary Go tooling. Tests create real
temporary Git repositories and require no network, AI account, or API key. The
test process must be able to create files and, outside Windows, symlinks and modes.

```sh
go mod download
gofmt -w cmd internal
go vet ./...
go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
go test -race -cover ./...
go build ./cmd/aibridge
```

Keep the engine in `internal/bridge` independent of CLI prompts. Prefer the standard
library and native Git over custom patch parsing. Add integration tests for any
change to synchronization, recovery, filters, paths, or the wire schema. Never make
outbound generation imply delivery. Never weaken safe defaults to satisfy a test.

Keep wire-format changes versioned and documented. Preserve exact binary bytes and
the Git executable bit. Avoid introducing provider coupling, telemetry, network
services, API-key requirements, automatic commits, or repository-wide resets.

CI verifies formatting, vet, Staticcheck, race tests, supported host platforms, and
six target builds. Release maintainers can run `goreleaser check` and
`goreleaser release --snapshot --clean` to verify packaging, then push an approved
semantic version tag to publish checksummed archives. Never put credentials or
machine-local AIBridge state in a release.
