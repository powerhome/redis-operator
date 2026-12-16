package redis

import (
	"regexp"
	"strconv"
	"strings"
)

// stalledAfterAttempts is the number of sync attempts, since the link was last
// up, at which a replica counts as stalled. Redis sets the count to 0 when an
// up link drops, and adds 1 for each connection to the master. A healthy
// reconnect can show 2: the first connection fails while the master
// restarts, and the second one syncs.
const stalledAfterAttempts = 3

var redisSyncAttemptsRE = regexp.MustCompile(`master_current_sync_attempts:([0-9]+)`)

// ReplicaSync is what a replica says about its link to its master, read from
// one INFO replication reply. The operator keeps nothing between passes:
// Redis keeps the counters itself.
type ReplicaSync struct {
	// Ready is true when the link is up, no sync is in progress, and the
	// replica has been told who its master is.
	Ready bool
	// LinkUp is true when master_link_status is up.
	LinkUp bool
	// MasterHost is the master the replica follows, as it reports it.
	MasterHost string
	// SyncAttempts is master_current_sync_attempts: the number of attempts to
	// sync since the link was last up. It is -1 on Redis older than 8.2, which
	// does not report it.
	SyncAttempts int
}

// Stalled tells whether the link is down after three or more sync attempts.
// A sync that cannot finish reaches that count, because Redis tries again
// after each failure. A transfer that stops moving counts too: Redis cancels
// it after repl-timeout and tries again. A master that cannot be reached also
// makes the count climb.
//
// A healthy full sync that starts after failed attempts also reads as
// stalled until it finishes. While a transfer runs, INFO shows nothing that
// tells it from a transfer that fails when the replica loads the RDB.
func (s ReplicaSync) Stalled() bool {
	return !s.LinkUp && s.MasterHost != NoMasterYet && s.SyncAttempts >= stalledAfterAttempts
}

// StallKnown tells whether this Redis reports enough to tell a stall from a
// sync that moves. Redis older than 8.2 does not.
func (s ReplicaSync) StallKnown() bool {
	return s.SyncAttempts >= 0
}

func parseReplicaSync(info string) ReplicaSync {
	s := ReplicaSync{
		LinkUp:       strings.Contains(info, redisLinkUp),
		SyncAttempts: -1,
	}
	if match := redisMasterHostRE.FindStringSubmatch(info); len(match) > 1 {
		s.MasterHost = match[1]
	}
	if match := redisSyncAttemptsRE.FindStringSubmatch(info); len(match) > 1 {
		s.SyncAttempts, _ = strconv.Atoi(match[1])
	}
	s.Ready = s.LinkUp && !strings.Contains(info, redisSyncing) && s.MasterHost != NoMasterYet
	return s
}
