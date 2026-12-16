package redisfailover

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	redisfailoverv1 "github.com/spotahome/redis-operator/api/redisfailover/v1"
	"github.com/spotahome/redis-operator/log"
	"github.com/spotahome/redis-operator/metrics"
	mRFService "github.com/spotahome/redis-operator/mocks/operator/redisfailover/service"
	"github.com/spotahome/redis-operator/service/redis"
)

// updateMetrics keeps the last value of the update gauges for each component.
type updateMetrics struct {
	metrics.Recorder
	held, stalled map[string]bool
}

func newUpdateMetrics() *updateMetrics {
	return &updateMetrics{Recorder: metrics.Dummy, held: map[string]bool{}, stalled: map[string]bool{}}
}

func (u *updateMetrics) SetUpdate(_, _, component string, held, stalled bool) {
	u.held[component] = held
	u.stalled[component] = stalled
}

// Every False answer holds the update, except InProgress, which is the pass
// that replaced a pod. Only Stalled sets the stalled gauge.
func TestRecordUpdateReadsTheAnswer(t *testing.T) {
	tests := []struct {
		status  redisfailoverv1.ConditionStatus
		reason  string
		held    bool
		stalled bool
	}{
		{redisfailoverv1.ConditionTrue, redisfailoverv1.ReasonComplete, false, false},
		{redisfailoverv1.ConditionTrue, redisfailoverv1.ReasonDisabled, false, false},
		{redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonInProgress, false, false},
		{redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonSyncing, true, false},
		{redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonStalled, true, true},
		{redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonWaitingForSentinels, true, false},
		{redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonNoAgreedMaster, true, false},
		{redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonCannotSpareOne, true, false},
	}
	for _, test := range tests {
		t.Run(test.reason, func(t *testing.T) {
			gauges := newUpdateMetrics()
			handler := NewRedisFailoverHandler(Config{}, nil, nil, nil, nil, gauges, log.Dummy)

			handler.recordUpdate(failoverAtGeneration(1), "redis", redisfailoverv1.Condition{Status: test.status, Reason: test.reason})

			assert.Equal(t, test.held, gauges.held["redis"], "held")
			assert.Equal(t, test.stalled, gauges.stalled["redis"], "stalled")
		})
	}
}

// UpdateRedisesPods sets the redis gauges from its answer, before the status
// write: here the write fails, and a stalled replica holds the next
// replacement.
func TestUpdateRedisesPodsSetsTheRedisGauges(t *testing.T) {
	gauges := newUpdateMetrics()
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Return(nil, errors.New("the server was unable to return a response in the time allotted"))
	rf := failoverAtGeneration(1)
	checker := &mRFService.RedisFailoverCheck{}
	checker.On("GetStatefulSetUpdateRevision", rf).Return("2", nil)
	checker.On("GetRedisesSlavesPods", rf).Return([]string{"rfr-test-1", "rfr-test-2"}, nil)
	checker.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Return(map[string]bool{}, nil)
	checker.On("GetPodRevisionHash", "rfr-test-1", rf).Return("1", nil)
	checker.On("GetPodRevisionHash", "rfr-test-2", rf).Return("2", nil)
	checker.On("GetRedisesMasterPod", rf).Return("rfr-test-0", nil)
	checker.On("GetPodRevisionHash", "rfr-test-0", rf).Return("2", nil)
	checker.On("GetRedisesAddresses", rf).Return(map[string]string{
		"rfr-test-0": "10.0.0.1", "rfr-test-1": "10.0.0.2", "rfr-test-2": "10.0.0.3",
	}, nil)
	checker.On("GetMasterIP", rf).Return("10.0.0.1", nil)
	checker.On("CheckRedisReplicaSync", "10.0.0.2", rf).Return(redis.ReplicaSync{Ready: true, LinkUp: true, MasterHost: "10.0.0.1", SyncAttempts: 1}, nil)
	checker.On("CheckRedisReplicaSync", "10.0.0.3", rf).Return(redis.ReplicaSync{MasterHost: "10.0.0.1", SyncAttempts: 7}, nil)
	handler := NewRedisFailoverHandler(Config{}, client, checker, &mRFService.RedisFailoverHeal{}, nil, gauges, log.Dummy)

	_, err := handler.UpdateRedisesPods(rf)

	assert.NoError(t, err)
	assert.True(t, gauges.held["redis"], "held")
	assert.True(t, gauges.stalled["redis"], "stalled")
	client.AssertCalled(t, "UpdateStatus", mock.Anything)
}

// The gauges follow the answer of the pass, not the status write. A failed
// write must not leave a gauge on a hold that has ended.
func TestTheUpdateGaugesAreSetWhenTheStatusWriteFails(t *testing.T) {
	gauges := newUpdateMetrics()
	gauges.held["sentinel"] = true
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Return(nil, errors.New("the server was unable to return a response in the time allotted"))
	handler := NewRedisFailoverHandler(Config{}, client, nil, nil, nil, gauges, log.Dummy)
	rf := failoverAtGeneration(1)
	rf.ObjectMeta = metav1.ObjectMeta{Name: "boot", Namespace: "testns", Generation: 1}
	rf.Spec.BootstrapNode = &redisfailoverv1.BootstrapSettings{Enabled: true, Host: "10.0.0.1"}

	assert.NoError(t, handler.UpdateSentinelPods(rf))

	assert.False(t, gauges.held["sentinel"], "bootstrap mode runs no Sentinels, so nothing holds them")
	assert.False(t, gauges.stalled["sentinel"])
	client.AssertCalled(t, "UpdateStatus", mock.Anything)
}
