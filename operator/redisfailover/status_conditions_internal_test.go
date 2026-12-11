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
)

func statusHandler(running bool) (*RedisFailoverHandler, *mRFService.RedisFailoverClient) {
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Return(&redisfailoverv1.RedisFailover{}, nil)
	checker := &mRFService.RedisFailoverCheck{}
	checker.On("IsClusterRunning", mock.Anything).Return(running)
	return NewRedisFailoverHandler(Config{}, client, checker, nil, nil, metrics.Dummy, log.Dummy), client
}

func failoverAtGeneration(generation int64) *redisfailoverv1.RedisFailover {
	return &redisfailoverv1.RedisFailover{
		ObjectMeta: metav1.ObjectMeta{Name: "status", Namespace: "testns", Generation: generation},
	}
}

func TestReportReconcilingRecordsTheFirstGeneration(t *testing.T) {
	assert := assert.New(t)
	handler, client := statusHandler(true)
	rf := failoverAtGeneration(3)

	assert.NoError(handler.reportReconciling(rf))

	assert.Nil(rf.Status.Condition(redisfailoverv1.ConditionReady))
	assert.Equal(int64(3), rf.Status.ObservedGeneration)
	client.AssertNumberOfCalls(t, "UpdateStatus", 1)
}

func TestReportReconcilingWithdrawsReadyOnANewGeneration(t *testing.T) {
	assert := assert.New(t)
	handler, client := statusHandler(true)
	rf := failoverAtGeneration(3)
	assert.NoError(handler.reportReconciling(rf))
	assert.NoError(handler.reportRunning(rf))

	rf.Generation = 4
	assert.NoError(handler.reportReconciling(rf))

	assert.Nil(rf.Status.Condition(redisfailoverv1.ConditionReady),
		"krane waits while Ready is missing at the generation in observedGeneration")
	assert.Equal(redisfailoverv1.ConditionTrue, rf.Status.Condition(redisfailoverv1.ConditionMasterKnown).Status)
	assert.Equal(int64(4), rf.Status.ObservedGeneration)
	client.AssertNumberOfCalls(t, "UpdateStatus", 3)
}

// v5.3.0 appends Ready True, once every pod is Running, only when the last
// entry has another type, and it clears the list only on a new generation. So
// after a rollback, the list this operator writes on a new generation must not
// end in Ready, and must hold no Ready False that v5.3.0 would leave in place.
func TestReportReconcilingLeavesReadyForV5_3_0ToAppend(t *testing.T) {
	assert := assert.New(t)
	handler, _ := statusHandler(true)
	rf := failoverAtGeneration(4)
	rf.Status.ObservedGeneration = 3
	rf.Status.Conditions = []redisfailoverv1.Condition{
		{Type: redisfailoverv1.ConditionMasterKnown, Status: redisfailoverv1.ConditionTrue},
		{Type: redisfailoverv1.ConditionReady, Status: redisfailoverv1.ConditionTrue},
	}

	assert.NoError(handler.reportReconciling(rf))

	for _, c := range rf.Status.Conditions {
		assert.NotEqual(redisfailoverv1.ConditionReady, c.Type)
	}
}

func TestReportReconcilingLeavesAnAnsweredGenerationAlone(t *testing.T) {
	handler, client := statusHandler(true)
	rf := failoverAtGeneration(3)
	assert.NoError(t, handler.reportReconciling(rf))
	assert.NoError(t, handler.reportRunning(rf))

	assert.NoError(t, handler.reportReconciling(rf))

	assert.Equal(t, redisfailoverv1.ConditionTrue, rf.Status.Condition(redisfailoverv1.ConditionReady).Status)
	client.AssertNumberOfCalls(t, "UpdateStatus", 2)
}

func TestReportRunningAnswersReadyAndMasterKnownInOneWrite(t *testing.T) {
	assert := assert.New(t)
	handler, client := statusHandler(true)
	rf := failoverAtGeneration(3)
	assert.NoError(handler.reportReconciling(rf))

	assert.NoError(handler.reportRunning(rf))

	ready := rf.Status.Condition(redisfailoverv1.ConditionReady)
	assert.Equal(redisfailoverv1.ConditionTrue, ready.Status)
	assert.Equal(redisfailoverv1.ReasonRunning, ready.Reason)
	master := rf.Status.Condition(redisfailoverv1.ConditionMasterKnown)
	assert.Equal(redisfailoverv1.ConditionTrue, master.Status)
	assert.Equal(redisfailoverv1.ReasonFound, master.Reason)
	client.AssertNumberOfCalls(t, "UpdateStatus", 2)
}

func TestReportRunningNamesTheBootstrapNode(t *testing.T) {
	assert := assert.New(t)
	handler, _ := statusHandler(true)
	rf := failoverAtGeneration(1)
	rf.Spec.BootstrapNode = &redisfailoverv1.BootstrapSettings{Host: "10.0.0.1", Port: "6379", Enabled: true}

	assert.NoError(handler.reportRunning(rf))

	master := rf.Status.Condition(redisfailoverv1.ConditionMasterKnown)
	assert.Equal(redisfailoverv1.ReasonExternalMaster, master.Reason)
	assert.Equal("Replicating from 10.0.0.1:6379", master.Message)
}

func TestReportRunningWritesOnlyWhenTheStatusLacksIt(t *testing.T) {
	handler, client := statusHandler(true)
	rf := failoverAtGeneration(3)
	assert.NoError(t, handler.reportRunning(rf))

	assert.NoError(t, handler.reportRunning(rf))

	client.AssertNumberOfCalls(t, "UpdateStatus", 1)
}

// After a rollback, v5.3.0 appends a Ready
// entry to a status this operator wrote, and its CRD drops each reason and
// transition time. After the next upgrade, the first pass that finds every pod
// Running writes the status in its current shape.
func TestReportRunningRewritesAStatusAfterARollback(t *testing.T) {
	assert := assert.New(t)
	handler, client := statusHandler(true)
	rf := failoverAtGeneration(74)
	rf.Status.ObservedGeneration = 74
	rf.Status.Conditions = []redisfailoverv1.Condition{
		{Type: redisfailoverv1.ConditionReady, Status: redisfailoverv1.ConditionTrue, Message: "All pods are Running"},
		{Type: redisfailoverv1.ConditionMasterKnown, Status: redisfailoverv1.ConditionTrue, Message: "The operator found the master"},
		{Type: redisfailoverv1.ConditionReady, Status: redisfailoverv1.ConditionTrue, Message: "RedisFailover initialized successfully"},
	}

	assert.NoError(handler.reportRunning(rf))
	assert.NoError(handler.reportRunning(rf))

	assert.Len(rf.Status.Conditions, 2)
	ready := rf.Status.Condition(redisfailoverv1.ConditionReady)
	assert.Equal(redisfailoverv1.ReasonRunning, ready.Reason)
	assert.False(ready.LastTransitionTime.IsZero())
	client.AssertNumberOfCalls(t, "UpdateStatus", 1)
}

// Under the v5.3.0 CRD the API server drops each reason and
// transition time, so a status read back holds only types, statuses and
// messages. That alone must not cause a write on each pass.
func TestReportRunningLeavesAStatusWithoutReasonsAlone(t *testing.T) {
	handler, client := statusHandler(true)
	rf := failoverAtGeneration(74)
	rf.Status.ObservedGeneration = 74
	rf.Status.Conditions = []redisfailoverv1.Condition{
		{Type: redisfailoverv1.ConditionReady, Status: redisfailoverv1.ConditionTrue, Message: "All pods are Running"},
		{Type: redisfailoverv1.ConditionMasterKnown, Status: redisfailoverv1.ConditionTrue, Message: "The operator found the master"},
	}

	assert.NoError(t, handler.reportRunning(rf))

	client.AssertNumberOfCalls(t, "UpdateStatus", 0)
}

func TestReportRunningWaitsForEveryPod(t *testing.T) {
	handler, client := statusHandler(false)
	rf := failoverAtGeneration(3)
	assert.NoError(t, handler.reportReconciling(rf))

	assert.NoError(t, handler.reportRunning(rf))

	assert.Nil(t, rf.Status.Condition(redisfailoverv1.ConditionReady))
	client.AssertNumberOfCalls(t, "UpdateStatus", 1)
}

// After a hold on the master, the next pass that finds every pod Running
// turns MasterKnown True again.
func TestReportRunningClearsAMasterUnknownHold(t *testing.T) {
	handler, _ := statusHandler(true)
	rf := failoverAtGeneration(3)
	assert.NoError(t, handler.reportRunning(rf))
	handler.reportMasterUnknown(rf, errors.New("rfr-status-0 did not answer"))
	assert.Equal(t, redisfailoverv1.ConditionFalse, rf.Status.Condition(redisfailoverv1.ConditionMasterKnown).Status)

	assert.NoError(t, handler.reportRunning(rf))

	assert.Equal(t, redisfailoverv1.ConditionTrue, rf.Status.Condition(redisfailoverv1.ConditionMasterKnown).Status)
}

func TestReportRunningReturnsAFailedWrite(t *testing.T) {
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Return(nil, errors.New("refused"))
	checker := &mRFService.RedisFailoverCheck{}
	checker.On("IsClusterRunning", mock.Anything).Return(true)
	handler := NewRedisFailoverHandler(Config{}, client, checker, nil, nil, metrics.Dummy, log.Dummy)

	assert.Error(t, handler.reportRunning(failoverAtGeneration(1)))
}
