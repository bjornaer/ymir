// Package stdlib holds Ymir's standard library: the .ymr modules a program
// reaches as `import stdlib.name`, embedded so that the toolchain stays one
// file with nothing to install beside it.
package stdlib

import "embed"

//go:embed *.ymr
var FS embed.FS
