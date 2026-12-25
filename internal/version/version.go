// Package version holds the build version reported in heartbeats and logs.
package version

// Version is the current project version. It may be overridden at build time
// with -ldflags "-X github.com/chenjpu/forgeagent/internal/version.Version=...".
var Version = "0.1.0"
