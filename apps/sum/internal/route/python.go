package route

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/douglasjarquin/sum/apps/sum/internal/redact"
)

// PythonEnv names the absolute interpreter that runs the route resolver.
// sum host setup records it in the service definition so a supervised host does not depend on the service PATH.
const PythonEnv = "SUM_ROUTE_PYTHON"

const (
	qualifyTimeout = 2 * time.Second
	// maxReasonBytes bounds the whole reason, including the truncation marker.
	maxReasonBytes = 240
	truncated      = "…"
)

// Interpreter is a route resolver interpreter that reported its own executable and version.
type Interpreter struct {
	Path    string `json:"path"`
	Version string `json:"version"`
}

// ResolvePython returns SUM_ROUTE_PYTHON when it is set, otherwise the python3 found on PATH.
// It does not check the version; QualifyPython does.
func ResolvePython() (string, error) {
	if configured := os.Getenv(PythonEnv); configured != "" {
		if !filepath.IsAbs(configured) || strings.ContainsAny(configured, "\x00\r\n") {
			return "", errors.New(PythonEnv + " must be an absolute path without line breaks")
		}
		return filepath.Clean(configured), nil
	}
	found, err := exec.LookPath("python3")
	if err != nil {
		return "", errors.New("python3 is not on PATH and " + PythonEnv + " is not set")
	}
	return filepath.Abs(found)
}

// QualifyPython runs the interpreter once and accepts it only when it is Python 3.11 or newer.
// The returned path is the interpreter's own sys.executable, so a version-manager shim is recorded as the interpreter it selected.
func QualifyPython(ctx context.Context, python string) (Interpreter, error) {
	probeCtx, cancel := context.WithTimeout(ctx, qualifyTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, python, "-I", "-c", "import sys; print(sys.executable); print('%d.%d.%d' % sys.version_info[:3])")
	configureHelperProcess(cmd)
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Env = helperEnv(false)
	stdout := &limitedBuffer{limit: 4096}
	stderr := &limitedBuffer{limit: 4096}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if probeCtx.Err() != nil {
			return Interpreter{}, fmt.Errorf("%s did not report its version within the probe deadline", python)
		}
		if reason := stderrReason(stderr.String()); reason != "" {
			return Interpreter{}, fmt.Errorf("%s did not report its version: %s", python, reason)
		}
		return Interpreter{}, fmt.Errorf("%s did not report its version: %v", python, err)
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 2 {
		return Interpreter{}, fmt.Errorf("%s is not a Python interpreter", python)
	}
	found := Interpreter{Path: strings.TrimSpace(lines[0]), Version: strings.TrimSpace(lines[1])}
	major, minor, ok := parseVersion(found.Version)
	if !ok {
		return Interpreter{}, fmt.Errorf("%s reported an unreadable version %q", python, found.Version)
	}
	if !filepath.IsAbs(found.Path) || strings.ContainsAny(found.Path, "\x00\r\n") {
		return Interpreter{}, fmt.Errorf("%s did not report an absolute executable path", python)
	}
	if major != 3 || minor < 11 {
		return found, fmt.Errorf("the route resolver requires Python 3.11 or newer; %s is Python %s", found.Path, found.Version)
	}
	return found, nil
}

// parseVersion accepts exactly the major.minor.micro triple of decimal digits that the probe prints.
func parseVersion(version string) (major, minor int, ok bool) {
	parts := strings.Split(version, ".")
	if len(parts) != 3 {
		return 0, 0, false
	}
	numbers := [3]int{}
	for i, part := range parts {
		if part == "" || strings.Trim(part, "0123456789") != "" {
			return 0, 0, false
		}
		number, err := strconv.Atoi(part)
		if err != nil {
			return 0, 0, false
		}
		numbers[i] = number
	}
	return numbers[0], numbers[1], true
}

// stderrReason keeps the resolver's last stderr line, redacted and bounded, as an operator-facing reason.
func stderrReason(stderr string) string {
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	reason := strings.TrimSpace(lines[len(lines)-1])
	reason = redact.String(reason)
	if len(reason) > maxReasonBytes {
		cut := maxReasonBytes - len(truncated)
		for cut > 0 && !utf8.RuneStart(reason[cut]) {
			cut--
		}
		reason = reason[:cut] + truncated
	}
	return reason
}
