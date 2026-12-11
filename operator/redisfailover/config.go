package redisfailover

import "time"

// Default leader election lock timings, used when the corresponding Config
// values are unset. The flag defaults in cmd/utils derive from these.
const (
	DefaultLeaderElectionLeaseDuration = 60 * time.Second
	DefaultLeaderElectionRenewDeadline = 40 * time.Second
	DefaultLeaderElectionRetryPeriod   = 10 * time.Second
)

// Config is the configuration for the redis operator.
type Config struct {
	ListenAddress               string
	MetricsPath                 string
	Concurrency                 int
	SupportedNamespacesRegex    string
	LeaderElectionLeaseDuration time.Duration
	LeaderElectionRenewDeadline time.Duration
	LeaderElectionRetryPeriod   time.Duration
	// ConditionsKeepReason is true when the CRD declares the reason of each
	// condition. The CRD of v5.3.0 does not, and the API server then drops it.
	// The zero value is the safe one: the operator compares only the status
	// and the message of a condition, so it does not write status on each
	// pass.
	ConditionsKeepReason bool
}
