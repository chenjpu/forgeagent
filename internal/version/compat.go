package version

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// Worker compatibility status values shared by relay, control and the UI.
const (
	StatusOK          = "ok"
	StatusOutdated    = "outdated"
	StatusUnsupported = "unsupported"
	// StatusUnknown means compatibility could not be determined (for example a
	// registered agent that has never connected or an invalid server version).
	StatusUnknown = "unknown"
)

// Compatibility is the version check result for one worker heartbeat or
// Bootstrap request. Compatible is false only for StatusUnsupported.
type Compatibility struct {
	ServerVersion    string
	MinWorkerVersion string
	WorkerVersion    string
	Status           string
	Warning          string
	Compatible       bool
}

// Semver is the subset of semantic versioning used for worker/server checks.
type Semver struct {
	Major int
	Minor int
	Patch int
	Pre   []string
}

// Parse parses a semantic version (optional leading "v", MAJOR.MINOR.PATCH,
// optional -prerelease and +build metadata). Build metadata is ignored.
func Parse(raw string) (Semver, bool) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		s = s[1:]
	}
	if s == "" {
		return Semver{}, false
	}
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	var pre []string
	if i := strings.IndexByte(s, '-'); i >= 0 {
		preRaw := s[i+1:]
		s = s[:i]
		if preRaw == "" {
			return Semver{}, false
		}
		pre = strings.Split(preRaw, ".")
		for _, p := range pre {
			if p == "" || !validPreIdentifier(p) {
				return Semver{}, false
			}
		}
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return Semver{}, false
	}
	nums := make([]int, 3)
	for i, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return Semver{}, false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return Semver{}, false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return Semver{}, false
		}
		nums[i] = n
	}
	return Semver{Major: nums[0], Minor: nums[1], Patch: nums[2], Pre: pre}, true
}

func validPreIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-') {
			return false
		}
	}
	return true
}

// Valid reports whether raw is a parseable semantic version.
func Valid(raw string) bool {
	_, ok := Parse(raw)
	return ok
}

// Compare returns -1, 0 or 1 for a < b, a == b or a > b following SemVer
// precedence (numeric core, then prerelease identifiers).
func Compare(a, b Semver) int {
	if c := cmpInt(a.Major, b.Major); c != 0 {
		return c
	}
	if c := cmpInt(a.Minor, b.Minor); c != 0 {
		return c
	}
	if c := cmpInt(a.Patch, b.Patch); c != 0 {
		return c
	}
	if len(a.Pre) == 0 && len(b.Pre) == 0 {
		return 0
	}
	if len(a.Pre) == 0 {
		return 1
	}
	if len(b.Pre) == 0 {
		return -1
	}
	for i := 0; i < len(a.Pre) && i < len(b.Pre); i++ {
		if c := comparePre(a.Pre[i], b.Pre[i]); c != 0 {
			return c
		}
	}
	return cmpInt(len(a.Pre), len(b.Pre))
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func comparePre(a, b string) int {
	an, aNum := parseUint(a)
	bn, bNum := parseUint(b)
	switch {
	case aNum && bNum:
		return cmpInt(an, bn)
	case aNum:
		return -1 // numeric identifiers have lower precedence
	case bNum:
		return 1
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func parseUint(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}

// cleanVersion bounds and sanitizes a version token for logs/warnings.
func cleanVersion(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "(missing)"
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= 64 {
			break
		}
	}
	if b.Len() == 0 {
		return "(unknown)"
	}
	return b.String()
}

// sameCompatLine reports whether worker and server belong to the same
// compatibility line. For 1.0+ the major version is the line; for 0.x the
// major.minor pair is the line (so 0.3 does not interoperate with 0.4, while
// 0.3.0 and 0.3.1 are on the same line).
func sameCompatLine(worker, server Semver) bool {
	if server.Major == 0 && worker.Major == 0 {
		return worker.Minor == server.Minor
	}
	return worker.Major == server.Major
}

// Check classifies a worker version against the server version and the minimum
// supported worker version:
//
//	worker >= server, same line              -> ok
//	min <= worker < server, same line        -> outdated (usable, upgrade warning)
//	worker < min or different version line   -> unsupported (unavailable)
func Check(serverVersion, minVersion, workerVersion string) Compatibility {
	server := cleanVersion(serverVersion)
	min := cleanVersion(minVersion)
	worker := cleanVersion(workerVersion)
	res := Compatibility{
		ServerVersion: server, MinWorkerVersion: min, WorkerVersion: worker,
		Compatible: true,
	}
	sv, ok := Parse(serverVersion)
	if !ok {
		res.Status = StatusUnknown
		res.Warning = fmt.Sprintf("server version %s is not semver; compatibility check skipped", server)
		return res
	}
	mv, ok := Parse(minVersion)
	if !ok {
		mv = sv
		res.MinWorkerVersion = server
	}
	wv, ok := Parse(workerVersion)
	if !ok {
		res.Status = StatusUnsupported
		res.Compatible = false
		res.Warning = fmt.Sprintf("worker version %s is invalid or missing; minimum supported version is %s (server %s)", worker, res.MinWorkerVersion, server)
		return res
	}
	if Compare(wv, mv) < 0 {
		res.Status = StatusUnsupported
		res.Compatible = false
		res.Warning = fmt.Sprintf("worker version %s is below minimum supported version %s (server %s); upgrade required", worker, res.MinWorkerVersion, server)
		return res
	}
	if !sameCompatLine(wv, sv) {
		res.Status = StatusUnsupported
		res.Compatible = false
		res.Warning = fmt.Sprintf("worker version %s is on an incompatible version line with server %s (only patch/minor updates within the same line are compatible); minimum supported version is %s", worker, server, res.MinWorkerVersion)
		return res
	}
	if Compare(wv, sv) < 0 {
		res.Status = StatusOutdated
		res.Warning = fmt.Sprintf("worker version %s is older than server %s; upgrade recommended (minimum %s)", worker, server, res.MinWorkerVersion)
		return res
	}
	res.Status = StatusOK
	return res
}
