package assets

import (
	"embed"
	"io/fs"
)

//go:embed dist/*.css dist/*.js
var compiled embed.FS

var Files, _ = fs.Sub(compiled, "dist")
