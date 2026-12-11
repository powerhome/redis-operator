package v1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The design of these conditions is in
// docs/adr/ADR-005-status-reports-current-state-as-conditions.md.

// ConditionType names the question that a condition answers. Each condition is
// healthy when its status is True.
type ConditionType string

const (
	// ConditionReady is True when every pod the RedisFailover runs is Running.
	// krane ends a deploy on it, so it does not wait for an update to finish.
	ConditionReady ConditionType = "Ready"
	// ConditionMasterKnown is False when the operator could not inspect a
	// Redis node, so one of them may still be the master. The operator holds
	// off rather than act on a guess, and the hold has no time limit.
	ConditionMasterKnown ConditionType = "MasterKnown"
	// ConditionRedisUpdated is True when every Redis pod runs the current pod
	// template. While it is False, the reason says why the operator holds the
	// next replacement, and the message names the pods.
	ConditionRedisUpdated ConditionType = "RedisUpdated"
	// ConditionSentinelUpdated is True when every Sentinel pod runs the current
	// pod template, or when the RedisFailover runs no Sentinels.
	ConditionSentinelUpdated ConditionType = "SentinelUpdated"
)

// The types the operator writes. An entry of any other type, such as the
// Pending and MasterUnknown entries that v5.3.0 and earlier releases write, is
// dropped on the next write.
var conditionTypes = map[ConditionType]bool{
	ConditionReady:           true,
	ConditionMasterKnown:     true,
	ConditionRedisUpdated:    true,
	ConditionSentinelUpdated: true,
}

type ConditionStatus string

const (
	ConditionTrue    ConditionStatus = "True"
	ConditionFalse   ConditionStatus = "False"
	ConditionUnknown ConditionStatus = "Unknown"
)

// Reasons for each condition, in the form the API conventions ask for: one
// CamelCase word.
const (
	ReasonRunning          = "Running"
	ReasonFound            = "Found"
	ReasonExternalMaster   = "ExternalMaster"
	ReasonNodeNotInspected = "NodeNotInspected"

	ReasonComplete            = "Complete"
	ReasonInProgress          = "InProgress"
	ReasonSyncing             = "Syncing"
	ReasonStalled             = "Stalled"
	ReasonWaitingForSentinels = "WaitingForSentinels"
	ReasonDisabled            = "Disabled"
	ReasonNoAgreedMaster      = "NoAgreedMaster"
	ReasonCannotSpareOne      = "CannotSpareOne"
)

// Condition has the fields of metav1.Condition, with none of them required.
// v5.3.0 and earlier releases write only a type, a status and a message.
// They must still be able to write status under this CRD, so that a rollback
// works. metav1.Condition requires a reason and a transition time, so the API
// server would refuse their status writes.

// Condition is the current answer to one question about the RedisFailover.
type Condition struct {
	// Type names the question, for example Ready or MasterKnown.
	Type ConditionType `json:"type,omitempty"`
	// Status is True, False or Unknown. True is healthy.
	Status ConditionStatus `json:"status,omitempty"`
	// ObservedGeneration is the spec generation the operator read when it
	// wrote this condition.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// LastTransitionTime is when the status last changed.
	LastTransitionTime metav1.Time `json:"lastTransitionTime,omitempty"`
	// Reason is one CamelCase word that gives the cause, for scripts and
	// alerts.
	Reason string `json:"reason,omitempty"`
	// Message gives the cause for people.
	Message string `json:"message,omitempty"`
}

// Condition returns the current answer for one question, or nil when the
// operator has not answered it yet.
func (s *RedisFailoverStatus) Condition(t ConditionType) *Condition {
	for i := range s.Conditions {
		if s.Conditions[i].Type == t {
			return &s.Conditions[i]
		}
	}
	return nil
}

// SetCondition records c as the current answer to its question and reports
// whether the status changed, so that the caller writes it only then.
//
// The transition time moves only when the status does: a new reason or
// message under the same status keeps the time the status was entered, which
// is how long the state has lasted.
//
// It also drops entries of types the operator does not write, and repeats of
// a type. A history written by v5.3.0 or earlier holds both.
func (s *RedisFailoverStatus) SetCondition(c Condition, now metav1.Time) bool {
	changed := s.dropStaleConditions()

	current := s.Condition(c.Type)
	if current == nil {
		c.LastTransitionTime = now
		s.Conditions = append(s.Conditions, c)
		return true
	}

	c.LastTransitionTime = current.LastTransitionTime
	if c.Status != current.Status || c.LastTransitionTime.IsZero() {
		c.LastTransitionTime = now
	}
	if *current == c {
		return changed
	}
	*current = c
	return true
}

// RemoveCondition withdraws the answer to a question, with every repeat of its
// type, and reports whether the list changed.
func (s *RedisFailoverStatus) RemoveCondition(t ConditionType) bool {
	kept := make([]Condition, 0, len(s.Conditions))
	for _, c := range s.Conditions {
		if c.Type != t {
			kept = append(kept, c)
		}
	}
	changed := len(kept) != len(s.Conditions)
	s.Conditions = kept
	return changed
}

// HasStaleConditions tells whether the list holds an entry that SetCondition
// drops: a type the operator does not write, or a repeat of a type. v5.3.0
// and earlier releases write both, including after a rollback onto a
// status that this operator wrote.
func (s *RedisFailoverStatus) HasStaleConditions() bool {
	return len(s.currentConditions()) != len(s.Conditions)
}

func (s *RedisFailoverStatus) dropStaleConditions() bool {
	if !s.HasStaleConditions() {
		return false
	}
	s.Conditions = s.currentConditions()
	return true
}

func (s *RedisFailoverStatus) currentConditions() []Condition {
	kept := make([]Condition, 0, len(s.Conditions))
	seen := map[ConditionType]bool{}
	for _, c := range s.Conditions {
		if !conditionTypes[c.Type] || seen[c.Type] {
			continue
		}
		seen[c.Type] = true
		kept = append(kept, c)
	}
	return kept
}
