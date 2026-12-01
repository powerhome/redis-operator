package service_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/spotahome/redis-operator/log"
	mK8SService "github.com/spotahome/redis-operator/mocks/service/k8s"
	mRedisService "github.com/spotahome/redis-operator/mocks/service/redis"
	rfservice "github.com/spotahome/redis-operator/operator/redisfailover/service"
	"github.com/spotahome/redis-operator/service/redis"
)

func TestResetReplicaConnectionsError(t *testing.T) {
	assert := assert.New(t)
	rf := generateRF()

	ms := &mK8SService.Services{}
	mr := &mRedisService.Client{}
	mr.On("ResetReplicaConnections", "0.0.0.0", "0", "").Once().Return(errors.New(""))

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.ResetReplicaConnections("0.0.0.0", rf)
	assert.Error(err)
}

func TestResetReplicaConnections(t *testing.T) {
	assert := assert.New(t)
	rf := generateRF()

	ms := &mK8SService.Services{}
	mr := &mRedisService.Client{}
	mr.On("ResetReplicaConnections", "0.0.0.0", "0", "").Once().Return(nil)

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.ResetReplicaConnections("0.0.0.0", rf)
	assert.NoError(err)
}

func TestSetOldestAsMasterNewMasterError(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF()

	pods := &corev1.PodList{
		Items: []corev1.Pod{
			{
				Status: corev1.PodStatus{
					PodIP: "0.0.0.0",
				},
			},
		},
	}

	ms := &mK8SService.Services{}
	ms.On("GetStatefulSetPods", namespace, rfservice.GetRedisName(rf)).Once().Return(pods, nil)
	ms.On("UpdatePodLabels", namespace, mock.AnythingOfType("string"), mock.Anything).Return(nil)
	mr := &mRedisService.Client{}
	mr.On("MakeMaster", "0.0.0.0", "0", "").Once().Return(errors.New(""))

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.SetOldestAsMaster(rf)
	assert.Error(err)
}

func TestSetOldestAsMaster(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF()

	pods := &corev1.PodList{
		Items: []corev1.Pod{
			{
				Status: corev1.PodStatus{
					PodIP: "0.0.0.0",
				},
			},
		},
	}

	ms := &mK8SService.Services{}
	ms.On("GetStatefulSetPods", namespace, rfservice.GetRedisName(rf)).Once().Return(pods, nil)
	ms.On("UpdatePodLabels", namespace, mock.AnythingOfType("string"), mock.Anything).Once().Return(nil)
	mr := &mRedisService.Client{}
	mr.On("MakeMaster", "0.0.0.0", "0", "").Once().Return(nil)

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.SetOldestAsMaster(rf)
	assert.NoError(err)
}

// Demoting the rest still happens even when one of them fails, so the failover
// ends with as few masters as it can, and the failure is still reported.
func TestSetOldestAsMasterDemotesTheRestAfterAFailure(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF()
	pods := &corev1.PodList{
		Items: []corev1.Pod{
			{ObjectMeta: metav1.ObjectMeta{Name: "a", CreationTimestamp: metav1.Now()}, Status: corev1.PodStatus{PodIP: "0.0.0.0", Phase: corev1.PodRunning}},
			{ObjectMeta: metav1.ObjectMeta{Name: "b", CreationTimestamp: metav1.Now()}, Status: corev1.PodStatus{PodIP: "1.1.1.1", Phase: corev1.PodRunning}},
			{ObjectMeta: metav1.ObjectMeta{Name: "c", CreationTimestamp: metav1.Now()}, Status: corev1.PodStatus{PodIP: "2.2.2.2", Phase: corev1.PodRunning}},
		},
	}

	ms := &mK8SService.Services{}
	ms.On("GetStatefulSetPods", namespace, rfservice.GetRedisName(rf)).Once().Return(pods, nil)
	ms.On("UpdatePodLabels", namespace, mock.AnythingOfType("string"), mock.Anything).Return(nil)

	mr := &mRedisService.Client{}
	mr.On("MakeMaster", "0.0.0.0", "0", "").Once().Return(nil)
	mr.On("MakeSlaveOfWithPort", "1.1.1.1", "0", "0.0.0.0", "0", "").Once().Return(errors.New("first node refused"))
	// The one after the failure is still demoted rather than abandoned.
	mr.On("MakeSlaveOfWithPort", "2.2.2.2", "0", "0.0.0.0", "0", "").Once().Return(errors.New("second node refused"))

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.SetOldestAsMaster(rf)

	// Each failure is a node still acting as a master, so naming only the first
	// would understate how far the failover is from having one.
	if assert.Error(err) {
		assert.Contains(err.Error(), "first node refused")
		assert.Contains(err.Error(), "second node refused")
	}
	mr.AssertExpectations(t)
}

// A pod that could not be demoted is still a master. Reporting success leaves
// the failover with more than one and nothing looking for it.
func TestSetOldestAsMasterMultiplePodsMakeSlaveOfError(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF()

	pods := &corev1.PodList{
		Items: []corev1.Pod{
			{
				Status: corev1.PodStatus{
					PodIP: "0.0.0.0",
				},
			},
			{
				Status: corev1.PodStatus{
					PodIP: "1.1.1.1",
				},
			},
		},
	}

	ms := &mK8SService.Services{}
	ms.On("GetStatefulSetPods", namespace, rfservice.GetRedisName(rf)).Once().Return(pods, nil)
	ms.On("UpdatePodLabels", namespace, mock.AnythingOfType("string"), mock.Anything).Return(nil)
	mr := &mRedisService.Client{}
	mr.On("MakeMaster", "0.0.0.0", "0", "").Once().Return(nil)
	mr.On("MakeSlaveOfWithPort", "1.1.1.1", "0", "0.0.0.0", "0", "").Once().Return(errors.New(""))

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.SetOldestAsMaster(rf)
	assert.Error(err, "a failed demotion leaves a second master and must be reported")
}

func TestSetOldestAsMasterMultiplePods(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF()

	pods := &corev1.PodList{
		Items: []corev1.Pod{
			{
				Status: corev1.PodStatus{
					PodIP: "0.0.0.0",
				},
			},
			{
				Status: corev1.PodStatus{
					PodIP: "1.1.1.1",
				},
			},
		},
	}

	ms := &mK8SService.Services{}
	ms.On("GetStatefulSetPods", namespace, rfservice.GetRedisName(rf)).Once().Return(pods, nil)
	ms.On("UpdatePodLabels", namespace, mock.AnythingOfType("string"), mock.Anything).Return(nil)
	mr := &mRedisService.Client{}
	mr.On("MakeMaster", "0.0.0.0", "0", "").Once().Return(nil)
	mr.On("MakeSlaveOfWithPort", "1.1.1.1", "0", "0.0.0.0", "0", "").Once().Return(nil)

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.SetOldestAsMaster(rf)
	assert.NoError(err)
}

func TestSetOldestAsMasterOrdering(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF()

	pods := &corev1.PodList{
		Items: []corev1.Pod{
			{
				ObjectMeta: metav1.ObjectMeta{
					CreationTimestamp: metav1.Time{
						Time: time.Now(),
					},
				},
				Status: corev1.PodStatus{
					PodIP: "0.0.0.0",
				},
			},
			{
				ObjectMeta: metav1.ObjectMeta{
					CreationTimestamp: metav1.Time{
						Time: time.Now().Add(-1 * time.Hour), // This is older by 1 hour
					},
				},
				Status: corev1.PodStatus{
					PodIP: "1.1.1.1",
				},
			},
		},
	}

	ms := &mK8SService.Services{}
	ms.On("GetStatefulSetPods", namespace, rfservice.GetRedisName(rf)).Once().Return(pods, nil)
	ms.On("UpdatePodLabels", namespace, mock.AnythingOfType("string"), mock.Anything).Return(nil)
	mr := &mRedisService.Client{}
	mr.On("MakeMaster", "1.1.1.1", "0", "").Once().Return(nil)
	mr.On("MakeSlaveOfWithPort", "0.0.0.0", "0", "1.1.1.1", "0", "").Once().Return(nil)

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.SetOldestAsMaster(rf)
	assert.NoError(err)
}

func TestSetMasterOnAllMakeMasterError(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF()

	pods := &corev1.PodList{
		Items: []corev1.Pod{
			{
				Status: corev1.PodStatus{
					PodIP: "0.0.0.0",
				},
			},
			{
				Status: corev1.PodStatus{
					PodIP: "1.1.1.1",
				},
			},
		},
	}

	ms := &mK8SService.Services{}
	ms.On("GetStatefulSetPods", namespace, rfservice.GetRedisName(rf)).Once().Return(pods, nil)
	ms.On("UpdatePodLabels", namespace, mock.AnythingOfType("string"), mock.Anything).Once().Return(nil)
	mr := &mRedisService.Client{}
	mr.On("IsMaster", "0.0.0.0", "0", "").Return(false, errors.New(""))
	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.SetMasterOnAll("0.0.0.0", rf)
	assert.Error(err)
}

func TestSetMasterOnAllMakeSlaveOfError(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF()

	pods := &corev1.PodList{
		Items: []corev1.Pod{
			{
				Status: corev1.PodStatus{
					PodIP: "0.0.0.0",
				},
			},
			{
				Status: corev1.PodStatus{
					PodIP: "1.1.1.1",
				},
			},
		},
	}

	ms := &mK8SService.Services{}
	ms.On("GetStatefulSetPods", namespace, rfservice.GetRedisName(rf)).Once().Return(pods, nil)
	ms.On("UpdatePodLabels", namespace, mock.AnythingOfType("string"), mock.Anything).Return(nil)
	mr := &mRedisService.Client{}
	mr.On("IsMaster", "0.0.0.0", "0", "").Return(true, nil)
	mr.On("MakeSlaveOfWithPort", "1.1.1.1", "0", "0.0.0.0", "0", "").Once().Return(errors.New(""))

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.SetMasterOnAll("0.0.0.0", rf)
	assert.Error(err)
}

func TestSetMasterOnAll(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF()

	pods := &corev1.PodList{
		Items: []corev1.Pod{
			{
				Status: corev1.PodStatus{
					PodIP: "0.0.0.0",
				},
			},
			{
				Status: corev1.PodStatus{
					PodIP: "1.1.1.1",
				},
			},
		},
	}

	ms := &mK8SService.Services{}
	ms.On("GetStatefulSetPods", namespace, rfservice.GetRedisName(rf)).Once().Return(pods, nil)
	ms.On("UpdatePodLabels", namespace, mock.AnythingOfType("string"), mock.Anything).Return(nil)
	mr := &mRedisService.Client{}
	mr.On("IsMaster", "0.0.0.0", "0", "").Return(true, nil)
	mr.On("MakeSlaveOfWithPort", "1.1.1.1", "0", "0.0.0.0", "0", "").Once().Return(nil)

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.SetMasterOnAll("0.0.0.0", rf)
	assert.NoError(err)
}

func TestSetExternalMasterOnAll(t *testing.T) {
	slaveLabel := map[string]string{"redisfailovers-role": "slave"}

	tests := []struct {
		name                  string
		errorOnGetStatefulSet bool
		errorOnMakeSlaveOf    bool
		secondPodAlreadySlave bool
		errorOnUpdateLabels   bool
	}{
		{
			name: "makes all redis pods a slave of provided ip and port",
		},
		{
			name:                  "errors on failure to get stateful set pods",
			errorOnGetStatefulSet: true,
		},
		{
			// The pod that could not be demoted keeps whatever label it had,
			// rather than claiming a state it never reached, and the pod behind
			// it is still demoted and relabelled.
			name:               "keeps going when one pod cannot be demoted",
			errorOnMakeSlaveOf: true,
		},
		{
			name:                  "leaves a pod that already carries the replica label alone",
			secondPodAlreadySlave: true,
		},
		{
			name:                "reports a failure to write the label",
			errorOnUpdateLabels: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert := assert.New(t)
			rf := generateRF()

			secondPodLabels := map[string]string{}
			if test.secondPodAlreadySlave {
				secondPodLabels = map[string]string{"redisfailovers-role": "slave"}
			}

			pods := &corev1.PodList{
				Items: []corev1.Pod{
					{
						ObjectMeta: metav1.ObjectMeta{Name: "rfr-test-0"},
						Status:     corev1.PodStatus{PodIP: "0.0.0.0"},
					},
					{
						ObjectMeta: metav1.ObjectMeta{Name: "rfr-test-1", Labels: secondPodLabels},
						Status:     corev1.PodStatus{PodIP: "1.1.1.1"},
					},
				},
			}

			ms := &mK8SService.Services{}
			expectError := false

			if test.errorOnGetStatefulSet {
				expectError = true
				ms.On("GetStatefulSetPods", namespace, rfservice.GetRedisName(rf)).Once().Return(nil, errors.New(""))
			} else {
				ms.On("GetStatefulSetPods", namespace, rfservice.GetRedisName(rf)).Once().Return(pods, nil)
			}

			mr := &mRedisService.Client{}
			if !test.errorOnGetStatefulSet {
				mr.On("MakeSlaveOfWithPort", "0.0.0.0", "0", "5.5.5.5", "6379", "").Once().Return(nil)

				if test.errorOnUpdateLabels {
					expectError = true
					ms.On("UpdatePodLabels", namespace, "rfr-test-0", slaveLabel).Once().Return(errors.New(""))
				} else {
					ms.On("UpdatePodLabels", namespace, "rfr-test-0", slaveLabel).Once().Return(nil)
				}

				if test.errorOnMakeSlaveOf {
					expectError = true
					// Demotion fails, so this pod is never relabelled.
					mr.On("MakeSlaveOfWithPort", "1.1.1.1", "0", "5.5.5.5", "6379", "").Once().Return(errors.New(""))
				} else {
					mr.On("MakeSlaveOfWithPort", "1.1.1.1", "0", "5.5.5.5", "6379", "").Once().Return(nil)
					if test.errorOnUpdateLabels {
						ms.On("UpdatePodLabels", namespace, "rfr-test-1", slaveLabel).Once().Return(errors.New(""))
					} else if !test.secondPodAlreadySlave {
						ms.On("UpdatePodLabels", namespace, "rfr-test-1", slaveLabel).Once().Return(nil)
					}
					// When the pod already carries the label, no write is expected.
				}
			}

			healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

			err := healer.SetExternalMasterOnAll("5.5.5.5", "6379", rf)

			if expectError {
				assert.Error(err)
			} else {
				assert.NoError(err)
			}
			ms.AssertExpectations(t)
			mr.AssertExpectations(t)
		})
	}
}

func TestNewSentinelMonitor(t *testing.T) {
	tests := []struct {
		name                string
		errorOnMonitorRedis bool
	}{
		{
			name: "updates provided IP to monitor new redis master",
		},
		{
			name:                "errors on failurer to set monitor",
			errorOnMonitorRedis: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert := assert.New(t)
			rf := generateRF()
			ms := &mK8SService.Services{}
			mr := &mRedisService.Client{}
			errorExpected := false

			if test.errorOnMonitorRedis {
				errorExpected = true
				mr.On("MonitorRedisWithPort", "0.0.0.0", "1.1.1.1", "0", "2", "", "26379").Once().Return(errors.New(""))
			} else {
				mr.On("MonitorRedisWithPort", "0.0.0.0", "1.1.1.1", "0", "2", "", "26379").Once().Return(nil)
			}

			healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

			err := healer.NewSentinelMonitor("0.0.0.0", "1.1.1.1", rf)

			if errorExpected {
				assert.Error(err)
			} else {
				assert.NoError(err)
			}
			ms.AssertExpectations(t)
			mr.AssertExpectations(t)
		})
	}
}

func TestNewSentinelMonitorWithPort(t *testing.T) {
	tests := []struct {
		name                string
		errorOnMonitorRedis bool
	}{
		{
			name: "updates provided IP to monitor new redis master",
		},
		{
			name:                "errors on failurer to set monitor",
			errorOnMonitorRedis: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert := assert.New(t)
			rf := generateRF()
			ms := &mK8SService.Services{}
			mr := &mRedisService.Client{}
			errorExpected := false

			if test.errorOnMonitorRedis {
				errorExpected = true
				mr.On("MonitorRedisWithPort", "0.0.0.0", "1.1.1.1", "6379", "2", "", "26379").Once().Return(errors.New(""))
			} else {
				mr.On("MonitorRedisWithPort", "0.0.0.0", "1.1.1.1", "6379", "2", "", "26379").Once().Return(nil)
			}

			healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

			err := healer.NewSentinelMonitorWithPort("0.0.0.0", "1.1.1.1", "6379", rf)

			if errorExpected {
				assert.Error(err)
			} else {
				assert.NoError(err)
			}
			ms.AssertExpectations(t)
			mr.AssertExpectations(t)
		})
	}
}

// aPromotionUnderWay drains the master and has the first Sentinel take the
// failover on, leaving the caller to say what the master then reports.
func aPromotionUnderWay(mr *mRedisService.Client) {
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Return(replicasLevelWith(5054), nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", rfservice.DefaultWritePauseWindow).Once().Return(nil)
	mr.On("StartFailover", "1.1.1.1", "26379").Once().Return(nil)
}

// replicasLevelWith is what a master reports when both its replicas have
// acknowledged everything it holds.
func replicasLevelWith(offset int64) redis.ReplicationProgress {
	return redis.ReplicationProgress{
		Offset: offset,
		Replicas: []redis.ReplicaProgress{
			{Address: "10.0.0.1:6379", Offset: offset},
			{Address: "10.0.0.2:6379", Offset: offset},
		},
	}
}

// aReplicaBehindBy is what a master reports when one replica has
// acknowledged everything and the other is short of it.
func aReplicaBehindBy(bytes int64) redis.ReplicationProgress {
	progress := replicasLevelWith(5054)
	progress.Replicas[1].Offset -= bytes
	return progress
}

func aHealerWithAShortAcknowledgementWait(mr *mRedisService.Client, timings rfservice.HandoverTimings) *rfservice.RedisFailoverHealer {
	if timings.ReplicaAcknowledgementPoll == 0 {
		timings.ReplicaAcknowledgementPoll = 5 * time.Millisecond
	}
	return rfservice.NewRedisFailoverHealer(&mK8SService.Services{}, mr, log.DummyLogger{},
		rfservice.WithHandoverTimings(timings))
}

func aDrainedMaster(mr *mRedisService.Client) {
	aPromotionUnderWay(mr)
	mr.On("IsMaster", "0.0.0.0", "0", "").Return(true, nil)
}

func aHealerWithAStepDownWaitLongerThanTheTest(mr *mRedisService.Client) *rfservice.RedisFailoverHealer {
	return rfservice.NewRedisFailoverHealer(&mK8SService.Services{}, mr, log.DummyLogger{},
		rfservice.WithHandoverTimings(rfservice.HandoverTimings{
			MasterStepsDownTimeout: 30 * time.Second,
			MasterStepsDownPoll:    5 * time.Millisecond,
		}))
}

func aHealerWithAShortStepDownWait(mr *mRedisService.Client) *rfservice.RedisFailoverHealer {
	return rfservice.NewRedisFailoverHealer(&mK8SService.Services{}, mr, log.DummyLogger{},
		rfservice.WithHandoverTimings(rfservice.HandoverTimings{
			MasterStepsDownTimeout: 30 * time.Millisecond,
			MasterStepsDownPoll:    5 * time.Millisecond,
		}))
}

// An offset read before the pause says only what was true when it was asked,
// because the master goes on answering writes. The read that decides whether
// the replicas hold everything has to come after the pause, when the
// master's offset stands still.
func TestHandOverTheMasterComparesOffsetsOnlyOnceWritesArePaused(t *testing.T) {
	assert := assert.New(t)
	rf := generateRF()

	ms := &mK8SService.Services{}
	mr := &mRedisService.Client{}
	order := []string{}
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Twice().Run(func(mock.Arguments) {
		order = append(order, "offsets")
	}).Return(replicasLevelWith(5054), nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", rfservice.DefaultWritePauseWindow).Once().Run(func(mock.Arguments) {
		order = append(order, "pause")
	}).Return(nil)
	mr.On("StartFailover", "1.1.1.1", "26379").Once().Run(func(mock.Arguments) {
		order = append(order, "failover")
	}).Return(nil)
	mr.On("IsMaster", "0.0.0.0", "0", "").Once().Run(func(mock.Arguments) {
		order = append(order, "role")
	}).Return(false, nil)

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	assert.NoError(healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1"}, rf))
	assert.Equal([]string{"offsets", "pause", "offsets", "failover", "role"}, order)
	mr.AssertExpectations(t)
}

// A replica short of the master's offset holds fewer writes than the master
// answered, and promoting it discards the difference.
func TestHandOverTheMasterWaitsForAReplicaToCatchUp(t *testing.T) {
	assert := assert.New(t)

	mr := &mRedisService.Client{}
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Once().Return(replicasLevelWith(5054), nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", rfservice.DefaultWritePauseWindow).Once().Return(nil)
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Once().Return(aReplicaBehindBy(4096), nil)
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Once().Return(replicasLevelWith(5054), nil)
	mr.On("StartFailover", "1.1.1.1", "26379").Once().Return(nil)
	mr.On("IsMaster", "0.0.0.0", "0", "").Once().Return(false, nil)

	healer := aHealerWithAShortAcknowledgementWait(mr, rfservice.HandoverTimings{
		ReplicaAcknowledgementTimeout: time.Second,
	})

	assert.NoError(healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1"}, generateRF()))
	mr.AssertExpectations(t)
}

// Sentinel does not promote a replica taking its first copy of the dataset,
// so the master's writes do not have to reach it. Waiting for one would hold
// the master back for as long as the copy takes.
func TestHandOverTheMasterDoesNotWaitForASyncingReplica(t *testing.T) {
	assert := assert.New(t)

	syncing := replicasLevelWith(5054)
	syncing.Replicas[1] = redis.ReplicaProgress{Address: "10.0.0.2:6379", Offset: 0, Syncing: true}

	mr := &mRedisService.Client{}
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Return(syncing, nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", rfservice.DefaultWritePauseWindow).Once().Return(nil)
	mr.On("StartFailover", "1.1.1.1", "26379").Once().Return(nil)
	mr.On("IsMaster", "0.0.0.0", "0", "").Once().Return(false, nil)

	healer := rfservice.NewRedisFailoverHealer(&mK8SService.Services{}, mr, log.DummyLogger{})

	assert.NoError(healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1"}, generateRF()))
	mr.AssertExpectations(t)
}

// Every replica taking its first copy leaves Sentinel nothing to promote, so
// the master is left serving rather than paused for a handover that cannot
// happen.
func TestHandOverTheMasterRefusesWhileEveryReplicaIsStillSyncing(t *testing.T) {
	assert := assert.New(t)

	syncing := redis.ReplicationProgress{
		Offset: 5054,
		Replicas: []redis.ReplicaProgress{
			{Address: "10.0.0.1:6379", Syncing: true},
			{Address: "10.0.0.2:6379", Syncing: true},
		},
	}

	mr := &mRedisService.Client{}
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Once().Return(syncing, nil)

	healer := rfservice.NewRedisFailoverHealer(&mK8SService.Services{}, mr, log.DummyLogger{})

	err := healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1"}, generateRF())
	assert.ErrorContains(err, "taking its first copy of the dataset")
	mr.AssertNotCalled(t, "PauseWrites", "0.0.0.0", "0", "", rfservice.DefaultWritePauseWindow)
	mr.AssertNotCalled(t, "StartFailover", "1.1.1.1", "26379")
}

// Past the pause the master answers writes again, so a comparison of offsets
// means nothing. The wait stops there however much of its own allowance is
// left.
func TestHandOverTheMasterStopsComparingWhenThePauseExpires(t *testing.T) {
	assert := assert.New(t)

	mr := &mRedisService.Client{}
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Once().Return(replicasLevelWith(5054), nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", 20*time.Millisecond).Once().Return(nil)
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Return(aReplicaBehindBy(4096), nil)

	healer := aHealerWithAShortAcknowledgementWait(mr, rfservice.HandoverTimings{
		WritePauseWindow:              20 * time.Millisecond,
		ReplicaAcknowledgementTimeout: 5 * time.Second,
	})

	start := time.Now()
	err := healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1"}, generateRF())
	assert.Error(err)
	assert.Less(time.Since(start), time.Second, "the wait ran past the pause it was bounded by")
	mr.AssertNotCalled(t, "StartFailover", "1.1.1.1", "26379")
}

func TestHandOverTheMasterWaitsOutAMasterThatDoesNotAnswer(t *testing.T) {
	assert := assert.New(t)

	mr := &mRedisService.Client{}
	aPromotionUnderWay(mr)
	mr.On("IsMaster", "0.0.0.0", "0", "").Once().Return(false, errors.New("read tcp 0.0.0.0:6379: connection reset by peer"))
	mr.On("IsMaster", "0.0.0.0", "0", "").Once().Return(false, nil)
	mr.On("GetSentinelMonitor", "1.1.1.1", "26379").Return("0.0.0.0", "0", nil)

	healer := aHealerWithAShortStepDownWait(mr)

	assert.NoError(healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1"}, generateRF()))
	mr.AssertExpectations(t)
}

func TestHandOverTheMasterRefusesWhenAReplicaDoesNotAcknowledge(t *testing.T) {
	assert := assert.New(t)

	mr := &mRedisService.Client{}
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Once().Return(replicasLevelWith(5054), nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", rfservice.DefaultWritePauseWindow).Once().Return(nil)
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Return(aReplicaBehindBy(4096), nil)

	healer := aHealerWithAShortAcknowledgementWait(mr, rfservice.HandoverTimings{
		ReplicaAcknowledgementTimeout: 30 * time.Millisecond,
	})

	err := healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1"}, generateRF())
	assert.Error(err)
	assert.Contains(err.Error(), "10.0.0.2:6379 (4096 bytes behind)")
	mr.AssertNotCalled(t, "StartFailover", "1.1.1.1", "26379")
}

func TestHandOverTheMasterRefusesWithNothingAttached(t *testing.T) {
	assert := assert.New(t)
	rf := generateRF()

	ms := &mK8SService.Services{}
	mr := &mRedisService.Client{}
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Once().Return(redis.ReplicationProgress{Offset: 5054}, nil)

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	assert.Error(healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1"}, rf))
	mr.AssertNotCalled(t, "PauseWrites", "0.0.0.0", "0", "", rfservice.DefaultWritePauseWindow)
}

// sentinelReply is what go-redis hands back when a Sentinel answers with an
// error. Its own type for these is internal to that module, and the interface
// is the whole of what distinguishes a reply from a failure to get one.
type sentinelReply string

func (e sentinelReply) Error() string { return string(e) }

func (sentinelReply) RedisError() {}

func TestHandOverTheMasterAsksAnotherSentinelAfterARefusal(t *testing.T) {
	assert := assert.New(t)
	rf := generateRF()

	ms := &mK8SService.Services{}
	mr := &mRedisService.Client{}
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Return(replicasLevelWith(5054), nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", rfservice.DefaultWritePauseWindow).Once().Return(nil)
	mr.On("StartFailover", "1.1.1.1", "26379").Once().Return(sentinelReply("ERR No such master with that name"))
	mr.On("StartFailover", "2.2.2.2", "26379").Once().Return(nil)
	mr.On("IsMaster", "0.0.0.0", "0", "").Once().Return(false, nil)

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	assert.NoError(healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1", "2.2.2.2"}, rf))
	mr.AssertExpectations(t)
}

func TestHandOverTheMasterRefusesWhenEverySentinelRefuses(t *testing.T) {
	assert := assert.New(t)
	rf := generateRF()

	ms := &mK8SService.Services{}
	mr := &mRedisService.Client{}
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Return(replicasLevelWith(5054), nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", rfservice.DefaultWritePauseWindow).Once().Return(nil)
	mr.On("StartFailover", "1.1.1.1", "26379").Once().Return(sentinelReply("NOGOODSLAVE No suitable replica to promote"))
	mr.On("StartFailover", "2.2.2.2", "26379").Once().Return(sentinelReply("NOGOODSLAVE No suitable replica to promote"))

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1", "2.2.2.2"}, rf)
	assert.Error(err)
	assert.Contains(err.Error(), "every sentinel refused")
	assert.NotErrorIs(err, rfservice.ErrPromotionUnderWay)
	mr.AssertNotCalled(t, "IsMaster", "0.0.0.0", "0", "")
}

// Sentinel answers SENTINEL FAILOVER once it has accepted the failover, so an
// answer that never came back leaves the operator unable to say whether a
// replica is being promoted. Letting the master take writes again would
// discard every write it answers until the demotion lands.
func TestHandOverTheMasterKeepsTheMasterPausedWhenNoSentinelAnswers(t *testing.T) {
	assert := assert.New(t)
	rf := generateRF()

	ms := &mK8SService.Services{}
	mr := &mRedisService.Client{}
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Return(replicasLevelWith(5054), nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", rfservice.DefaultWritePauseWindow).Once().Return(nil)
	mr.On("StartFailover", "1.1.1.1", "26379").Once().Return(errors.New("dial tcp 1.1.1.1:26379: i/o timeout"))
	mr.On("StartFailover", "2.2.2.2", "26379").Once().Return(sentinelReply("NOGOODSLAVE No suitable replica to promote"))

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1", "2.2.2.2"}, rf)
	assert.ErrorIs(err, rfservice.ErrPromotionUnderWay)
	assert.Contains(err.Error(), "1.1.1.1")
	mr.AssertExpectations(t)
}

// A Sentinel that did not answer says nothing about the next one, which may
// well accept the failover. The handover then goes on as any other does.
func TestHandOverTheMasterAsksAnotherSentinelAfterNoAnswer(t *testing.T) {
	assert := assert.New(t)
	rf := generateRF()

	ms := &mK8SService.Services{}
	mr := &mRedisService.Client{}
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Return(replicasLevelWith(5054), nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", rfservice.DefaultWritePauseWindow).Once().Return(nil)
	mr.On("StartFailover", "1.1.1.1", "26379").Once().Return(errors.New("dial tcp 1.1.1.1:26379: i/o timeout"))
	mr.On("StartFailover", "2.2.2.2", "26379").Once().Return(nil)
	mr.On("IsMaster", "0.0.0.0", "0", "").Once().Return(false, nil)

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	assert.NoError(healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1", "2.2.2.2"}, rf))
	mr.AssertExpectations(t)
}

// A Sentinel part way through a failover of this master is doing what the
// handover asked for, so its refusal is not a reason to let the master take
// writes. No other Sentinel is asked, because the promotion is already
// happening.
func TestHandOverTheMasterLeavesTheMasterPausedWhenASentinelIsAlreadyPromoting(t *testing.T) {
	assert := assert.New(t)
	rf := generateRF()

	ms := &mK8SService.Services{}
	mr := &mRedisService.Client{}
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Return(replicasLevelWith(5054), nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", rfservice.DefaultWritePauseWindow).Once().Return(nil)
	mr.On("StartFailover", "1.1.1.1", "26379").Once().Return(sentinelReply("INPROG Failover already in progress."))

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1", "2.2.2.2"}, rf)
	assert.ErrorIs(err, rfservice.ErrPromotionUnderWay)
	assert.Contains(err.Error(), "1.1.1.1")
	mr.AssertNotCalled(t, "StartFailover", "2.2.2.2", "26379")
	mr.AssertExpectations(t)
}

func TestHandOverTheMasterRefusesWithNoSentinelRunning(t *testing.T) {
	assert := assert.New(t)
	rf := generateRF()

	ms := &mK8SService.Services{}
	mr := &mRedisService.Client{}
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Return(replicasLevelWith(5054), nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", rfservice.DefaultWritePauseWindow).Once().Return(nil)

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	err := healer.HandOverTheMaster("0.0.0.0", []string{}, rf)
	assert.Error(err)
	assert.Contains(err.Error(), "no sentinel is running")
}

// A paused master cannot take the demotion Sentinel sends it, so the operator
// reads the promotion from the Sentinels and records it. Waiting for the master
// to report the role instead waits out the whole step-down allowance, which it
// spends on an answer that cannot arrive until the pause expires.
func TestHandOverTheMasterRecordsThePromotionWithoutWaitingOutTheStepDown(t *testing.T) {
	assert := assert.New(t)

	mr := &mRedisService.Client{}
	aDrainedMaster(mr)
	mr.On("GetSentinelMonitor", "1.1.1.1", "26379").Once().Return("3.3.3.3", "6379", nil)
	mr.On("IsMaster", "3.3.3.3", "6379", "").Once().Return(true, nil)
	mr.On("MakeSlaveOfWithPort", "0.0.0.0", "0", "3.3.3.3", "6379", "").Once().Return(nil)

	healer := aHealerWithAStepDownWaitLongerThanTheTest(mr)

	start := time.Now()
	assert.NoError(healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1"}, generateRF()))
	assert.Less(time.Since(start), time.Second, "the handover should record the promotion rather than wait for the master to report it")
	mr.AssertExpectations(t)
}

// The master takes writes again when the pause expires, so a promotion found
// after that moment is not recorded: making the master a replica then discards
// every write it answered in between.
func TestHandOverTheMasterLeavesAResumedMasterAloneWhenThePromotionArrivesLate(t *testing.T) {
	assert := assert.New(t)

	mr := &mRedisService.Client{}
	mr.On("GetReplicationProgress", "0.0.0.0", "0", "").Return(replicasLevelWith(5054), nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", 20*time.Millisecond).Once().Return(nil)
	mr.On("StartFailover", "1.1.1.1", "26379").Once().Return(nil)
	mr.On("IsMaster", "0.0.0.0", "0", "").Return(true, nil)
	// The sentinel names the master on the first poll and the promoted replica on
	// the second, by which time the pause has expired.
	mr.On("GetSentinelMonitor", "1.1.1.1", "26379").Once().Return("0.0.0.0", "0", nil)
	mr.On("GetSentinelMonitor", "1.1.1.1", "26379").Once().Return("3.3.3.3", "6379", nil)
	mr.On("IsMaster", "3.3.3.3", "6379", "").Once().Return(true, nil)

	healer := rfservice.NewRedisFailoverHealer(&mK8SService.Services{}, mr, log.DummyLogger{},
		rfservice.WithHandoverTimings(rfservice.HandoverTimings{
			WritePauseWindow:       20 * time.Millisecond,
			MasterStepsDownTimeout: 5 * time.Second,
			MasterStepsDownPoll:    40 * time.Millisecond,
		}))

	err := healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1"}, generateRF())
	assert.ErrorIs(err, rfservice.ErrPromotionUnderWay)
	assert.Contains(err.Error(), "took writes again")
	mr.AssertNotCalled(t, "MakeSlaveOfWithPort", "0.0.0.0", "0", "3.3.3.3", "6379", "")
}

func TestHandOverTheMasterRefusesWhereNothingWasPromoted(t *testing.T) {
	assert := assert.New(t)

	mr := &mRedisService.Client{}
	aDrainedMaster(mr)
	mr.On("GetSentinelMonitor", "1.1.1.1", "26379").Return("0.0.0.0", "0", nil)

	healer := aHealerWithAShortStepDownWait(mr)

	err := healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1"}, generateRF())
	assert.ErrorIs(err, rfservice.ErrPromotionUnderWay)
	assert.Contains(err.Error(), "no sentinel monitors a replica of 0.0.0.0")
	mr.AssertNotCalled(t, "MakeSlaveOfWithPort", "0.0.0.0", "0", mock.Anything, mock.Anything, "")
}

func TestHandOverTheMasterMarksAPromotionItCouldNotRecord(t *testing.T) {
	assert := assert.New(t)

	mr := &mRedisService.Client{}
	aDrainedMaster(mr)
	mr.On("GetSentinelMonitor", "1.1.1.1", "26379").Once().Return("3.3.3.3", "6379", nil)
	mr.On("IsMaster", "3.3.3.3", "6379", "").Once().Return(true, nil)
	mr.On("MakeSlaveOfWithPort", "0.0.0.0", "0", "3.3.3.3", "6379", "").Once().Return(errors.New("DENIED"))

	healer := aHealerWithAShortStepDownWait(mr)

	err := healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1"}, generateRF())
	assert.ErrorIs(err, rfservice.ErrPromotionUnderWay)
	mr.AssertExpectations(t)
}

func TestHandOverTheMasterAsksEverySentinelAboutThePromotion(t *testing.T) {
	assert := assert.New(t)

	mr := &mRedisService.Client{}
	aDrainedMaster(mr)
	mr.On("GetSentinelMonitor", "1.1.1.1", "26379").Once().Return("0.0.0.0", "0", nil)
	mr.On("GetSentinelMonitor", "2.2.2.2", "26379").Once().Return("3.3.3.3", "6379", nil)
	mr.On("IsMaster", "3.3.3.3", "6379", "").Once().Return(true, nil)
	mr.On("MakeSlaveOfWithPort", "0.0.0.0", "0", "3.3.3.3", "6379", "").Once().Return(nil)

	healer := aHealerWithAShortStepDownWait(mr)

	assert.NoError(healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1", "2.2.2.2"}, generateRF()))
	mr.AssertExpectations(t)
}

func TestResumeMasterWrites(t *testing.T) {
	assert := assert.New(t)
	rf := generateRF()

	ms := &mK8SService.Services{}
	mr := &mRedisService.Client{}
	mr.On("ResumeWrites", "0.0.0.0", "0", "").Once().Return(nil)

	healer := rfservice.NewRedisFailoverHealer(ms, mr, log.DummyLogger{})

	assert.NoError(healer.ResumeMasterWrites("0.0.0.0", rf))
	mr.AssertExpectations(t)
}
