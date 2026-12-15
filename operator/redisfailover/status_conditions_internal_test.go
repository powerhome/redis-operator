package redisfailover

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	redisfailoverv1 "github.com/spotahome/redis-operator/api/redisfailover/v1"
	"github.com/spotahome/redis-operator/log"
	"github.com/spotahome/redis-operator/metrics"
	mRFService "github.com/spotahome/redis-operator/mocks/operator/redisfailover/service"
	"github.com/spotahome/redis-operator/service/redis"
)

func statusHandler(running bool) (*RedisFailoverHandler, *mRFService.RedisFailoverClient) {
	return statusHandlerWith(Config{}, running)
}

func statusHandlerWith(config Config, running bool) (*RedisFailoverHandler, *mRFService.RedisFailoverClient) {
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Return(&redisfailoverv1.RedisFailover{}, nil)
	checker := &mRFService.RedisFailoverCheck{}
	checker.On("IsClusterRunning", mock.Anything).Return(running)
	return NewRedisFailoverHandler(config, client, checker, nil, nil, metrics.Dummy, log.Dummy), client
}

// recordingLogger keeps the lines logged at Info and Warn.
type recordingLogger struct {
	log.DummyLogger
	info, warn []string
}

func (l *recordingLogger) Infof(format string, args ...interface{}) {
	l.info = append(l.info, fmt.Sprintf(format, args...))
}

func (l *recordingLogger) Warningf(format string, args ...interface{}) {
	l.warn = append(l.warn, fmt.Sprintf(format, args...))
}

func (l *recordingLogger) WithField(string, interface{}) log.Logger { return l }

func failoverAtGeneration(generation int64) *redisfailoverv1.RedisFailover {
	return &redisfailoverv1.RedisFailover{
		ObjectMeta: metav1.ObjectMeta{Name: "status", Namespace: "testns", Generation: generation},
	}
}

// Handle gets the informer's cached object. When a status write fails with an
// error other than a conflict, no watch event replaces that object. If Handle
// changed it, the next pass would find the change there and not write it.
func TestHandleLeavesTheCachedObjectAloneWhenAWriteFails(t *testing.T) {
	assert := assert.New(t)
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Return(nil, errors.New("the server was unable to return a response in the time allotted"))
	handler := NewRedisFailoverHandler(Config{}, client, &mRFService.RedisFailoverCheck{}, nil, nil, metrics.Dummy, log.Dummy)
	cached := failoverAtGeneration(4)
	cached.Status.ObservedGeneration = 3
	// Handle stops at validation, after the write.
	cached.Name = strings.Repeat("x", 49)

	assert.Error(handler.Handle(context.TODO(), cached))
	require.Equal(t, int64(3), cached.Status.ObservedGeneration, "the failed write changed the cached object")

	// The next pass finds the generation not yet written, and writes it again.
	assert.Error(handler.Handle(context.TODO(), cached))
	client.AssertNumberOfCalls(t, "UpdateStatus", 2)
}

// A write that succeeds goes into the cached object at once. The next pass
// starts from it. If it started from the version before the write, it would
// write the change again and lose a conflict, and a change it found would be
// neither written nor logged.
func TestHandlePutsASuccessfulWriteInTheCachedObject(t *testing.T) {
	assert := assert.New(t)
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Return(&redisfailoverv1.RedisFailover{
		ObjectMeta: metav1.ObjectMeta{ResourceVersion: "8"},
	}, nil)
	handler := NewRedisFailoverHandler(Config{}, client, &mRFService.RedisFailoverCheck{}, nil, nil, metrics.Dummy, log.Dummy)
	cached := failoverAtGeneration(4)
	cached.ResourceVersion = "7"
	cached.Status.ObservedGeneration = 3
	// Handle stops at validation, right after its first write.
	cached.Name = strings.Repeat("x", 49)

	assert.Error(handler.Handle(context.TODO(), cached))

	assert.Equal("8", cached.ResourceVersion)
	assert.Equal(int64(4), cached.Status.ObservedGeneration)
	client.AssertNumberOfCalls(t, "UpdateStatus", 1)
}

// A status write that fails does not stop the pass. While status writes
// fail, the operator still replaces pods and heals the failover, and the next
// pass writes the status again.
func TestAFailedStatusWriteDoesNotStopThePass(t *testing.T) {
	tests := []struct {
		name   string
		cached func() *redisfailoverv1.RedisFailover
	}{
		{
			name: "the new generation",
			cached: func() *redisfailoverv1.RedisFailover {
				rf := failoverWithCounts(3, 3)
				rf.Generation = 4
				rf.Status.ObservedGeneration = 3
				return rf
			},
		},
		{
			name: "the replica count warnings",
			cached: func() *redisfailoverv1.RedisFailover {
				rf := failoverWithCounts(1, 2)
				rf.Generation = 4
				rf.Status.ObservedGeneration = 4
				return rf
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := &mRFService.RedisFailoverClient{}
			client.On("UpdateStatus", mock.Anything).Return(nil, errors.New("admission webhook denied the request"))
			client.On("EnsureRedisService", mock.Anything, mock.Anything, mock.Anything).Return(errors.New("the pass reached Ensure"))
			handler := NewRedisFailoverHandler(Config{}, client, &mRFService.RedisFailoverCheck{}, nil, nil, metrics.Dummy, log.Dummy)

			err := handler.Handle(context.TODO(), test.cached())

			assert.EqualError(t, err, "the pass reached Ensure")
			client.AssertNumberOfCalls(t, "UpdateStatus", 1)
		})
	}
}

// A conflict means that the pass holds an older object than the API server,
// and its spec can be older too. The pass stops before it applies anything.
func TestAConflictOnTheNewGenerationStopsThePass(t *testing.T) {
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Return(nil, apierrors.NewConflict(
		schema.GroupResource{Group: "databases.spotahome.com", Resource: "redisfailovers"},
		"counted", errors.New("the object has been modified")))
	client.On("EnsureRedisService", mock.Anything, mock.Anything, mock.Anything).Return(errors.New("the pass reached Ensure"))
	handler := NewRedisFailoverHandler(Config{}, client, &mRFService.RedisFailoverCheck{}, nil, nil, metrics.Dummy, log.Dummy)
	rf := failoverWithCounts(3, 3)
	rf.Generation = 4
	rf.Status.ObservedGeneration = 3

	err := handler.Handle(context.TODO(), rf)

	assert.True(t, apierrors.IsConflict(err), "got %v", err)
	client.AssertNotCalled(t, "EnsureRedisService", mock.Anything, mock.Anything, mock.Anything)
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

// v5.3.0 writes each condition without a reason. After a rollback and an
// upgrade back, under a CRD that keeps reasons, the first pass that finds
// every pod Running fills them in.
func TestReportRunningFillsInTheReasonsAfterARollback(t *testing.T) {
	assert := assert.New(t)
	handler, client := statusHandlerWith(Config{ConditionsKeepReason: true}, true)
	rf := failoverAtGeneration(74)
	rf.Status.ObservedGeneration = 74
	rf.Status.Conditions = []redisfailoverv1.Condition{
		{Type: redisfailoverv1.ConditionReady, Status: redisfailoverv1.ConditionTrue, Message: "All pods are Running"},
		{Type: redisfailoverv1.ConditionMasterKnown, Status: redisfailoverv1.ConditionTrue, Message: "The operator found the master"},
	}

	assert.NoError(handler.reportRunning(rf))
	assert.NoError(handler.reportRunning(rf))

	assert.Equal(redisfailoverv1.ReasonRunning, rf.Status.Condition(redisfailoverv1.ConditionReady).Reason)
	assert.Equal(redisfailoverv1.ReasonFound, rf.Status.Condition(redisfailoverv1.ConditionMasterKnown).Reason)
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

func TestSetConditionsLogsEachChangeOnce(t *testing.T) {
	assert := assert.New(t)
	logger := &recordingLogger{}
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Return(&redisfailoverv1.RedisFailover{}, nil)
	handler := NewRedisFailoverHandler(Config{ConditionsKeepReason: true}, client, nil, nil, nil, metrics.Dummy, logger)
	rf := failoverAtGeneration(1)
	unknown := redisfailoverv1.Condition{
		Type:    redisfailoverv1.ConditionMasterKnown,
		Status:  redisfailoverv1.ConditionFalse,
		Reason:  redisfailoverv1.ReasonNodeNotInspected,
		Message: "rfr-status-0 did not answer",
	}

	assert.NoError(handler.setConditions(rf, unknown))
	assert.NoError(handler.setConditions(rf, unknown))
	assert.NoError(handler.setConditions(rf, masterKnown(rf, 1)))
	assert.NoError(handler.setConditions(rf, masterKnown(rf, 1)))

	assert.Equal([]string{"MasterKnown is False (NodeNotInspected): rfr-status-0 did not answer"}, logger.warn)
	assert.Equal([]string{"MasterKnown is True (Found): The operator found the master"}, logger.info)
	client.AssertNumberOfCalls(t, "UpdateStatus", 2)
}

// A pass that starts from an older copy of the RedisFailover loses its write
// to a conflict. The change it saw was already written and logged, so it logs
// nothing.
func TestSetConditionsLogsNothingWhenTheWriteFails(t *testing.T) {
	assert := assert.New(t)
	logger := &recordingLogger{}
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Return(nil, errors.New("the object has been modified"))
	handler := NewRedisFailoverHandler(Config{ConditionsKeepReason: true}, client, nil, nil, nil, metrics.Dummy, logger)
	rf := failoverAtGeneration(1)

	assert.Error(handler.setConditions(rf, masterKnown(rf, 1)))

	assert.Empty(logger.info)
	assert.Empty(logger.warn)
}

// A write that fails leaves the change out of the cached object. The next
// pass finds the change not written, and writes and logs it.
func TestSetConditionsWritesAndLogsAgainAfterAFailedWrite(t *testing.T) {
	assert := assert.New(t)
	logger := &recordingLogger{}
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Once().Return(nil, errors.New("the server was unable to return a response in the time allotted"))
	client.On("UpdateStatus", mock.Anything).Once().Return(&redisfailoverv1.RedisFailover{}, nil)
	handler := NewRedisFailoverHandler(Config{ConditionsKeepReason: true}, client, nil, nil, nil, metrics.Dummy, logger)
	rf := failoverAtGeneration(1)

	assert.Error(handler.setConditions(rf, masterKnown(rf, 1)))
	assert.Nil(rf.Status.Condition(redisfailoverv1.ConditionMasterKnown))

	assert.NoError(handler.setConditions(rf, masterKnown(rf, 1)))
	assert.NotNil(rf.Status.Condition(redisfailoverv1.ConditionMasterKnown))
	assert.Equal([]string{"MasterKnown is True (Found): The operator found the master"}, logger.info)
	client.AssertNumberOfCalls(t, "UpdateStatus", 2)
}

func conflictError() error {
	return apierrors.NewConflict(
		schema.GroupResource{Group: "databases.spotahome.com", Resource: "redisfailovers"},
		"status", errors.New("the object has been modified"))
}

func replacingTheMaster() redisfailoverv1.Condition {
	return redisfailoverv1.Condition{
		Type:               redisfailoverv1.ConditionRedisUpdated,
		Status:             redisfailoverv1.ConditionFalse,
		ObservedGeneration: 1,
		Reason:             redisfailoverv1.ReasonInProgress,
		Message:            "Replacing the master rfr-redis-0",
	}
}

// The pass holds a version from before the operator's own last write: the
// API server already has Ready True, and the pass does not. Its write loses a
// conflict. It reads the RedisFailover again and writes once more, keeps
// Ready True, and logs the change once.
func TestAConditionWriteThatLosesAConflictIsWrittenAgainstTheServerStatus(t *testing.T) {
	assert := assert.New(t)
	logger := &recordingLogger{}
	rf := failoverAtGeneration(1)
	rf.ResourceVersion = "7"
	latest := rf.DeepCopy()
	latest.ResourceVersion = "8"
	latest.Status.SetCondition(redisfailoverv1.Condition{
		Type: redisfailoverv1.ConditionReady, Status: redisfailoverv1.ConditionTrue, ObservedGeneration: 1,
		Reason: redisfailoverv1.ReasonRunning, Message: "All pods are Running",
	}, metav1.Now())

	var sent *redisfailoverv1.RedisFailover
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Once().Return(nil, conflictError())
	client.On("UpdateStatus", mock.Anything).Once().Run(func(args mock.Arguments) {
		sent = args.Get(0).(*redisfailoverv1.RedisFailover).DeepCopy()
	}).Return(&redisfailoverv1.RedisFailover{ObjectMeta: metav1.ObjectMeta{ResourceVersion: "9"}}, nil)
	client.On("GetRedisFailover", "testns", "status").Once().Return(latest, nil)
	handler := NewRedisFailoverHandler(Config{ConditionsKeepReason: true}, client, nil, nil, nil, metrics.Dummy, logger)

	assert.NoError(handler.setConditions(rf, replacingTheMaster()))

	require.NotNil(t, sent)
	assert.Equal("8", sent.ResourceVersion)
	assert.NotNil(sent.Status.Condition(redisfailoverv1.ConditionReady), "the retry undid the write the pass was missing")
	assert.Equal(redisfailoverv1.ReasonInProgress, sent.Status.Condition(redisfailoverv1.ConditionRedisUpdated).Reason)
	assert.Equal([]string{"RedisUpdated is False (InProgress): Replacing the master rfr-redis-0"}, logger.warn)
	assert.Equal("9", rf.ResourceVersion)
}

// A second conflict ends the attempt. The change is neither written nor
// logged, and the next pass finds it missing.
func TestAConditionWriteGivesUpAfterASecondConflict(t *testing.T) {
	assert := assert.New(t)
	logger := &recordingLogger{}
	rf := failoverAtGeneration(1)
	rf.ResourceVersion = "7"
	latest := rf.DeepCopy()
	latest.ResourceVersion = "8"
	latest.Status.SetCondition(redisfailoverv1.Condition{
		Type: redisfailoverv1.ConditionReady, Status: redisfailoverv1.ConditionTrue, ObservedGeneration: 1,
		Reason: redisfailoverv1.ReasonRunning, Message: "All pods are Running",
	}, metav1.Now())
	var sent []*redisfailoverv1.RedisFailover
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Run(func(args mock.Arguments) {
		sent = append(sent, args.Get(0).(*redisfailoverv1.RedisFailover).DeepCopy())
	}).Return(nil, conflictError())
	client.On("GetRedisFailover", "testns", "status").Return(latest, nil)
	handler := NewRedisFailoverHandler(Config{ConditionsKeepReason: true}, client, nil, nil, nil, metrics.Dummy, logger)

	assert.True(apierrors.IsConflict(handler.setConditions(rf, replacingTheMaster())))

	require.Len(t, sent, 2)
	assert.Equal("7", sent[0].ResourceVersion)
	assert.Equal("8", sent[1].ResourceVersion, "the second try did not carry the API server's version")
	assert.NotNil(sent[1].Status.Condition(redisfailoverv1.ConditionReady), "the second try did not start from the API server's status")
	assert.Empty(logger.warn)
	assert.Nil(rf.Status.Condition(redisfailoverv1.ConditionRedisUpdated))
	client.AssertNumberOfCalls(t, "GetRedisFailover", 1)
}

// When the API server holds a newer generation, the spec of the pass is
// older than the API server's. The write is not tried again, and the next
// pass, which the new spec has already queued, writes the status.
func TestAConditionWriteIsNotTriedAgainForANewerGeneration(t *testing.T) {
	assert := assert.New(t)
	logger := &recordingLogger{}
	rf := failoverAtGeneration(1)
	rf.ResourceVersion = "7"
	latest := failoverAtGeneration(2)
	latest.ResourceVersion = "8"
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Once().Return(nil, conflictError())
	client.On("GetRedisFailover", "testns", "status").Once().Return(latest, nil)
	handler := NewRedisFailoverHandler(Config{ConditionsKeepReason: true}, client, nil, nil, nil, metrics.Dummy, logger)

	assert.True(apierrors.IsConflict(handler.setConditions(rf, replacingTheMaster())))

	client.AssertNumberOfCalls(t, "UpdateStatus", 1)
	assert.Equal("7", rf.ResourceVersion)
	assert.Empty(logger.warn)
}

// reportMasterUnknown keeps the first cause of a hold, because the cause can
// read differently from one pass to the next. A pass that holds an older
// status does not see the hold, and its write loses a conflict. The retry
// finds the hold on the API server and leaves it as it is.
func TestAHoldOnTheServerKeepsItsFirstCauseAfterAConflict(t *testing.T) {
	assert := assert.New(t)
	logger := &recordingLogger{}
	rf := failoverAtGeneration(1)
	latest := rf.DeepCopy()
	latest.Status.SetCondition(redisfailoverv1.Condition{
		Type: redisfailoverv1.ConditionMasterKnown, Status: redisfailoverv1.ConditionFalse, ObservedGeneration: 1,
		Reason: redisfailoverv1.ReasonNodeNotInspected, Message: "the first cause",
	}, metav1.Now())
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Once().Return(nil, conflictError())
	client.On("GetRedisFailover", "testns", "status").Once().Return(latest, nil)
	handler := NewRedisFailoverHandler(Config{ConditionsKeepReason: true}, client, nil, nil, nil, metrics.Dummy, logger)

	handler.reportMasterUnknown(rf, errors.New("a second cause"))

	client.AssertNumberOfCalls(t, "UpdateStatus", 1)
	assert.Empty(logger.warn)
	assert.Equal("the first cause", rf.Status.Condition(redisfailoverv1.ConditionMasterKnown).Message)
}

// When the API server already holds the answer, the retry writes nothing and
// logs nothing: the write that put it there logged it.
func TestAConditionAlreadyOnTheServerIsNotWrittenAgain(t *testing.T) {
	assert := assert.New(t)
	logger := &recordingLogger{}
	rf := failoverAtGeneration(1)
	latest := rf.DeepCopy()
	latest.Status.SetCondition(replacingTheMaster(), metav1.Now())
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Once().Return(nil, conflictError())
	client.On("GetRedisFailover", "testns", "status").Once().Return(latest, nil)
	handler := NewRedisFailoverHandler(Config{ConditionsKeepReason: true}, client, nil, nil, nil, metrics.Dummy, logger)

	assert.NoError(handler.setConditions(rf, replacingTheMaster()))

	assert.Empty(logger.warn)
	client.AssertNumberOfCalls(t, "UpdateStatus", 1)
}

// A failed read after a conflict returns the error, and changes nothing.
func TestAConditionWriteReturnsAFailedRead(t *testing.T) {
	assert := assert.New(t)
	logger := &recordingLogger{}
	rf := failoverAtGeneration(1)
	rf.ResourceVersion = "7"
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Once().Return(nil, conflictError())
	client.On("GetRedisFailover", "testns", "status").Once().Return(nil, errors.New("the server is currently unable to handle the request"))
	handler := NewRedisFailoverHandler(Config{ConditionsKeepReason: true}, client, nil, nil, nil, metrics.Dummy, logger)

	assert.EqualError(handler.setConditions(rf, replacingTheMaster()), "the server is currently unable to handle the request")

	assert.Empty(logger.warn)
	assert.Equal("7", rf.ResourceVersion)
	assert.Nil(rf.Status.Condition(redisfailoverv1.ConditionRedisUpdated))
}

// A new generation moves the observed generation of a condition, but the
// answer is the same, so nothing is logged.
func TestSetConditionsLogsNoNewGeneration(t *testing.T) {
	assert := assert.New(t)
	logger := &recordingLogger{}
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Return(&redisfailoverv1.RedisFailover{}, nil)
	handler := NewRedisFailoverHandler(Config{ConditionsKeepReason: true}, client, nil, nil, nil, metrics.Dummy, logger)
	rf := failoverAtGeneration(1)

	assert.NoError(handler.setConditions(rf, masterKnown(rf, 1)))
	assert.NoError(handler.setConditions(rf, masterKnown(rf, 2)))

	assert.Equal(int64(2), rf.Status.Condition(redisfailoverv1.ConditionMasterKnown).ObservedGeneration)
	assert.Len(logger.info, 1)
	client.AssertNumberOfCalls(t, "UpdateStatus", 2)
}

// A reason that changes under the same status and message is a change only
// when the CRD keeps the reason.
func TestSetConditionsComparesTheReasonOnlyWhenTheCRDKeepsIt(t *testing.T) {
	for _, keeps := range []bool{true, false} {
		handler, client := statusHandlerWith(Config{ConditionsKeepReason: keeps}, true)
		rf := failoverAtGeneration(1)
		rf.Status.Conditions = []redisfailoverv1.Condition{
			{Type: redisfailoverv1.ConditionMasterKnown, Status: redisfailoverv1.ConditionTrue, Message: "The operator found the master"},
		}

		assert.NoError(t, handler.setConditions(rf, masterKnown(rf, 1)))

		writes := 0
		if keeps {
			writes = 1
		}
		client.AssertNumberOfCalls(t, "UpdateStatus", writes)
	}
}

func TestReportRunningReturnsAFailedWrite(t *testing.T) {
	client := &mRFService.RedisFailoverClient{}
	client.On("UpdateStatus", mock.Anything).Return(nil, errors.New("refused"))
	checker := &mRFService.RedisFailoverCheck{}
	checker.On("IsClusterRunning", mock.Anything).Return(true)
	handler := NewRedisFailoverHandler(Config{}, client, checker, nil, nil, metrics.Dummy, log.Dummy)

	assert.Error(t, handler.reportRunning(failoverAtGeneration(1)))
}

// In bootstrap mode every pod is a replica, so the pod that waits can be the
// replica that cannot sync.
func TestSyncHoldNamesAPodThatWaitsOnItselfOnce(t *testing.T) {
	c := syncHold("rfr-boot-0", "rfr-boot-0", redis.ReplicaSync{MasterHost: "rfrm-redis", SyncAttempts: 31})

	assert.Equal(t, redisfailoverv1.ReasonStalled, c.Reason)
	assert.Equal(t, "Holding rfr-boot-0: it has not synced with rfrm-redis after three or more attempts", c.Message)
}

// A pod that answers as a master reports no master host and no sync count.
// The message must not name an empty master, nor blame the Redis version.
func TestSyncHoldWhenThePodReportsNoMaster(t *testing.T) {
	c := syncHold("rfr-test-1", "rfr-test-2", redis.ReplicaSync{SyncAttempts: -1})

	assert.Equal(t, redisfailoverv1.ReasonSyncing, c.Reason)
	assert.Equal(t, "Holding rfr-test-1 until rfr-test-2 replicates from the master. It reports no master", c.Message)
}
