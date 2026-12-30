// Package version holds the build version reported in heartbeats and logs.
package version

// Version is the current project version. It may be overridden at build time
// with -ldflags "-X github.com/chenjpu/forgeagent/internal/version.Version=...".
var Version = "0.5.0"

// DefaultMinWorkerVersion is the default minimum worker version accepted by
// the control plane and relay. Older workers are reported as outdated (warning)
// until this floor is raised; below this floor they are unsupported and
// rejected. Deployments can override it with min_worker_version config.
const DefaultMinWorkerVersion = "0.3.0"
