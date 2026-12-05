// Package schema exposes the embedded NGP-FI JSON Schema so the Go
// validator (cli/internal/schema) can use it without a runtime file read.
// The schema file itself remains the single source of truth.
package schema

import _ "embed"

//go:embed ngpfi.schema.json
var SchemaJSON []byte
