package cli

import (
	"runtime/debug"
	"strings"
)

// version is set at build time:
//
//	go build -ldflags "-X github.com/netdata-be/file2consul/internal/cli.version=1.0.0" ./cmd/...
var version = ""

// Version returns the build version: the -ldflags value, else the module
// version for `go install ...@v1.0.0` builds, else "dev".
func Version() string {
	if version != "" {
		return strings.TrimPrefix(version, "v")
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return strings.TrimPrefix(bi.Main.Version, "v")
	}
	return "dev"
}
