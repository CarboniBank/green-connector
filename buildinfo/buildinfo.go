// Package buildinfo is the connector's own build stamp: the commit a release was built from.
//
// It is set at link time and never read from the environment or the working tree:
//
//	go build -ldflags "-X github.com/CarboniBank/green-connector/buildinfo.Commit=$(git rev-parse HEAD)" ./cmd/gateway
//
// An unstamped binary reports an empty commit, and the gateway's -version says so rather than inventing one.
package buildinfo

// Commit is the full hash of the commit the binary was built from; empty in a build nobody stamped.
var Commit string
