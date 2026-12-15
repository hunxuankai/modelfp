package version

import "fmt"

var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

func Summary() string {
	return fmt.Sprintf("modelfp %s (commit %s, built %s)", Version, Commit, Date)
}
