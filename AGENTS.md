# Development guidelines

## Architecture

- Follow the [Akita v5 architecture rules](https://github.com/sarchlab/akita/blob/main/doc/architecture.md).
- Prefer simple, explicit implementations over unnecessary abstractions.
- Keep hardware-specific parameters in platform configurations.

## Simulation

- Support MI300X and MI355X as primary targets. R9 Nano is deprecated.
- Justify timing model changes with hardware measurements or published evidence.
- Avoid benchmark-specific tuning. Validate improvements against unrelated workloads.
- Preserve checkpoint correctness within the same executable. Cross-version compatibility is best effort.

## Validation

- Run `go build ./...` and `golangci-lint run ./... --timeout=10m`.
- Add regression tests for behavioral changes.
- Run `go test ./internal/architecture` when changing components.
- Follow [kernel build instructions](docs/gfx942-kernel-build.md) for gfx942 binaries.
