package redis

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
)

// ReplicaProgress is how far one replica attached to a master has
// acknowledged that master's replication stream.
type ReplicaProgress struct {
	// Address is the replica as its master names it.
	Address string
	// Offset is the point in the replication stream the replica acknowledged.
	Offset int64
	// Syncing marks a replica taking its first copy of the dataset. Sentinel
	// does not promote one, and it holds none of the master's stream yet.
	Syncing bool
}

// ReplicationProgress is a master's own replication offset with the progress
// of every replica attached to it. One reply carries both, so a caller can
// compare them against each other.
type ReplicationProgress struct {
	// Offset is the point in the replication stream the master has reached.
	Offset int64
	// Replicas is every replica the master reports, in the order it reports them.
	Replicas []ReplicaProgress
}

// The state Redis reports for a replica that holds the replication stream.
// The others, `wait_bgsave` and `send_bulk`, are stages of a first copy.
const replicaOnline = "online"

const (
	masterReplOffsetREString = `master_repl_offset:([0-9]+)`
	replicaLineREString      = `(?m)^slave[0-9]+:([^\r\n]*)`
)

var (
	masterReplOffsetRE = regexp.MustCompile(masterReplOffsetREString)
	replicaLineRE      = regexp.MustCompile(replicaLineREString)
)

// readReplicationProgress reads the offsets out of an `INFO replication`
// reply. A reply it cannot read is an error rather than a zero offset,
// because a caller comparing offsets reads a zero as a replica that holds
// nothing, or as a master that holds nothing for a replica to catch up to.
func readReplicationProgress(info string) (ReplicationProgress, error) {
	match := masterReplOffsetRE.FindStringSubmatch(info)
	if len(match) == 0 {
		return ReplicationProgress{}, errors.New("master_repl_offset regex not found")
	}
	offset, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		return ReplicationProgress{}, fmt.Errorf("reading a master's replication offset from %q: %w", match[1], err)
	}

	progress := ReplicationProgress{Offset: offset}
	for _, line := range replicaLineRE.FindAllStringSubmatch(info, -1) {
		replica, err := readReplicaProgress(line[1])
		if err != nil {
			return ReplicationProgress{}, err
		}
		progress.Replicas = append(progress.Replicas, replica)
	}
	return progress, nil
}

// readReplicaProgress reads one `slaveN:` line. Redis writes it as
// comma-separated `key=value` fields and has added fields to it across
// versions, so each field is read by its name rather than by its position.
func readReplicaProgress(line string) (ReplicaProgress, error) {
	fields := map[string]string{}
	for _, field := range strings.Split(line, ",") {
		if key, value, found := strings.Cut(strings.TrimSpace(field), "="); found {
			fields[key] = value
		}
	}

	offset, err := strconv.ParseInt(fields["offset"], 10, 64)
	if err != nil {
		return ReplicaProgress{}, fmt.Errorf("reading a replica's acknowledged offset from %q: %w", line, err)
	}
	return ReplicaProgress{
		Address: net.JoinHostPort(fields["ip"], fields["port"]),
		Offset:  offset,
		Syncing: fields["state"] != replicaOnline,
	}, nil
}
