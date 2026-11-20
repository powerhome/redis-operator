package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	redisfailoverv1 "github.com/spotahome/redis-operator/api/redisfailover/v1"
	"github.com/spotahome/redis-operator/log"
	mK8SService "github.com/spotahome/redis-operator/mocks/service/k8s"
	mRedisService "github.com/spotahome/redis-operator/mocks/service/redis"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// These exercise a master that keeps the role for the whole of
// masterStepsDownTimeout, so they run against a timeout of milliseconds rather
// than the one a cluster gets.
func shortenTheStepDownWait(t *testing.T) {
	timeout, poll := masterStepsDownTimeout, masterStepsDownPoll
	t.Cleanup(func() { masterStepsDownTimeout, masterStepsDownPoll = timeout, poll })
	masterStepsDownTimeout, masterStepsDownPoll = 30*time.Millisecond, 5*time.Millisecond
}

func aFailover() *redisfailoverv1.RedisFailover {
	return &redisfailoverv1.RedisFailover{
		ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "testns"},
		Spec: redisfailoverv1.RedisFailoverSpec{
			Redis:    redisfailoverv1.RedisSettings{Replicas: 3},
			Sentinel: redisfailoverv1.SentinelSettings{Replicas: 3, Port: redisfailoverv1.Port(26379)},
		},
	}
}

func aDrainedMaster(mr *mRedisService.Client) {
	mr.On("GetNumberRedisConnectedSlaves", "0.0.0.0", "0", "").Once().Return(int32(2), nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", writePauseWindow).Once().Return(nil)
	mr.On("WaitForReplicas", "0.0.0.0", "0", "", 2, replicaAcknowledgementTimeout).Once().Return(int32(2), nil)
	mr.On("StartFailover", "1.1.1.1", "26379").Once().Return(nil)
	mr.On("IsMaster", "0.0.0.0", "0", "").Return(true, nil)
}

func TestHandOverTheMasterRecordsAPromotionTheMasterIgnored(t *testing.T) {
	assert := assert.New(t)
	shortenTheStepDownWait(t)
	rf := aFailover()

	mr := &mRedisService.Client{}
	aDrainedMaster(mr)
	mr.On("GetSentinelMonitor", "1.1.1.1", "26379").Once().Return("3.3.3.3", "6379", nil)
	mr.On("IsMaster", "3.3.3.3", "6379", "").Once().Return(true, nil)
	mr.On("MakeSlaveOfWithPort", "0.0.0.0", "0", "3.3.3.3", "6379", "").Once().Return(nil)

	healer := NewRedisFailoverHealer(&mK8SService.Services{}, mr, log.DummyLogger{})

	assert.NoError(healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1"}, rf))
	mr.AssertExpectations(t)
}

func TestHandOverTheMasterRefusesWhereNothingWasPromoted(t *testing.T) {
	assert := assert.New(t)
	shortenTheStepDownWait(t)
	rf := aFailover()

	mr := &mRedisService.Client{}
	aDrainedMaster(mr)
	mr.On("GetSentinelMonitor", "1.1.1.1", "26379").Once().Return("0.0.0.0", "0", nil)

	healer := NewRedisFailoverHealer(&mK8SService.Services{}, mr, log.DummyLogger{})

	err := healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1"}, rf)
	assert.Error(err)
	assert.Contains(err.Error(), "still holds the master role")
	mr.AssertNotCalled(t, "MakeSlaveOfWithPort", "0.0.0.0", "0", mock.Anything, mock.Anything, "")
}

func TestHandOverTheMasterAsksEverySentinelAboutThePromotion(t *testing.T) {
	assert := assert.New(t)
	shortenTheStepDownWait(t)
	rf := aFailover()

	mr := &mRedisService.Client{}
	mr.On("GetNumberRedisConnectedSlaves", "0.0.0.0", "0", "").Once().Return(int32(2), nil)
	mr.On("PauseWrites", "0.0.0.0", "0", "", writePauseWindow).Once().Return(nil)
	mr.On("WaitForReplicas", "0.0.0.0", "0", "", 2, replicaAcknowledgementTimeout).Once().Return(int32(2), nil)
	mr.On("StartFailover", "1.1.1.1", "26379").Once().Return(nil)
	mr.On("IsMaster", "0.0.0.0", "0", "").Return(true, nil)
	mr.On("GetSentinelMonitor", "1.1.1.1", "26379").Once().Return("0.0.0.0", "0", nil)
	mr.On("GetSentinelMonitor", "2.2.2.2", "26379").Once().Return("3.3.3.3", "6379", nil)
	mr.On("IsMaster", "3.3.3.3", "6379", "").Once().Return(true, nil)
	mr.On("MakeSlaveOfWithPort", "0.0.0.0", "0", "3.3.3.3", "6379", "").Once().Return(nil)

	healer := NewRedisFailoverHealer(&mK8SService.Services{}, mr, log.DummyLogger{})

	assert.NoError(healer.HandOverTheMaster("0.0.0.0", []string{"1.1.1.1", "2.2.2.2"}, rf))
	mr.AssertExpectations(t)
}
