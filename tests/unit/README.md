# Unit tests — NGP-FI

Go unit tests live next to the code they cover (`cli/internal/*/`), per Go
convention, and run under `make test` (`go test ./...`):

| Package | Covers |
|---|---|
| `cli/internal/schema` | Schema loads; subset-keyword coverage; unknown-key/enum/pattern rejection |
| `cli/internal/config` | 3 valid + 10 invalid fixtures; semantic contradictions (ACCA, DePIN, resale, CIDR overlap) |
| `cli/internal/failover` | R2/R3/R4/R5/R6/R7 scenarios + exhaustive 4,212 (state, event) pair enumeration |
| `cli/internal/render` | Determinism (byte-identical), idempotency, per-role artifacts, split DNS, no secrets, default-deny |
| `cli/internal/doctor` | Check coverage, exit-code mapping, world-readable identity failure |
| `cli/internal/cli` | CLI surface: version, validate, render/apply idempotency, failover round-trip, DTN preconditions, init |

Coverage target (§11): ≥ 80 % line coverage on `cli/`,
`layers/l4-uplink/failover/`, `renderer/`. Measure with:
`go test -coverprofile=cover.out ./... && go tool cover -func=cover.out`
