package v1_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	redisfailoverv1 "github.com/spotahome/redis-operator/api/redisfailover/v1"
)

var (
	earlier = metav1.NewTime(time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC))
	later   = metav1.NewTime(time.Date(2026, 12, 9, 12, 5, 0, 0, time.UTC))
)

func ready(status redisfailoverv1.ConditionStatus, reason string) redisfailoverv1.Condition {
	return redisfailoverv1.Condition{
		Type:    redisfailoverv1.ConditionReady,
		Status:  status,
		Reason:  reason,
		Message: reason,
	}
}

func TestSetConditionAddsAnAnswerOnce(t *testing.T) {
	assert := assert.New(t)
	status := redisfailoverv1.RedisFailoverStatus{}

	assert.True(status.SetCondition(ready(redisfailoverv1.ConditionTrue, "Running"), earlier))
	assert.False(status.SetCondition(ready(redisfailoverv1.ConditionTrue, "Running"), later),
		"the same answer again is not a change, so the caller does not write status")

	assert.Len(status.Conditions, 1)
	assert.Equal(earlier, status.Conditions[0].LastTransitionTime)
}

func TestSetConditionMovesTheTransitionTimeOnlyWithTheStatus(t *testing.T) {
	t.Run("a new status is a transition", func(t *testing.T) {
		assert := assert.New(t)
		status := redisfailoverv1.RedisFailoverStatus{}
		status.SetCondition(ready(redisfailoverv1.ConditionFalse, "Reconciling"), earlier)

		assert.True(status.SetCondition(ready(redisfailoverv1.ConditionTrue, "Running"), later))
		assert.Equal(later, status.Condition(redisfailoverv1.ConditionReady).LastTransitionTime)
	})

	t.Run("a new reason under the same status keeps how long the state has lasted", func(t *testing.T) {
		assert := assert.New(t)
		status := redisfailoverv1.RedisFailoverStatus{}
		status.SetCondition(ready(redisfailoverv1.ConditionFalse, "Reconciling"), earlier)

		assert.True(status.SetCondition(ready(redisfailoverv1.ConditionFalse, "Other"), later))
		current := status.Condition(redisfailoverv1.ConditionReady)
		assert.Equal("Other", current.Reason)
		assert.Equal(earlier, current.LastTransitionTime)
	})
}

// v5.3.0, like every release before it, writes status as a history: entries
// with a type, a status of True and a message. Types repeat, and Pending and
// MasterUnknown are types that this operator does not write.
func TestSetConditionReplacesAHistoryWrittenByV5_3_0(t *testing.T) {
	assert := assert.New(t)
	status := redisfailoverv1.RedisFailoverStatus{Conditions: []redisfailoverv1.Condition{
		{Type: "Pending", Status: redisfailoverv1.ConditionTrue, Message: "RedisFailover reconciling..."},
		{Type: redisfailoverv1.ConditionReady, Status: redisfailoverv1.ConditionTrue, Message: "RedisFailover initialized successfully"},
		{Type: "MasterUnknown", Status: redisfailoverv1.ConditionTrue, Message: "Not choosing a master"},
		{Type: redisfailoverv1.ConditionReady, Status: redisfailoverv1.ConditionTrue, Message: "RedisFailover initialized successfully"},
	}}

	assert.True(status.SetCondition(ready(redisfailoverv1.ConditionTrue, "Running"), later))

	assert.Len(status.Conditions, 1)
	current := status.Condition(redisfailoverv1.ConditionReady)
	assert.Equal("Running", current.Reason)
	assert.Equal(later, current.LastTransitionTime,
		"an entry with no transition time gets one, so the state shows how long it has lasted")
}

func TestSetConditionReportsDroppedEntriesAsAChange(t *testing.T) {
	assert := assert.New(t)
	status := redisfailoverv1.RedisFailoverStatus{Conditions: []redisfailoverv1.Condition{
		{Type: "Pending", Status: redisfailoverv1.ConditionTrue},
		ready(redisfailoverv1.ConditionTrue, "Running"),
	}}
	status.Conditions[1].LastTransitionTime = earlier

	assert.True(status.SetCondition(ready(redisfailoverv1.ConditionTrue, "Running"), later),
		"the answer is the same, but the list lost an entry, so status must be written")
	assert.Len(status.Conditions, 1)
}

func TestConditionIsNilBeforeAnAnswer(t *testing.T) {
	status := redisfailoverv1.RedisFailoverStatus{}
	assert.Nil(t, status.Condition(redisfailoverv1.ConditionMasterKnown))
}
