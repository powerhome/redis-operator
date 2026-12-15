package redis

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The replies follow the Docker test of an 8.2 replica that cannot read the
// RDB v17 that an 8.12 master sends, and of an 8.12 replica of the same
// master.
func TestReplicaSyncReadsOneReply(t *testing.T) {
	tests := []struct {
		name        string
		info        string
		ready       bool
		stalled     bool
		stallKnown  bool
		masterHost  string
		syncAttempt int
	}{
		{
			name:        "in sync",
			info:        "role:slave\r\nmaster_host:10.244.3.7\r\nmaster_link_status:up\r\nmaster_sync_in_progress:0\r\nmaster_current_sync_attempts:1\r\n",
			ready:       true,
			stallKnown:  true,
			masterHost:  "10.244.3.7",
			syncAttempt: 1,
		},
		{
			name:        "a full sync in progress",
			info:        "role:slave\r\nmaster_host:10.244.3.7\r\nmaster_link_status:down\r\nmaster_sync_in_progress:1\r\nmaster_current_sync_attempts:1\r\n",
			stallKnown:  true,
			masterHost:  "10.244.3.7",
			syncAttempt: 1,
		},
		{
			name:        "a healthy reconnect",
			info:        "role:slave\r\nmaster_host:10.244.3.7\r\nmaster_link_status:down\r\nmaster_sync_in_progress:0\r\nmaster_current_sync_attempts:2\r\n",
			stallKnown:  true,
			masterHost:  "10.244.3.7",
			syncAttempt: 2,
		},
		{
			name:        "a sync that keeps failing",
			info:        "role:slave\r\nmaster_host:10.244.3.7\r\nmaster_link_status:down\r\nmaster_sync_in_progress:0\r\nmaster_current_sync_attempts:7\r\n",
			stalled:     true,
			stallKnown:  true,
			masterHost:  "10.244.3.7",
			syncAttempt: 7,
		},
		{
			name:        "a link that is up again after attempts",
			info:        "role:slave\r\nmaster_host:10.244.3.7\r\nmaster_link_status:up\r\nmaster_sync_in_progress:0\r\nmaster_current_sync_attempts:4\r\n",
			ready:       true,
			stallKnown:  true,
			masterHost:  "10.244.3.7",
			syncAttempt: 4,
		},
		{
			name:        "not yet told its master",
			info:        "role:slave\r\nmaster_host:127.0.0.1\r\nmaster_link_status:down\r\nmaster_sync_in_progress:0\r\nmaster_current_sync_attempts:9\r\n",
			stallKnown:  true,
			masterHost:  "127.0.0.1",
			syncAttempt: 9,
		},
		{
			name:        "Redis older than 8.2",
			info:        "role:slave\r\nmaster_host:10.244.3.7\r\nmaster_link_status:down\r\nmaster_sync_in_progress:0\r\n",
			masterHost:  "10.244.3.7",
			syncAttempt: -1,
		},
		{
			// A failover can promote the pod between the operator's reads.
			name:        "a master",
			info:        "role:master\r\nconnected_slaves:1\r\nslave0:ip=10.244.3.8,port=6379,state=online,offset=10,lag=0\r\n",
			syncAttempt: -1,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s := parseReplicaSync(test.info)
			assert.Equal(t, test.ready, s.Ready, "ready")
			assert.Equal(t, test.stalled, s.Stalled(), "stalled")
			assert.Equal(t, test.stallKnown, s.StallKnown(), "stall known")
			assert.Equal(t, test.masterHost, s.MasterHost)
			assert.Equal(t, test.syncAttempt, s.SyncAttempts)
		})
	}
}
