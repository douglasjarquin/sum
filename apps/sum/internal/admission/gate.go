package admission

import (
	"errors"
	"path/filepath"
	"strings"
)

// A live or uncertain reservation stays counted until explicit evidence settles it.
// Elapsed time does not release it.
const (
	Reserved  = "reserved"
	Active    = "active"
	Uncertain = "uncertain"
	Settled   = "settled"
	Failed    = "failed"
	Released  = "released"
)

type Receipt struct {
	Namespace        string
	Origin           string
	TaskKey          string
	Assignment       string
	Role             string
	Template         string
	Checkout         string
	ID               string
	State            string
	PolicyRevision   string
	TemplateRevision string
	PoolKeys         []string
	DispatchClaim    string
	PolicyGoverned   bool
	PolicySource     string
	TemplateLimit    *uint32
	FixedCommand     bool
}

func Namespace(dir string) (string, error) {
	if dir == "" || !filepath.IsAbs(dir) {
		return "", errors.New("admission namespace needs an absolute coordination directory")
	}
	cleaned := filepath.Clean(dir)
	if cleaned == "/" || strings.Contains(cleaned, "..") {
		return "", errors.New("admission namespace is not a private directory")
	}
	return cleaned, nil
}

func Blocks(receipts []Receipt, namespace, taskKey, checkout string) bool {
	for _, receipt := range receipts {
		if receipt.Namespace != namespace || !holding(receipt.State) {
			continue
		}
		if receipt.TaskKey == taskKey {
			return true
		}
		if checkout != "" && receipt.Checkout == checkout {
			return true
		}
	}
	return false
}

func MayReserve(receipts []Receipt, namespace, taskKey, checkout string, writerClaimed bool) error {
	if writerClaimed {
		return errors.New("admission refused: settle the claimed writer first")
	}
	if Blocks(receipts, namespace, taskKey, checkout) {
		return errors.New("admission refused: a live or uncertain reservation already holds this namespace")
	}
	return nil
}

func MayFallback(receipts []Receipt, namespace, taskKey, checkout string, writerClaimed bool) error {
	if writerClaimed {
		return errors.New("fallback refused: settle the claimed writer first")
	}
	if Blocks(receipts, namespace, taskKey, checkout) {
		return errors.New("fallback refused: settle the live or uncertain reservation first")
	}
	return nil
}

func holding(state string) bool {
	return state == Reserved || state == Active || state == Uncertain
}
