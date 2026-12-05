// Package examples exposes the embedded example configs used by
// `ngpfi init` (single-node scaffold).
package examples

import _ "embed"

//go:embed single-node.yaml
var SingleNode []byte
