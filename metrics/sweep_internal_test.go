package metrics

import (
	"fmt"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// markResourceStale makes the sweep treat a failover as gone, the way deleting
// one does: nothing updates its tracker entry again. RecordRedisCheck and
// RecordSentinelCheck write that entry under the failover's own name, on every
// pass and on both the healthy and the unhealthy branch.
func markResourceStale(namespace, kind, name string) {
	mutex.Lock()
	defer mutex.Unlock()
	resourceMetricLastUpdated[fmt.Sprintf("%v/%v/%v", namespace, kind, name)] =
		time.Now().Add(-2 * metricsGCIntervalMinutes * time.Minute)
}

func seriesOf(t *testing.T, reg *prometheus.Registry, name string) int {
	t.Helper()
	families, err := reg.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() == name {
			return len(family.GetMetric())
		}
	}
	return 0
}

func TestTheSweepTakesEveryCountOfAFailoverThatIsGone(t *testing.T) {
	assert := assert.New(t)

	reg := prometheus.NewRegistry()
	rec := NewRecorder("swept", reg)

	rec.SetReplicaCountUnsupported("ns", "gone", "redis")
	rec.SetReplicaCountOK("ns", "gone", "sentinel")
	rec.SetReplicaCountOK("ns", "stays", "redis")
	rec.SetClusterOK("ns", "gone")
	rec.SetUpdate("ns", "gone", "redis", true, true)
	rec.SetUpdate("ns", "gone", "sentinel", false, false)
	rec.SetUpdate("ns", "stays", "redis", false, false)

	require.Equal(t, 3, seriesOf(t, reg, "swept_controller_replica_count_ok"),
		"the three series the sweep is about")
	require.Equal(t, 3, seriesOf(t, reg, "swept_controller_update_held"))

	markResourceStale("ns", "redisfailover", "gone")
	sweepStaleMetrics()

	assert.Equal(1, seriesOf(t, reg, "swept_controller_replica_count_ok"),
		"a count left behind reads 0 for a component that no longer exists, and an alert on it never stops")
	assert.Equal(0, seriesOf(t, reg, "swept_controller_cluster_ok"),
		"the sweep already took this one, which is how the gap was found")
	// These gauges are labelled with resource, not name. The sweep renames
	// that label in place, so a gauge swept after the rename keeps its series.
	assert.Equal(1, seriesOf(t, reg, "swept_controller_update_held"),
		"a held update left behind pages for a failover that no longer exists")
	assert.Equal(1, seriesOf(t, reg, "swept_controller_update_stalled"))
}

// Deleting a failover takes its update gauges with it, under the resource
// label they carry.
func TestDeleteClusterTakesTheUpdateGauges(t *testing.T) {
	reg := prometheus.NewRegistry()
	rec := NewRecorder("deleted", reg)
	rec.SetUpdate("ns", "gone", "redis", true, true)
	rec.SetUpdate("ns", "stays", "redis", true, false)

	rec.DeleteCluster("ns", "gone")

	assert.Equal(t, 1, seriesOf(t, reg, "deleted_controller_update_held"))
	assert.Equal(t, 1, seriesOf(t, reg, "deleted_controller_update_stalled"))
}
