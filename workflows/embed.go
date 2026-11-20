// Package workflows holds the factory's default workflow definitions,
// embedded in the binary. A file of the same name in the configured
// workflows directory overrides an embedded one.
package workflows

import "embed"

//go:embed *.yaml

// FS contains the embedded workflow YAML files.
var FS embed.FS
