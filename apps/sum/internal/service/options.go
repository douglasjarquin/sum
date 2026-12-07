package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

var ErrNotRunning = errors.New("host service is not running")

// StateDir selects the application configuration root, including for service children.
func StateDir() (string, error) {
	base := os.Getenv("SUM_STATE_DIR")
	if base == "" {
		return os.UserConfigDir()
	}
	if !filepath.IsAbs(base) || strings.ContainsAny(base, "\x00\r\n") {
		return "", errors.New("SUM_STATE_DIR must be an absolute path without line breaks")
	}
	return filepath.Clean(base), nil
}
func serviceName(fallback string) (string, error) {
	name := os.Getenv("SUM_SERVICE_LABEL")
	if name == "" {
		return fallback, nil
	}
	if len(name) > 128 || name[0] == '.' {
		return "", errors.New("invalid service label")
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
			return "", errors.New("invalid service label")
		}
	}
	return name, nil
}
