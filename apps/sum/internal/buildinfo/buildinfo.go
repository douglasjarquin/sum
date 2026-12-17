// Package buildinfo carries release metadata supplied at link time.
package buildinfo

import "fmt"

var (
	Version = "dev"
	Commit  = "unknown"
)

func String() string {
	return fmt.Sprintf("sum %s (commit %s)", Version, Commit)
}
