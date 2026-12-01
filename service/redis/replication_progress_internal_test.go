package redis

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Captured from `INFO replication` on redis 8.12. Redis has added fields to
// the slaveN line across versions, io-thread most recently, so each field is
// read by name and a field the operator does not know about is ignored.
const masterWithTwoLevelReplicas = "# Replication\r\n" +
	"role:master\r\n" +
	"connected_slaves:2\r\n" +
	"slave0:ip=10.244.3.7,port=6379,state=online,offset=5054,lag=0,io-thread=0\r\n" +
	"slave1:ip=10.244.2.9,port=6379,state=online,offset=5054,lag=1,io-thread=0\r\n" +
	"master_failover_state:no-failover\r\n" +
	"master_repl_offset:5054\r\n" +
	"repl_backlog_histlen:5054\r\n"

func TestReplicationProgressReadsTheMasterAndEveryReplica(t *testing.T) {
	progress, err := readReplicationProgress(masterWithTwoLevelReplicas)

	require.NoError(t, err)
	assert.EqualValues(t, 5054, progress.Offset)
	require.Len(t, progress.Replicas, 2)
	assert.Equal(t, "10.244.3.7:6379", progress.Replicas[0].Address)
	assert.EqualValues(t, 5054, progress.Replicas[0].Offset)
	assert.False(t, progress.Replicas[0].Syncing)
	assert.Equal(t, "10.244.2.9:6379", progress.Replicas[1].Address)
}

// A replica short of the master holds fewer writes than the master answered.
// The offsets are what the drain compares, so a replica reported as online
// has to keep its own number rather than the master's.
func TestReplicationProgressReadsAReplicaThatIsBehind(t *testing.T) {
	info := "role:master\r\n" +
		"slave0:ip=10.244.3.7,port=6379,state=online,offset=958,lag=0,io-thread=0\r\n" +
		"master_repl_offset:5054\r\n"

	progress, err := readReplicationProgress(info)

	require.NoError(t, err)
	assert.EqualValues(t, 5054, progress.Offset)
	require.Len(t, progress.Replicas, 1)
	assert.EqualValues(t, 958, progress.Replicas[0].Offset)
	assert.False(t, progress.Replicas[0].Syncing)
}

// Captured while a replica was taking its first copy of the dataset. It
// reports offset 0, which on a master that has answered nothing yet reads as
// level with it, so the state is what tells the two apart.
func TestReplicationProgressReadsAReplicaTakingItsFirstCopy(t *testing.T) {
	tests := []struct {
		name  string
		state string
	}{
		{name: "waiting for the copy to start", state: "wait_bgsave"},
		{name: "taking the copy", state: "send_bulk"},
		{name: "holding the stream", state: "online"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			info := "role:master\r\nslave0:ip=127.0.0.1,port=17202,state=" + test.state +
				",offset=0,lag=0,io-thread=0\r\nmaster_repl_offset:0\r\n"

			progress, err := readReplicationProgress(info)

			require.NoError(t, err)
			require.Len(t, progress.Replicas, 1)
			assert.Equal(t, test.state != "online", progress.Replicas[0].Syncing)
		})
	}
}

func TestReplicationProgressReadsAMasterWithNoReplica(t *testing.T) {
	info := "role:master\r\nconnected_slaves:0\r\nmaster_repl_offset:0\r\n"

	progress, err := readReplicationProgress(info)

	require.NoError(t, err)
	assert.Empty(t, progress.Replicas)
}

// A reply the operator cannot read has to be an error. A zero offset reads as
// a replica that holds nothing, or as a master with nothing for a replica to
// catch up to, and the second would hand the master over on no evidence.
func TestReplicationProgressRefusesAReplyItCannotRead(t *testing.T) {
	tests := []struct {
		name string
		info string
	}{
		{
			name: "a reply with no offset at all",
			info: "role:master\r\nconnected_slaves:0\r\n",
		},
		{
			name: "a replica line with no offset",
			info: "role:master\r\nslave0:ip=10.244.3.7,port=6379,state=online\r\nmaster_repl_offset:5054\r\n",
		},
		{
			name: "a replica offset that is not a number",
			info: "role:master\r\nslave0:ip=10.244.3.7,port=6379,state=online,offset=soon\r\nmaster_repl_offset:5054\r\n",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := readReplicationProgress(test.info)

			assert.Error(t, err)
		})
	}
}
