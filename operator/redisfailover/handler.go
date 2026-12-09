package redisfailover

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	redisfailoverv1 "github.com/spotahome/redis-operator/api/redisfailover/v1"
	"github.com/spotahome/redis-operator/log"
	"github.com/spotahome/redis-operator/metrics"
	rfservice "github.com/spotahome/redis-operator/operator/redisfailover/service"
	"github.com/spotahome/redis-operator/operator/redisfailover/util"
	"github.com/spotahome/redis-operator/service/k8s"
)

const (
	rfLabelManagedByKey = "app.kubernetes.io/managed-by"
	rfLabelNameKey      = "redisfailovers.databases.spotahome.com/name"
)

var (
	defaultLabels = map[string]string{
		rfLabelManagedByKey: operatorName,
	}
)

// RedisFailoverHandler is the Redis Failover handler. This handler will create the required
// resources that a RF needs.
type RedisFailoverHandler struct {
	config     Config
	k8sservice k8s.Service
	rfService  rfservice.RedisFailoverClient
	rfChecker  rfservice.RedisFailoverCheck
	rfHealer   rfservice.RedisFailoverHeal
	mClient    metrics.Recorder
	logger     log.Logger

	// Which failovers have already been told that hostNetwork and dnsPolicy are
	// going away, keyed by namespace and name.
	warnedPodNetworking sync.Map
}

// NewRedisFailoverHandler returns a new RF handler
func NewRedisFailoverHandler(config Config, rfService rfservice.RedisFailoverClient, rfChecker rfservice.RedisFailoverCheck, rfHealer rfservice.RedisFailoverHeal, k8sservice k8s.Service, mClient metrics.Recorder, logger log.Logger) *RedisFailoverHandler {
	return &RedisFailoverHandler{
		config:     config,
		rfService:  rfService,
		rfChecker:  rfChecker,
		rfHealer:   rfHealer,
		mClient:    mClient,
		k8sservice: k8sservice,
		logger:     logger,
	}
}

// Handle will ensure the redis failover is in the expected state.
func (r *RedisFailoverHandler) Handle(_ context.Context, obj runtime.Object) error {
	rf, ok := obj.(*redisfailoverv1.RedisFailover)
	if !ok {
		return fmt.Errorf("can't handle the received object: not a redisfailover")
	}

	if err := r.reportReconciling(rf); err != nil {
		r.mClient.SetClusterError(rf.Namespace, rf.Name)
		r.logger.Errorf("Error attempting to update RedisFailover Status: %s", err)
		return err
	}

	if err := rf.Validate(); err != nil {
		r.mClient.SetClusterError(rf.Namespace, rf.Name)
		return err
	}

	if err := r.reportUnsupportedReplicaCounts(rf); err != nil {
		r.mClient.SetClusterError(rf.Namespace, rf.Name)
		r.logger.Errorf("Error attempting to update RedisFailover Status: %s", err)
		return err
	}

	// Create owner refs so the objects manager by this handler have ownership to the
	// received RF.
	oRefs := r.createOwnerReferences(rf)

	// Create the labels every object derived from this need to have.
	labels := r.getLabels(rf)

	if err := r.Ensure(rf, labels, oRefs, r.mClient); err != nil {
		r.mClient.SetClusterError(rf.Namespace, rf.Name)
		return err
	}

	if err := r.CheckAndHeal(rf); err != nil {
		r.mClient.SetClusterError(rf.Namespace, rf.Name)
		return err
	}

	if err := r.reportRunning(rf); err != nil {
		r.mClient.SetClusterError(rf.Namespace, rf.Name)
		r.logger.Errorf("Error attempting to update RedisFailover Status: %s", err)
		return err
	}

	r.mClient.SetClusterOK(rf.Namespace, rf.Name)
	return nil
}

// reportReconciling marks a RedisFailover not Ready when the operator has not
// answered for it yet, or when its spec changed since the last answer. It stays
// so until a pass finds every pod Running. krane reads Ready only for the
// generation in observedGeneration, so both are written together.
func (r *RedisFailoverHandler) reportReconciling(rf *redisfailoverv1.RedisFailover) error {
	generation := rf.GetObjectMeta().GetGeneration()
	if len(rf.Status.Conditions) > 0 && generation == rf.Status.ObservedGeneration {
		return nil
	}
	rf.Status.ObservedGeneration = generation
	rf.Status.SetCondition(redisfailoverv1.Condition{
		Type:               redisfailoverv1.ConditionReady,
		Status:             redisfailoverv1.ConditionFalse,
		ObservedGeneration: generation,
		Reason:             redisfailoverv1.ReasonReconciling,
		Message:            fmt.Sprintf("Reconciling generation %d", generation),
	}, metav1.Now())
	return r.writeStatus(rf)
}

// reportRunning answers Ready at the end of a pass that finds every pod
// Running. It also answers that the master is known, because
// reportMasterUnknown stops a pass before it ends. It writes only when the
// status does not already say so.
func (r *RedisFailoverHandler) reportRunning(rf *redisfailoverv1.RedisFailover) error {
	if reportedRunning(rf) || !r.rfChecker.IsClusterRunning(rf) {
		return nil
	}
	now := metav1.Now()
	generation := rf.GetObjectMeta().GetGeneration()
	rf.Status.ObservedGeneration = generation
	rf.Status.SetCondition(redisfailoverv1.Condition{
		Type:               redisfailoverv1.ConditionReady,
		Status:             redisfailoverv1.ConditionTrue,
		ObservedGeneration: generation,
		Reason:             redisfailoverv1.ReasonRunning,
		Message:            "All pods are Running",
	}, now)
	rf.Status.SetCondition(masterKnown(rf, generation), now)
	return r.writeStatus(rf)
}

// reportedRunning tells whether the status already says what a pass that
// ends with every pod Running would write.
//
// It reads only the type and the status of each entry, which a CRD from before
// ADR-005 also keeps. A check on the reason would see a change on every pass
// under that CRD, because the API server drops the reason. A list with stale
// entries is not reported: an older operator appends them after a rollback,
// and one write removes them.
func reportedRunning(rf *redisfailoverv1.RedisFailover) bool {
	if rf.Status.HasStaleConditions() {
		return false
	}
	for _, t := range []redisfailoverv1.ConditionType{redisfailoverv1.ConditionReady, redisfailoverv1.ConditionMasterKnown} {
		c := rf.Status.Condition(t)
		if c == nil || c.Status != redisfailoverv1.ConditionTrue {
			return false
		}
	}
	return true
}

// masterKnown is the answer once a pass has found the master. In bootstrap
// mode the master is the bootstrap node, outside this RedisFailover.
func masterKnown(rf *redisfailoverv1.RedisFailover, generation int64) redisfailoverv1.Condition {
	c := redisfailoverv1.Condition{
		Type:               redisfailoverv1.ConditionMasterKnown,
		Status:             redisfailoverv1.ConditionTrue,
		ObservedGeneration: generation,
		Reason:             redisfailoverv1.ReasonFound,
		Message:            "The operator found the master",
	}
	if rf.Bootstrapping() {
		c.Reason = redisfailoverv1.ReasonExternalMaster
		c.Message = fmt.Sprintf("Replicating from %s:%s", rf.Spec.BootstrapNode.Host, rf.Spec.BootstrapNode.Port)
	}
	return c
}

// getLabels merges the labels (dynamic and operator static ones).
func (r *RedisFailoverHandler) getLabels(rf *redisfailoverv1.RedisFailover) map[string]string {
	dynLabels := map[string]string{
		rfLabelNameKey: rf.Name,
	}

	// Filter the labels based on the whitelist
	filteredCustomLabels := make(map[string]string)
	if len(rf.Spec.LabelWhitelist) != 0 {
		for _, regex := range rf.Spec.LabelWhitelist {
			compiledRegexp, err := regexp.Compile(regex)
			if err != nil {
				r.logger.Errorf("Unable to compile label whitelist regex '%s', ignoring it.", regex)
				continue
			}
			for labelKey, labelValue := range rf.Labels {
				if match := compiledRegexp.MatchString(labelKey); match {
					filteredCustomLabels[labelKey] = labelValue
				}
			}
		}
	} else {
		// If no whitelist is specified then don't filter the labels.
		filteredCustomLabels = rf.Labels
	}
	return util.MergeLabels(defaultLabels, dynLabels, filteredCustomLabels)
}

func (w *RedisFailoverHandler) createOwnerReferences(rf *redisfailoverv1.RedisFailover) []metav1.OwnerReference {
	rfvk := redisfailoverv1.VersionKind(redisfailoverv1.RFKind)
	return []metav1.OwnerReference{
		*metav1.NewControllerRef(rf, rfvk),
	}
}

// writeStatus writes the status and keeps the version the API server assigns.
// A reconcile writes the status several times, and a write that carries the
// version from before an earlier one loses a conflict to a write this operator
// made itself.
func (r *RedisFailoverHandler) writeStatus(rf *redisfailoverv1.RedisFailover) error {
	written, err := r.rfService.UpdateStatus(rf)
	if err != nil {
		return err
	}
	rf.ResourceVersion = written.ResourceVersion
	return nil
}

func alreadyReported(rf *redisfailoverv1.RedisFailover, reasons []string) bool {
	return slices.Equal(reasons, rf.Status.Warnings)
}

func (r *RedisFailoverHandler) reportUnsupportedReplicaCounts(rf *redisfailoverv1.RedisFailover) error {
	unsupported := rf.UnsupportedReplicaCounts()

	belowMinimum := make(map[string]bool, len(unsupported))
	reasons := make([]string, 0, len(unsupported))
	for _, count := range unsupported {
		belowMinimum[count.Component] = true
		reasons = append(reasons, count.Reason)
	}

	for _, component := range rf.ReplicaCountComponents() {
		if belowMinimum[component] {
			r.mClient.SetReplicaCountUnsupported(rf.Namespace, rf.Name, component)
			continue
		}
		r.mClient.SetReplicaCountOK(rf.Namespace, rf.Name, component)
	}

	if alreadyReported(rf, reasons) {
		return nil
	}

	rf.Status.Warnings = reasons
	if err := r.writeStatus(rf); err != nil {
		// The status this reconcile holds is one version behind whenever the
		// spec has just been written, and these warnings are derived state
		// that the next reconcile recomputes a few seconds from now. Failing
		// the reconcile over them would mark the cluster in error for a
		// cosmetic field.
		if apierrors.IsConflict(err) {
			return nil
		}
		return err
	}

	logger := r.logger.WithField("redisfailover", rf.Name).WithField("namespace", rf.Namespace)
	if len(reasons) == 0 {
		logger.Infof("every replica count can survive a failure")
		return nil
	}
	for _, reason := range reasons {
		logger.Warningf("%s", reason)
	}
	return nil
}
