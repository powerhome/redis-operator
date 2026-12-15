package redisfailover_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"

	redisfailoverv1 "github.com/spotahome/redis-operator/api/redisfailover/v1"
	"github.com/spotahome/redis-operator/log"
	"github.com/spotahome/redis-operator/metrics"
	mRFService "github.com/spotahome/redis-operator/mocks/operator/redisfailover/service"
	mK8SService "github.com/spotahome/redis-operator/mocks/service/k8s"
	rfOperator "github.com/spotahome/redis-operator/operator/redisfailover"
)

// Three Sentinels with one on an old pod template. Taking it away leaves two,
// which is the quorum, so it goes.
func TestAStaleSentinelIsReplacedWhenTheRestCanAgreeAFailover(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF(false, false)
	rf.Spec.Sentinel.Replicas = 3
	rf.Spec.Redis.Port = 6379
	stale := "rfs-test-1"

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetSentinelSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetSentinelsPods", rf).Once().Return([]string{"rfs-test-0", stale, "rfs-test-2"}, nil)
	mrfc.On("GetPodRevisionHash", "rfs-test-0", rf).Once().Return("2", nil)
	mrfc.On("GetPodRevisionHash", stale, rf).Once().Return("1", nil)
	mrfc.On("GetSentinelsAddresses", rf).Once().Return(map[string]string{"rfs-test-0": "1.1.1.1", "rfs-test-1": "1.1.1.2", "rfs-test-2": "1.1.1.3"}, nil)
	mrfc.On("GetMasterIP", rf).Once().Return("2.2.2.2", nil)
	mrfc.On("CheckSentinelMonitor", "1.1.1.1", "26379", "2.2.2.2", "6379").Once().Return(nil)
	mrfc.On("CheckSentinelMonitor", "1.1.1.2", "26379", "2.2.2.2", "6379").Once().Return(nil)
	mrfc.On("CheckSentinelMonitor", "1.1.1.3", "26379", "2.2.2.2", "6379").Once().Return(nil)
	mrfc.On("CheckSentinelsCanSpareOne", rf, int32(3), int32(1)).Once().Return(nil)

	mrfh := &mRFService.RedisFailoverHeal{}
	mrfh.On("DeletePod", stale, rf).Once().Return(nil)

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), statusWritingClient(), mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	assert.NoError(handler.UpdateSentinelPods(rf))
	assert.Equal(redisfailoverv1.ReasonInProgress, sentinelUpdatedReason(rf))

	mrfc.AssertExpectations(t)
	mrfh.AssertExpectations(t)
	// One at a time: the third pod is never even read.
	mrfc.AssertNotCalled(t, "GetPodRevisionHash", "rfs-test-2", rf)
}

// The Sentinels that remain could not agree a failover, so the stale pod stays
// and the operator says which Sentinel it is waiting on.
func TestAStaleSentinelIsHeldBackWhenTheRestCannot(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF(false, false)
	rf.Spec.Sentinel.Replicas = 3
	rf.Spec.Redis.Port = 6379
	stale := "rfs-test-1"

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetSentinelSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetSentinelsPods", rf).Once().Return([]string{stale}, nil)
	mrfc.On("GetPodRevisionHash", stale, rf).Once().Return("1", nil)
	mrfc.On("GetSentinelsAddresses", rf).Once().Return(map[string]string{"rfs-test-0": "1.1.1.1", "rfs-test-1": "1.1.1.2", "rfs-test-2": "1.1.1.3"}, nil)
	mrfc.On("GetMasterIP", rf).Once().Return("2.2.2.2", nil)
	mrfc.On("CheckSentinelMonitor", "1.1.1.1", "26379", "2.2.2.2", "6379").Once().Return(nil)
	mrfc.On("CheckSentinelMonitor", "1.1.1.2", "26379", "2.2.2.2", "6379").Once().Return(nil)
	mrfc.On("CheckSentinelMonitor", "1.1.1.3", "26379", "2.2.2.2", "6379").Once().
		Return(errors.New("sentinel monitoring 127.0.0.1:6379 instead 2.2.2.2:6379"))
	mrfc.On("CheckSentinelsCanSpareOne", rf, int32(2), int32(1)).Once().
		Return(errors.New("2 of 3 sentinels report the master, and 2 must remain to agree a failover"))

	mrfh := &mRFService.RedisFailoverHeal{}

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), statusWritingClient(), mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	assert.NoError(handler.UpdateSentinelPods(rf))
	assert.Equal(redisfailoverv1.ReasonCannotSpareOne, sentinelUpdatedReason(rf))

	mrfh.AssertNotCalled(t, "DeletePod", stale, rf)
	mrfc.AssertExpectations(t)
}

// Every Sentinel already runs the current template, so nothing is disturbed and
// the question is never asked.
func TestNoSentinelIsReplacedWhenEveryRevisionMatches(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF(false, false)
	rf.Spec.Sentinel.Replicas = 3
	rf.Spec.Redis.Port = 6379

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetSentinelSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetSentinelsPods", rf).Once().Return([]string{"rfs-test-0", "rfs-test-1"}, nil)
	mrfc.On("GetPodRevisionHash", "rfs-test-0", rf).Once().Return("2", nil)
	mrfc.On("GetPodRevisionHash", "rfs-test-1", rf).Once().Return("2", nil)

	mrfh := &mRFService.RedisFailoverHeal{}

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), statusWritingClient(), mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	assert.NoError(handler.UpdateSentinelPods(rf))
	assert.Equal(redisfailoverv1.ReasonComplete, sentinelUpdatedReason(rf))

	mrfc.AssertNotCalled(t, "CheckSentinelsCanSpareOne", rf, int32(3), int32(1))
	mrfc.AssertNotCalled(t, "GetSentinelsIPs", rf)
	mrfc.AssertNotCalled(t, "GetMasterIP", rf)
	mrfh.AssertNotCalled(t, "DeletePod", "rfs-test-0", rf)
	mrfc.AssertExpectations(t)
}

// The checks and heals stop as soon as the number of Sentinels disagrees with
// the spec, and a Sentinel on an old pod template can be why it disagrees. A
// replacement that only ran when the count already agreed would wait on a
// condition that replacing the pod is what resolves.
func TestAStaleSentinelIsStillReplacedWhileTheCountDisagreesWithTheSpec(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF(false, false)
	rf.Spec.Sentinel.Replicas = 3
	rf.Spec.Redis.Port = 6379
	stale := "rfs-test-1"

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("IsRedisRunning", rf).Once().Return(true)
	mrfc.On("IsSentinelRunning", rf).Once().Return(false)

	mrfc.On("GetSentinelSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetSentinelsPods", rf).Once().Return([]string{"rfs-test-0", stale}, nil)
	mrfc.On("GetPodRevisionHash", "rfs-test-0", rf).Once().Return("2", nil)
	mrfc.On("GetPodRevisionHash", stale, rf).Once().Return("1", nil)
	mrfc.On("GetSentinelsAddresses", rf).Once().Return(map[string]string{"rfs-test-0": "1.1.1.1", "rfs-test-1": "1.1.1.2", "rfs-test-2": "1.1.1.3"}, nil)
	mrfc.On("GetMasterIP", rf).Once().Return("2.2.2.2", nil)
	mrfc.On("CheckSentinelMonitor", "1.1.1.1", "26379", "2.2.2.2", "6379").Once().Return(nil)
	mrfc.On("CheckSentinelMonitor", "1.1.1.2", "26379", "2.2.2.2", "6379").Once().Return(nil)
	mrfc.On("CheckSentinelMonitor", "1.1.1.3", "26379", "2.2.2.2", "6379").Once().Return(nil)
	mrfc.On("CheckSentinelsCanSpareOne", rf, int32(3), int32(1)).Once().Return(nil)

	mrfh := &mRFService.RedisFailoverHeal{}
	mrfh.On("DeletePod", stale, rf).Once().Return(nil)

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), statusWritingClient(), mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	assert.NoError(handler.CheckAndHeal(rf))

	mrfc.AssertExpectations(t)
	mrfh.AssertExpectations(t)
}

// A bootstrapping failover's Sentinels watch the external node, so that is what
// they are counted against. The adjacent call in `checkAndHealBootstrapMode`
// reads the host where the Sentinel port belongs, which this must not copy.
func TestABootstrappingFailoverCountsAgainstItsExternalNode(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF(false, true)
	rf.Spec.BootstrapNode.AllowSentinels = true
	rf.Spec.Sentinel.Replicas = 3
	rf.Spec.Redis.Port = 6379
	stale := "rfs-test-1"

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetSentinelSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetSentinelsPods", rf).Once().Return([]string{stale}, nil)
	mrfc.On("GetPodRevisionHash", stale, rf).Once().Return("1", nil)
	mrfc.On("GetSentinelsAddresses", rf).Once().Return(map[string]string{"rfs-test-0": "1.1.1.1", "rfs-test-1": "1.1.1.2", "rfs-test-2": "1.1.1.3"}, nil)
	// The external node, at the Sentinel port, in that order.
	mrfc.On("CheckSentinelMonitor", "1.1.1.1", "26379", "127.0.0.1", "6379").Once().Return(nil)
	mrfc.On("CheckSentinelMonitor", "1.1.1.2", "26379", "127.0.0.1", "6379").Once().Return(nil)
	mrfc.On("CheckSentinelMonitor", "1.1.1.3", "26379", "127.0.0.1", "6379").Once().Return(nil)
	mrfc.On("CheckSentinelsCanSpareOne", rf, int32(3), int32(1)).Once().Return(nil)

	mrfh := &mRFService.RedisFailoverHeal{}
	mrfh.On("DeletePod", stale, rf).Once().Return(nil)

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), statusWritingClient(), mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	assert.NoError(handler.UpdateSentinelPods(rf))

	// Nothing asks the failover's own Redis instances which of them leads,
	// because while bootstrapping none of them does.
	mrfc.AssertNotCalled(t, "GetMasterIP", rf)
	mrfc.AssertExpectations(t)
	mrfh.AssertExpectations(t)
}

// Between masters there is nothing to compare the Sentinels against. The pod
// stays and the pass reports nothing wrong, because nothing is.
func TestNoMasterToCompareAgainstHoldsTheStalePod(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF(false, false)
	rf.Spec.Sentinel.Replicas = 3
	stale := "rfs-test-1"

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetSentinelSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetSentinelsPods", rf).Once().Return([]string{stale}, nil)
	mrfc.On("GetPodRevisionHash", stale, rf).Once().Return("1", nil)
	mrfc.On("GetMasterIP", rf).Once().Return("", errors.New("number of redis nodes known as master is different than 1"))

	mrfh := &mRFService.RedisFailoverHeal{}

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), statusWritingClient(), mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	assert.NoError(handler.UpdateSentinelPods(rf))
	assert.Equal(redisfailoverv1.ReasonNoAgreedMaster, sentinelUpdatedReason(rf))
	// The error text can change on each pass, so the message leaves it out.
	assert.Equal("Holding rfs-test-1: the operator cannot find the master to compare the Sentinels with", rf.Status.Condition(redisfailoverv1.ConditionSentinelUpdated).Message)

	mrfh.AssertNotCalled(t, "DeletePod", stale, rf)
	mrfc.AssertNotCalled(t, "CheckSentinelsCanSpareOne", rf, int32(0), int32(0))
}

// A read that fails is not the Sentinels disagreeing. Reported, so a pass that
// could not see the failover does not read as one that found it healthy.
func TestAFailedSentinelReadIsReported(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF(false, false)
	rf.Spec.Sentinel.Replicas = 3
	stale := "rfs-test-1"

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetSentinelSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetSentinelsPods", rf).Once().Return([]string{stale}, nil)
	mrfc.On("GetPodRevisionHash", stale, rf).Once().Return("1", nil)
	mrfc.On("GetMasterIP", rf).Once().Return("2.2.2.2", nil)
	mrfc.On("GetSentinelsAddresses", rf).Once().Return(map[string]string{}, errors.New("connection refused"))

	mrfh := &mRFService.RedisFailoverHeal{}

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), statusWritingClient(), mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	assert.EqualError(handler.UpdateSentinelPods(rf), "connection refused")

	mrfh.AssertNotCalled(t, "DeletePod", stale, rf)
}

func TestAStaleSentinelThatIsAlreadyDownIsStillReplaced(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF(false, false)
	rf.Spec.Sentinel.Replicas = 3
	rf.Spec.Redis.Port = 6379
	stale := "rfs-test-1"

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetSentinelSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetSentinelsPods", rf).Once().Return([]string{"rfs-test-0", stale, "rfs-test-2"}, nil)
	mrfc.On("GetPodRevisionHash", "rfs-test-0", rf).Once().Return("2", nil)
	mrfc.On("GetPodRevisionHash", stale, rf).Once().Return("1", nil)
	mrfc.On("GetMasterIP", rf).Once().Return("2.2.2.2", nil)
	// The stale pod is not running, so it has no address and casts no vote.
	mrfc.On("GetSentinelsAddresses", rf).Once().
		Return(map[string]string{"rfs-test-0": "1.1.1.1", "rfs-test-2": "1.1.1.3"}, nil)
	mrfc.On("CheckSentinelMonitor", "1.1.1.1", "26379", "2.2.2.2", "6379").Once().Return(nil)
	mrfc.On("CheckSentinelMonitor", "1.1.1.3", "26379", "2.2.2.2", "6379").Once().Return(nil)
	mrfc.On("CheckSentinelsCanSpareOne", rf, int32(2), int32(0)).Once().Return(nil)

	mrfh := &mRFService.RedisFailoverHeal{}
	mrfh.On("DeletePod", stale, rf).Once().Return(nil)

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), statusWritingClient(), mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	assert.NoError(handler.UpdateSentinelPods(rf))

	mrfc.AssertExpectations(t)
	mrfh.AssertExpectations(t)
}

// The contract is that both run and the heal's failure is what gets reported.
// Whether this particular replacement proceeds is the gate's business, covered
// by its own tests; what matters here is that the replacement was reached.
func TestAFailedHealStillReachesTheReplacement(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF(false, false)
	rf.Spec.Sentinel.Replicas = 3
	unreachable := errors.New("dial tcp 10.0.0.1:6380: connect: connection refused")

	mrfs := statusWritingClient()
	mrfs.On("UpdateStatus", rf).Maybe().Return(rf, nil)

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("IsRedisRunning", rf).Once().Return(true)
	mrfc.On("IsSentinelRunning", rf).Once().Return(true)
	mrfc.On("GetNumberMasters", rf).Once().Return(0, unreachable)
	mrfc.On("GetSentinelSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetSentinelsPods", rf).Once().Return([]string{}, nil)

	mrfh := &mRFService.RedisFailoverHeal{}

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), mrfs, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	assert.Error(handler.CheckAndHeal(rf))
	mrfc.AssertCalled(t, "GetSentinelSetUpdateRevision", rf)
	mrfc.AssertCalled(t, "GetSentinelsPods", rf)
}

// Bootstrap mode runs no Sentinels unless allowSentinels is set. The
// condition says so, so an empty column means only that the operator has not
// answered yet.
func TestSentinelUpdatedSaysWhenNoSentinelsRun(t *testing.T) {
	rf := generateRF(false, true)
	rf.Spec.BootstrapNode.AllowSentinels = false
	mrfc := &mRFService.RedisFailoverCheck{}

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), statusWritingClient(), mrfc, &mRFService.RedisFailoverHeal{}, &mK8SService.Services{}, metrics.Dummy, log.Dummy)
	assert.NoError(t, handler.UpdateSentinelPods(rf))

	assert.Equal(t, redisfailoverv1.ReasonDisabled, sentinelUpdatedReason(rf))
	assert.Equal(t, redisfailoverv1.ConditionTrue, rf.Status.Condition(redisfailoverv1.ConditionSentinelUpdated).Status)
	mrfc.AssertNotCalled(t, "GetSentinelsPods", rf)
}

func sentinelUpdatedReason(rf *redisfailoverv1.RedisFailover) string {
	if c := rf.Status.Condition(redisfailoverv1.ConditionSentinelUpdated); c != nil {
		return c.Reason
	}
	return ""
}
