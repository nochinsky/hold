// Package version holds hold's version, set at release time with
//
//	go build -ldflags "-X github.com/nochinsky/hold/internal/version.Version=0.8.0"
package version

// Version is hold's version (without the leading v).
var Version = "0.10.0"

// UserAgent is sent with every HTTP request hold makes.
func UserAgent() string { return "hold/" + Version }
