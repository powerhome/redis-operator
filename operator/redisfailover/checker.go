package redisfailover

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	redisfailoverv1 "github.com/spotahome/redis-operator/api/redisfailover/v1"
	"github.com/spotahome/redis-operator/metrics"
	rfservice "github.com/spotahome/redis-operator/operator/redisfailover/service"
	"github.com/spotahome/redis-operator/service/redis"
)

// A failover of one master and one replica has nothing to spare: taking the
// replica away always leaves zero promotable, so a check that excluded it could
// never pass and the rolling update would stop at that pod and stay there.
func hasReplicaToSpare(live int) bool {
	const masterAndTheReplicaLeaving = 2
	return live > masterAndTheReplicaLeaving
}

// UpdateRedisesPods replaces at most one Redis pod running an old pod template,
// replicas before the master, and reports whether the one it replaced was the
// master. A replica the gate refuses does not hold the master back, as recorded
// in docs/cir/CIR-008-hold-the-master-until-a-failover-could-succeed.md.
//
// It records what it did, or why it held, in RedisUpdated. A failed write of
// that condition does not fail the pass, because the next pass writes it.
func (r *RedisFailoverHandler) UpdateRedisesPods(rf *redisfailoverv1.RedisFailover) (masterReplaced bool, err error) {
	update, masterReplaced, err := r.updateRedisesPods(rf)
	if err != nil {
		return false, err
	}
	r.recordUpdate(rf, "redis", update)
	update.Type = redisfailoverv1.ConditionRedisUpdated
	update.ObservedGeneration = rf.GetObjectMeta().GetGeneration()
	if err := r.setConditions(rf, update); err != nil {
		r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).
			Errorf("Error attempting to update RedisFailover Status: %s", err)
	}
	return masterReplaced, nil
}

// recordUpdate sets the gauges for one component from the answer of this
// pass. Every False answer holds the update, except InProgress: in that pass
// the operator replaced a pod, so nothing waits. The gauges are set on every
// pass that gets an answer, also when the status write fails, so a gauge does
// not keep a hold that has ended. A pass that stops before the answer leaves
// them as they were, as it leaves the condition.
func (r *RedisFailoverHandler) recordUpdate(rf *redisfailoverv1.RedisFailover, component string, update redisfailoverv1.Condition) {
	held := update.Status == redisfailoverv1.ConditionFalse && update.Reason != redisfailoverv1.ReasonInProgress
	stalled := update.Reason == redisfailoverv1.ReasonStalled
	r.mClient.SetUpdate(rf.Namespace, rf.Name, component, held, stalled)
}

func (r *RedisFailoverHandler) updateRedisesPods(rf *redisfailoverv1.RedisFailover) (redisfailoverv1.Condition, bool, error) {
	ssUR, err := r.rfChecker.GetStatefulSetUpdateRevision(rf)
	if err != nil {
		return redisfailoverv1.Condition{}, false, err
	}

	redisesPods, err := r.rfChecker.GetRedisesSlavesPods(rf)
	if err != nil {
		return redisfailoverv1.Condition{}, false, err
	}

	// A pod waiting on its filesystem needs replacing, the same as one running
	// an old pod template. Either way, one pod at a time.
	waitingOnResize, err := r.rfChecker.GetRedisesPodsWaitingOnFilesystemResize(rf)
	if err != nil {
		return redisfailoverv1.Condition{}, false, err
	}
	needsReplacing := func(pod string) (bool, error) {
		revision, err := r.rfChecker.GetPodRevisionHash(pod, rf)
		if err != nil {
			return false, err
		}
		return revision != ssUR || waitingOnResize[pod], nil
	}

	var stale []string
	for _, pod := range redisesPods {
		replace, err := needsReplacing(pod)
		if err != nil {
			return redisfailoverv1.Condition{}, false, err
		}
		if replace {
			stale = append(stale, pod)
		}
	}

	master, masterStale := "", false
	if !rf.Bootstrapping() {
		if master, err = r.rfChecker.GetRedisesMasterPod(rf); err != nil {
			return redisfailoverv1.Condition{}, false, err
		}
		if masterStale, err = needsReplacing(master); err != nil {
			return redisfailoverv1.Condition{}, false, err
		}
	}

	// A replica out of sync holds nothing when no pod needs replacing. It is
	// a sync after a restart, not a held update.
	if len(stale) == 0 && !masterStale {
		return redisUpdated(redisfailoverv1.ConditionTrue, redisfailoverv1.ReasonComplete, "Every Redis pod runs the current pod template"), false, nil
	}
	next := master
	if len(stale) > 0 {
		next = stale[0]
	}

	redises, err := r.rfChecker.GetRedisesAddresses(rf)
	if err != nil {
		return redisfailoverv1.Condition{}, false, err
	}
	masterIP := ""
	if !rf.Bootstrapping() {
		masterIP, _ = r.rfChecker.GetMasterIP(rf)
	}
	// No replacement while a replica syncs, or is still not connected. The
	// pods are read in name order, so the report names the same replica on
	// each pass.
	for _, pod := range slices.Sorted(maps.Keys(redises)) {
		if redises[pod] == masterIP {
			continue
		}
		sync, err := r.rfChecker.CheckRedisReplicaSync(redises[pod], rf)
		if err != nil {
			return redisfailoverv1.Condition{}, false, err
		}
		if !sync.Ready {
			return syncHold(next, pod, sync), false, nil
		}
	}

	// Taking any Redis away asks something of the Sentinels. Replacing the master
	// asks them to promote a replica. Replacing a replica is not a failover, but
	// it removes the candidate they would promote and leaves them nothing while
	// the replacement syncs, so both wait on the same condition.
	//
	// A failover of one Redis has no replica to promote and never will, and one
	// following an external master may have no Sentinels at all.
	failoverPossible := func(podBeingReplaced string) error {
		if rf.Spec.Redis.Replicas <= 1 || rf.Bootstrapping() {
			return nil
		}
		if hasReplicaToSpare(len(redises)) {
			return r.rfChecker.CheckSentinelsCanFailover(rf, podBeingReplaced)
		}
		// Such a failover is asked only that the Sentinels hold a promotable
		// replica before the pod is disturbed. The window while the replacement
		// syncs is accepted, because nothing about this shape avoids it.
		return r.rfChecker.CheckSentinelsCanFailover(rf, "")
	}
	logger := r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace)

	// The first hold is the one reported. It names the pod that would go
	// next, and RedisUpdated holds one reason.
	refused := ""
	for _, pod := range stale {
		// On to the next stale pod rather than out of the pass. The pod a
		// Sentinel will not promote is the pod most in need of replacing, and
		// it is the one whose exclusion leaves the others uncounted: stopping
		// at the first refusal lets that pod's refusal stand in for every
		// stale pod behind it, and nothing replaces any of them again.
		if err := failoverPossible(pod); err != nil {
			logger.Debugf("Waiting to replace %s: %s", pod, err.Error())
			if refused == "" {
				refused = fmt.Sprintf("Holding %s: %s", pod, sentinelAnswer(err))
			}
			continue
		}
		//Delete pod and wait next round to check if the new one is synced
		if err := r.rfHealer.DeletePod(pod, rf); err != nil {
			return redisfailoverv1.Condition{}, false, err
		}
		return redisUpdated(redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonInProgress, fmt.Sprintf("Replacing %s", pod)), false, nil
	}

	if masterStale {
		// Deleting the master is a failover, and only the Sentinels can carry
		// one out. A replica that reports itself synced is not enough: it has
		// been synced for as long as it takes to answer, which for an empty
		// dataset is no time at all, and the Sentinels may not have read the
		// master's replica list since it changed.
		//
		// A failover that has nothing to promote does not resolve later. The
		// replica keeps the address of a pod that is gone, the replacement
		// keeps localhost, and neither the Sentinels nor the operator will act
		// again. Holding the master back leaves it serving, which is visible
		// and recoverable.
		// A master is not among its own replicas, so it names no pod. See
		// docs/cir/CIR-008-hold-the-master-until-a-failover-could-succeed.md.
		if err := failoverPossible(""); err != nil {
			logger.Debugf("Waiting to replace the master %s: %s", master, err.Error())
			if refused == "" {
				refused = fmt.Sprintf("Holding the master %s: %s", master, sentinelAnswer(err))
			}
			return redisUpdated(redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonWaitingForSentinels, refused), false, nil
		}
		if err := r.rfHealer.DeletePod(master, rf); err != nil {
			return redisfailoverv1.Condition{}, false, err
		}
		return redisUpdated(redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonInProgress, fmt.Sprintf("Replacing the master %s", master)), true, nil
	}

	return redisUpdated(redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonWaitingForSentinels, refused), false, nil
}

func redisUpdated(status redisfailoverv1.ConditionStatus, reason, message string) redisfailoverv1.Condition {
	return redisfailoverv1.Condition{Status: status, Reason: reason, Message: message}
}

// sentinelAnswer gives the part of a hold message that says why the Sentinels
// hold a replacement. It leaves out the text of the error under the hold,
// which can change on each pass, for example with the local port of a
// timed-out connection. That text would rewrite the status, and log a change,
// on every pass. The Debug log has the full error.
func sentinelAnswer(err error) string {
	var hold *rfservice.SentinelHold
	if errors.As(err, &hold) {
		return hold.Reason
	}
	return "the operator could not get the pod addresses for the Sentinel check"
}

// syncHold says why a replica that is not in sync holds the next replacement.
// The message holds only facts that stay the same from pass to pass, so the
// status is written when the hold changes and not on each pass.
func syncHold(next, replica string, sync redis.ReplicaSync) redisfailoverv1.Condition {
	// In bootstrap mode every pod is a replica, so the pod that waits can be
	// the replica it waits on.
	if replica == next {
		replica = "it"
	}
	switch {
	case sync.MasterHost == redis.NoMasterYet:
		return redisUpdated(redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonSyncing,
			fmt.Sprintf("Holding %s until %s is told which Redis is its master", next, replica))
	case sync.MasterHost == "":
		// The pod answered as a master, so it reports neither a master nor a
		// sync count. A failover between the operator's reads does this.
		return redisUpdated(redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonSyncing,
			fmt.Sprintf("Holding %s until %s replicates from the master. It reports no master", next, replica))
	case sync.Stalled():
		return redisUpdated(redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonStalled,
			fmt.Sprintf("Holding %s: %s has not synced with %s after three or more attempts", next, replica, sync.MasterHost))
	case !sync.StallKnown():
		return redisUpdated(redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonSyncing,
			fmt.Sprintf("Holding %s until %s is in sync with %s. This Redis version does not report a stalled sync", next, replica, sync.MasterHost))
	default:
		return redisUpdated(redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonSyncing,
			fmt.Sprintf("Holding %s until %s is in sync with %s", next, replica, sync.MasterHost))
	}
}

// applyCredentialChange restarts the Redis pods that are not yet running the
// current pod template, so they pick up the password the failover is configured
// with.
//
// They go together, not one at a time. A pod that has restarted has the new
// requirepass and masterauth while one that has not has the old, so replication
// between them fails for as long as they disagree. Rolling them singly leaves
// the failover in that split for a whole reconcile at least: the pod that
// already restarted cannot sync, so it never reports ready, and the wait for it
// to become ready is what would drive the next restart. Nothing arrives to end
// it. Restarting together costs a short window with no Redis at all, which
// sentinel and the clients already handle, instead of a split that persists.
//
// While bootstrapping the pods replicate from the external node rather than from
// each other, so that split cannot arise there. They still go together: the
// authoritative data is on the bootstrap node, which the restart does not touch,
// so there is nothing to gain from drawing it out.
//
// Only pods on a stale template are restarted. If they all carry the current one
// and Redis still refuses the credential, restarting cannot help -- the secret
// itself is wrong, or its value never reached the config -- and repeating it
// would be an endless restart loop, so the refusal is returned instead.
func (r *RedisFailoverHandler) applyCredentialChange(rf *redisfailoverv1.RedisFailover, authErr error) error {
	logger := r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace)

	stale, err := r.rfChecker.GetRedisesPodsWithStalePassword(rf)
	if err != nil {
		return err
	}

	if len(stale) == 0 {
		logger.Errorf("Redis refuses the configured password on pods that already carry the current configuration, so restarting them will not help: %s", authErr.Error())
		return authErr
	}

	logger.Warningf("Redis is not using the password the failover is configured with, restarting %d pod(s) together to apply it: %s", len(stale), authErr.Error())

	// Every stale pod is attempted before anything is reported. Stopping at the
	// first failure would leave behind exactly the half-restarted failover this
	// goes to such lengths to avoid: some pods on the new password, some on the
	// old, and replication between them refused.
	var errs []error
	for _, pod := range stale {
		if err := r.rfHealer.DeletePod(pod, rf); err != nil {
			errs = append(errs, fmt.Errorf("restarting %s: %w", pod, err))
		}
	}

	return errors.Join(errs...)
}

// reportMasterUnknown records on the RedisFailover that the operator is holding
// off because it could not work out which node is the master.
//
// MasterKnown goes False and its message names the cause, which is the
// difference between a cluster that is visibly waiting on a named node and one
// that is merely down while a reconcile fails every thirty seconds with nothing
// to show for it.
//
// Only written when the state changes, since the condition would otherwise be
// rewritten on every pass for as long as it lasts. The cause can read
// differently from one pass to the next, so a hold already reported is left
// as it is. reportRunning sets it True again at the end of a pass that finds
// every pod Running.
func (r *RedisFailoverHandler) reportMasterUnknown(rf *redisfailoverv1.RedisFailover, cause error) {
	hold := redisfailoverv1.Condition{
		Type:               redisfailoverv1.ConditionMasterKnown,
		Status:             redisfailoverv1.ConditionFalse,
		ObservedGeneration: rf.GetObjectMeta().GetGeneration(),
		Reason:             redisfailoverv1.ReasonNodeNotInspected,
		Message:            fmt.Sprintf("Not choosing a master: a Redis node could not be inspected, so one of them may still be the master: %s", cause),
	}
	// A write that loses a conflict makes this decision again, against the
	// status that the API server holds.
	answers := func() []redisfailoverv1.Condition {
		if c := rf.Status.Condition(redisfailoverv1.ConditionMasterKnown); c != nil && c.Status == redisfailoverv1.ConditionFalse {
			return nil
		}
		return []redisfailoverv1.Condition{hold}
	}

	err := r.writeConditions(rf, false, answers)
	if err != nil {
		r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).
			Errorf("Error attempting to update RedisFailover Status: %s", err)
	}
}

// CheckAndHeal runs verifcation checks to ensure the RedisFailover is in an expected and healthy state.
// If the checks do not match up to expectations, an attempt will be made to "heal" the RedisFailover into a healthy state.
// Replacing a stale Sentinel sits outside the checks below, which stop as soon
// as the number of ready Sentinels disagrees with the spec. A Sentinel on an old
// pod template can be why it disagrees, and on `OnDelete` nothing else replaces
// one.
func (r *RedisFailoverHandler) CheckAndHeal(rf *redisfailoverv1.RedisFailover) error {
	healed := r.checkAndHeal(rf)

	// Run even when the heal failed, because what failed can be the Sentinel
	// that needs replacing: configuring an unreachable one fails every pass, so
	// skipping the replacement would skip it for as long as the pod stays
	// broken. Taking a Sentinel is safe to attempt here because
	// `CheckSentinelsCanSpareOne` decides it, not the success of the pass.
	replaced := r.UpdateSentinelPods(rf)

	if healed != nil {
		return healed
	}
	return replaced
}

func (r *RedisFailoverHandler) checkAndHeal(rf *redisfailoverv1.RedisFailover) error {
	if rf.Bootstrapping() {
		return r.checkAndHealBootstrapMode(rf)
	}

	// Number of redis is equal as the set on the RF spec
	// Number of sentinel is equal as the set on the RF spec
	// Check only one master
	// Number of redis master is 1
	// All redis slaves have the same master
	// All sentinels points to the same redis master
	// Sentinel has not death nodes
	// Sentinel knows the correct slave number

	if !r.rfChecker.IsRedisRunning(rf) {
		setRedisCheckerMetrics(r.mClient, "redis", rf.Namespace, rf.Name, metrics.REDIS_REPLICA_MISMATCH, metrics.NOT_APPLICABLE, errors.New("not all replicas running"))
		r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Debugf("Number of redis mismatch, waiting for redis statefulset reconcile")
		return nil
	}

	if !r.rfChecker.IsSentinelRunning(rf) {
		setRedisCheckerMetrics(r.mClient, "sentinel", rf.Namespace, rf.Name, metrics.SENTINEL_REPLICA_MISMATCH, metrics.NOT_APPLICABLE, errors.New("not all replicas running"))
		r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Debugf("Number of sentinel mismatch, waiting for sentinel deployment reconcile")
		return nil
	}

	nMasters, err := r.rfChecker.GetNumberMasters(rf)
	if err != nil && !redis.IsAuthError(err) {
		// The topology could not be established, so nothing below should act on
		// it. Say so on the resource: this hold has no time limit, and a node
		// that never answers keeps the failover here until someone intervenes.
		// Without this the only trace is a reconcile erroring every pass.
		r.reportMasterUnknown(rf, err)
		return err
	}
	if redis.IsAuthError(err) {
		// The running Redis is not using the password the failover is
		// configured with. Two ordinary actions leave it that way: adding
		// auth.secretPath to a running failover, and rotating the value in the
		// secret it names. In both the generated config carries the new
		// password and the running Redis does not, because it reads that config
		// only at startup.
		//
		// Nothing below can see past this. Every check authenticates, and the
		// rolling update that applies the new password sits behind all of them,
		// so the failover would wedge here and never reach its own repair.
		// Waiting does not help either, since the pods keep whatever they
		// started with.
		return r.applyCredentialChange(rf, err)
	}

	switch nMasters {
	case 0:
		setRedisCheckerMetrics(r.mClient, "redis", rf.Namespace, rf.Name, metrics.NO_MASTER, metrics.NOT_APPLICABLE, errors.New("no masters detected"))
		//when number of redis replicas is 1 , the redis is configured for standalone master mode
		//Configure to master
		if rf.Spec.Redis.Replicas == 1 {
			r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Infof("Resource spec with standalone master - operator will set the master")
			err = r.rfHealer.SetOldestAsMaster(rf)
			setRedisCheckerMetrics(r.mClient, "redis", rf.Namespace, rf.Name, metrics.NO_MASTER, metrics.NOT_APPLICABLE, err)
			if err != nil {
				r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Errorf("Error in Setting oldest Pod as master")
				return err
			}
			return nil
		}
		//During the First boot(New deployment or all pods of the statefulsets have restarted),
		//Sentinesl will not be able to choose the master , so operator should select a master
		//Also in scenarios where Sentinels is not in a position to choose a master like , No quorum reached
		//Operator can choose a master , These scenarios can be checked by asking the all the sentinels
		//if its in a postion to choose a master also check if the redis is configured with local host IP as master.
		r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Warningf("Number of Masters running is 0")
		maxUptime, err := r.rfChecker.GetMaxRedisPodTime(rf)
		if err != nil {
			return err
		}

		r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Infof("No master avaiable but max pod up time is : %f", maxUptime.Round(time.Second).Seconds())
		//Check If Sentinel has quorum to take a failover decision
		noqrm_cnt, err := r.rfChecker.CheckSentinelQuorum(rf)
		if err != nil {
			// Sentinels are not in a situation to choose a master we pick one
			r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Warningf("Quorum not available for sentinel to choose master,estimated unhealthy sentinels :%d , Operator to step-in", noqrm_cnt)
			err2 := r.rfHealer.SetOldestAsMaster(rf)
			setRedisCheckerMetrics(r.mClient, "redis", rf.Namespace, rf.Name, metrics.NO_MASTER, metrics.NOT_APPLICABLE, err2)
			if err2 != nil {
				r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Errorf("Error in Setting oldest Pod as master")
				return err2
			}
		} else {
			//sentinels are having a quorum to make a failover , but check if redis are not having local hostip (first boot) as master
			status, err2 := r.rfChecker.CheckIfMasterLocalhost(rf)
			if err2 != nil {
				r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Errorf("CheckIfMasterLocalhost failed retry later")
				return err2
			} else if status {
				// all avaialable redis pods have local host ip as master
				r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Errorf("all available redis is having local loop back as master , operator initiates master selection")
				err3 := r.rfHealer.SetOldestAsMaster(rf)
				setRedisCheckerMetrics(r.mClient, "redis", rf.Namespace, rf.Name, metrics.NO_MASTER, metrics.NOT_APPLICABLE, err3)
				if err3 != nil {
					r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Errorf("Error in Setting oldest Pod as master")
					return err3
				}

			} else {

				// We'll wait until failover is done
				r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Infof("no master found, wait until failover or fix manually")
				setRedisCheckerMetrics(r.mClient, "redis", rf.Namespace, rf.Name, metrics.NO_MASTER, metrics.NOT_APPLICABLE, errors.New("no master not fixed, wait until failover or fix manually"))
				return nil
			}

		}

	case 1:
		setRedisCheckerMetrics(r.mClient, "redis", rf.Namespace, rf.Name, metrics.NUMBER_OF_MASTERS, metrics.NOT_APPLICABLE, nil)
	default:
		setRedisCheckerMetrics(r.mClient, "redis", rf.Namespace, rf.Name, metrics.NUMBER_OF_MASTERS, metrics.NOT_APPLICABLE, errors.New("multiple masters detected"))
		return errors.New("more than one master, fix manually")
	}

	master, err := r.rfChecker.GetMasterIP(rf)
	if err != nil {
		return err
	}

	err = r.rfChecker.CheckAllSlavesFromMaster(master, rf)
	setRedisCheckerMetrics(r.mClient, "redis", rf.Namespace, rf.Name, metrics.SLAVE_WRONG_MASTER, metrics.NOT_APPLICABLE, err)
	if err != nil {
		r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Warningf("Slave not associated to master: %s", err.Error())
		if err = r.rfHealer.SetMasterOnAll(master, rf); err != nil {
			return err
		}
	}

	err = r.rfChecker.CheckNumberRedisConnectedSlaves(master, rf)
	setRedisCheckerMetrics(r.mClient, "redis", rf.Namespace, rf.Name, metrics.REDIS_SLAVES_NUMBER_CONNECTED_MISMATCH, metrics.NOT_APPLICABLE, err)
	if err != nil {
		r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Warningf("Master has wrong number of slaves: %s", err.Error())
		if err = r.rfHealer.ResetReplicaConnections(master, rf); err != nil {
			return err
		}
	}

	err = r.applyRedisCustomConfig(rf)
	setRedisCheckerMetrics(r.mClient, "redis", rf.Namespace, rf.Name, metrics.APPLY_REDIS_CONFIG, metrics.NOT_APPLICABLE, err)
	if err != nil {
		return err
	}

	masterReplaced, err := r.UpdateRedisesPods(rf)
	if err != nil {
		return err
	}
	// Everything below reads a failover that still had a master when this pass
	// began. Pointing the Sentinels at a master that is gone, and resetting the
	// ones whose counts no longer match, discards the replica list the promotion
	// needs, and a Sentinel rebuilds that list only from a master that answers.
	// The next pass sees what is actually there.
	if masterReplaced {
		return nil
	}

	sentinels, err := r.rfChecker.GetSentinelsIPs(rf)
	if err != nil {
		return err
	}

	port := rf.Spec.Redis.Port.ToString()
	sentinelPort := rf.Spec.Sentinel.Port.ToString()
	var monitorErrs []error
	for _, sip := range sentinels {
		err = r.rfChecker.CheckSentinelMonitor(sip, sentinelPort, master, port)
		setRedisCheckerMetrics(r.mClient, "sentinel", rf.Namespace, rf.Name, metrics.SENTINEL_WRONG_MASTER, sip, err)
		if err != nil {
			r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Warningf("Fixing sentinel not monitoring expected master: %s", err.Error())
			if err := r.rfHealer.NewSentinelMonitor(sip, master, rf); err != nil {
				monitorErrs = append(monitorErrs, fmt.Errorf("pointing sentinel %s at %s: %w", sip, master, err))
				// An answer refuses what was asked, and the rest would refuse it
				// for the same reason, whether that is an address Sentinel will
				// not accept or a password it will not take. Silence says nothing
				// about the next Sentinel, and the Sentinels after it are still
				// worth asking. See
				// docs/cir/CIR-008-hold-the-master-until-a-failover-could-succeed.md.
				if redis.IsServerRejection(err) {
					break
				}
			}
		}
	}

	// SENTINEL REMOVE drops the timings along with everything else a Sentinel
	// holds for mymaster, and checkAndHealSentinels is what puts
	// spec.sentinel.customConfig back. checkAndHealSentinels runs whatever any one
	// Sentinel did with its master, so a refusal costs that Sentinel its master
	// and not every Sentinel its settings.
	monitorErrs = append(monitorErrs, r.checkAndHealSentinels(rf, sentinels))
	return errors.Join(monitorErrs...)
}

// UpdateSentinelPods replaces at most one Sentinel running an old pod template.
//
// One per pass, so a failover never loses two at once, and only while enough of
// the others still agree on the master for a failover to carry.
//
// It records what it did, or why it held, in SentinelUpdated. A failed write
// of that condition does not fail the pass, because the next pass writes it.
func (r *RedisFailoverHandler) UpdateSentinelPods(rf *redisfailoverv1.RedisFailover) error {
	update, err := r.updateSentinelPods(rf)
	if err != nil {
		return err
	}
	r.recordUpdate(rf, "sentinel", update)
	update.Type = redisfailoverv1.ConditionSentinelUpdated
	update.ObservedGeneration = rf.GetObjectMeta().GetGeneration()
	if err := r.setConditions(rf, update); err != nil {
		r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).
			Errorf("Error attempting to update RedisFailover Status: %s", err)
	}
	return nil
}

func (r *RedisFailoverHandler) updateSentinelPods(rf *redisfailoverv1.RedisFailover) (redisfailoverv1.Condition, error) {
	if !rf.SentinelsAllowed() {
		// Written, so that an empty column means only that the operator has
		// not answered yet.
		return sentinelUpdated(redisfailoverv1.ConditionTrue, redisfailoverv1.ReasonDisabled, "Bootstrap mode runs no Sentinels"), nil
	}

	stale, err := r.staleSentinelPod(rf)
	if err != nil {
		return redisfailoverv1.Condition{}, err
	}
	if stale == "" {
		return sentinelUpdated(redisfailoverv1.ConditionTrue, redisfailoverv1.ReasonComplete, "Every Sentinel pod runs the current pod template"), nil
	}

	logger := r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace)

	master, masterPort, err := r.expectedMaster(rf)
	if err != nil {
		// A failover between masters has nothing to compare the Sentinels
		// against, which is ordinary and is not a pass to take one away in.
		logger.Debugf("Waiting to replace sentinel %s: %s", stale, err.Error())
		return sentinelUpdated(redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonNoAgreedMaster,
			fmt.Sprintf("Holding %s: the operator cannot find the master to compare the Sentinels with", stale)), nil
	}

	reporting, err := r.sentinelsReportingMaster(rf, master, masterPort)
	if err != nil {
		// Reading the Sentinels failed, which is not the same as the Sentinels
		// disagreeing. Reported, so the pass does not read as a healthy one.
		return redisfailoverv1.Condition{}, err
	}

	losing := int32(0)
	if reporting[stale] {
		losing = 1
	}

	if err := r.rfChecker.CheckSentinelsCanSpareOne(rf, int32(len(reporting)), losing); err != nil {
		logger.Debugf("Waiting to replace sentinel %s: %s", stale, err.Error())
		return sentinelUpdated(redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonCannotSpareOne,
			fmt.Sprintf("Holding %s: %s", stale, err.Error())), nil
	}

	if err := r.rfHealer.DeletePod(stale, rf); err != nil {
		return redisfailoverv1.Condition{}, err
	}
	return sentinelUpdated(redisfailoverv1.ConditionFalse, redisfailoverv1.ReasonInProgress, fmt.Sprintf("Replacing %s", stale)), nil
}

func sentinelUpdated(status redisfailoverv1.ConditionStatus, reason, message string) redisfailoverv1.Condition {
	return redisfailoverv1.Condition{Status: status, Reason: reason, Message: message}
}

// staleSentinelPod names the first Sentinel pod running something other than
// the set's current template, or "" when they all match.
//
// Asked before anything is read from Redis, because every failover answers this
// on every pass and almost all of them answer that nothing is stale.
func (r *RedisFailoverHandler) staleSentinelPod(rf *redisfailoverv1.RedisFailover) (string, error) {
	want, err := r.rfChecker.GetSentinelSetUpdateRevision(rf)
	if err != nil {
		return "", err
	}

	pods, err := r.rfChecker.GetSentinelsPods(rf)
	if err != nil {
		return "", err
	}

	for _, pod := range pods {
		revision, err := r.rfChecker.GetPodRevisionHash(pod, rf)
		if err != nil {
			return "", err
		}
		if revision != want {
			return pod, nil
		}
	}
	return "", nil
}

// expectedMaster addresses the Redis the Sentinels are meant to be watching.
//
// A bootstrapping failover has no master of its own: every one of its Redis
// instances replicates the external node, so none of them reports as one.
func (r *RedisFailoverHandler) expectedMaster(rf *redisfailoverv1.RedisFailover) (string, string, error) {
	if rf.Bootstrapping() {
		return rf.Spec.BootstrapNode.Host, rf.Spec.BootstrapNode.Port, nil
	}

	master, err := r.rfChecker.GetMasterIP(rf)
	if err != nil {
		return "", "", err
	}
	return master, rf.Spec.Redis.Port.ToString(), nil
}

// sentinelsReportingMaster names the Sentinels answering with the given master,
// which is what agreeing a failover depends on.
//
// Named rather than counted, because the gate needs to know whether the pod
// about to be replaced is among them. Read here rather than taken from the pass
// that repoints them, so it holds when the pod is taken.
func (r *RedisFailoverHandler) sentinelsReportingMaster(rf *redisfailoverv1.RedisFailover, master, masterPort string) (map[string]bool, error) {
	addresses, err := r.rfChecker.GetSentinelsAddresses(rf)
	if err != nil {
		return nil, err
	}

	reporting := map[string]bool{}
	sentinelPort := rf.Spec.Sentinel.Port.ToString()
	for pod, sip := range addresses {
		if err := r.rfChecker.CheckSentinelMonitor(sip, sentinelPort, master, masterPort); err == nil {
			reporting[pod] = true
		}
	}
	return reporting, nil
}

func (r *RedisFailoverHandler) checkAndHealBootstrapMode(rf *redisfailoverv1.RedisFailover) error {

	if !r.rfChecker.IsRedisRunning(rf) {
		setRedisCheckerMetrics(r.mClient, "redis", rf.Namespace, rf.Name, metrics.REDIS_REPLICA_MISMATCH, metrics.NOT_APPLICABLE, errors.New("not all replicas running"))
		r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Debugf("Number of redis mismatch, waiting for redis statefulset reconcile")
		return nil
	}

	// Bootstrapping never reaches the credential handling in CheckAndHeal, which
	// returns here on its first line, and UpdateRedisesPods below authenticates.
	// Without this a password change wedges the failover at that call exactly as
	// it used to everywhere else.
	//
	// GetNumberMasters serves as the probe: it asks every pod and reports a
	// refusal only when none of them answered, so a pod that is merely
	// unreachable does not trigger a restart. Its count is meaningless while
	// bootstrapping, since every pod is a replica of the external node by
	// design, and is deliberately ignored.
	if _, err := r.rfChecker.GetNumberMasters(rf); err != nil {
		if redis.IsAuthError(err) {
			return r.applyCredentialChange(rf, err)
		}
		// Any other failure belongs to the calls below, which report what they
		// cannot do. Recording it keeps a probe that failed from reading like
		// one that found nothing wrong.
		r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Debugf("Could not probe for a refused credential, carrying on: %v", err)
	}

	if _, err := r.UpdateRedisesPods(rf); err != nil {
		return err
	}
	err := r.applyRedisCustomConfig(rf)
	setRedisCheckerMetrics(r.mClient, "redis", rf.Namespace, rf.Name, metrics.APPLY_REDIS_CONFIG, metrics.NOT_APPLICABLE, err)
	if err != nil {
		return err
	}

	bootstrapSettings := rf.Spec.BootstrapNode
	err = r.rfHealer.SetExternalMasterOnAll(bootstrapSettings.Host, bootstrapSettings.Port, rf)
	setRedisCheckerMetrics(r.mClient, "redis", rf.Namespace, rf.Name, metrics.APPLY_EXTERNAL_MASTER, metrics.NOT_APPLICABLE, err)
	if err != nil {
		return err
	}

	if rf.SentinelsAllowed() {
		if !r.rfChecker.IsSentinelRunning(rf) {
			setRedisCheckerMetrics(r.mClient, "sentinel", rf.Namespace, rf.Name, metrics.SENTINEL_REPLICA_MISMATCH, metrics.NOT_APPLICABLE, errors.New("not all replicas running"))
			r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Debugf("Number of sentinel mismatch, waiting for sentinel deployment reconcile")
			return nil
		}

		sentinels, err := r.rfChecker.GetSentinelsIPs(rf)
		if err != nil {
			return err
		}
		sentinelPort := rf.Spec.Sentinel.Port.ToString()
		var monitorErrs []error
		for _, sip := range sentinels {
			err = r.rfChecker.CheckSentinelMonitor(sip, sentinelPort, bootstrapSettings.Host, bootstrapSettings.Port)
			setRedisCheckerMetrics(r.mClient, "sentinel", rf.Namespace, rf.Name, metrics.SENTINEL_WRONG_MASTER, sip, err)
			if err != nil {
				r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Warningf("Fixing sentinel not monitoring expected master: %s", err.Error())
				if err := r.rfHealer.NewSentinelMonitorWithPort(sip, bootstrapSettings.Host, bootstrapSettings.Port, rf); err != nil {
					monitorErrs = append(monitorErrs, fmt.Errorf("pointing sentinel %s at %s: %w", sip, bootstrapSettings.Host, err))
					if redis.IsServerRejection(err) {
						break
					}
				}
			}
		}

		// A failover following an external master loses its timings to
		// SENTINEL REMOVE exactly as any other does, so the settings are applied
		// whatever any one Sentinel did with its master.
		monitorErrs = append(monitorErrs, r.checkAndHealSentinels(rf, sentinels))
		return errors.Join(monitorErrs...)
	}
	return nil
}

func (r *RedisFailoverHandler) applyRedisCustomConfig(rf *redisfailoverv1.RedisFailover) error {
	redises, err := r.rfChecker.GetRedisesIPs(rf)
	if err != nil {
		return err
	}
	for _, rip := range redises {
		if err := r.rfHealer.SetRedisCustomConfig(rip, rf); err != nil {
			return err
		}
	}
	return nil
}

func (r *RedisFailoverHandler) checkAndHealSentinels(rf *redisfailoverv1.RedisFailover, sentinels []string) error {
	sentinelPort := rf.Spec.Sentinel.Port.ToString()
	var errs []error
	for _, sip := range sentinels {
		err := r.rfChecker.CheckSentinelNumberInMemory(sip, rf)
		setRedisCheckerMetrics(r.mClient, "sentinel", rf.Namespace, rf.Name, metrics.SENTINEL_NUMBER_IN_MEMORY_MISMATCH, sip, err)
		if err != nil {
			r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Warningf("Sentinel %s mismatch number of sentinels in memory. resetting", sip)
			if err := r.rfHealer.RestoreSentinel(sip, sentinelPort); err != nil {
				errs = append(errs, fmt.Errorf("resetting sentinel %s: %w", sip, err))
			}
		}

	}
	for _, sip := range sentinels {
		err := r.rfChecker.CheckSentinelSlavesNumberInMemory(sip, rf)
		setRedisCheckerMetrics(r.mClient, "sentinel", rf.Namespace, rf.Name, metrics.REDIS_SLAVES_NUMBER_IN_MEMORY_MISMATCH, sip, err)
		if err != nil {
			r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Warningf("Sentinel %s mismatch number of expected slaves in memory. resetting", sip)
			if err := r.rfHealer.RestoreSentinel(sip, sentinelPort); err != nil {
				errs = append(errs, fmt.Errorf("resetting sentinel %s: %w", sip, err))
			}
		}
	}
	for _, sip := range sentinels {
		err := r.rfHealer.SetSentinelCustomConfig(sip, rf)
		setRedisCheckerMetrics(r.mClient, "sentinel", rf.Namespace, rf.Name, metrics.APPLY_SENTINEL_CONFIG, sip, err)
		if err != nil {
			errs = append(errs, fmt.Errorf("applying sentinel config to %s: %w", sip, err))
		}
	}
	return errors.Join(errs...)
}

func setRedisCheckerMetrics(metricsClient metrics.Recorder, mode /* redis or sentinel? */ string, rfNamespace string, rfName string, property string, IP string, err error) {
	if mode == "sentinel" {
		if err != nil {
			metricsClient.RecordSentinelCheck(rfNamespace, rfName, property, IP, metrics.STATUS_UNHEALTHY)
		} else {
			metricsClient.RecordSentinelCheck(rfNamespace, rfName, property, IP, metrics.STATUS_HEALTHY)
		}

	} else if mode == "redis" {
		if err != nil {
			metricsClient.RecordRedisCheck(rfNamespace, rfName, property, IP, metrics.STATUS_UNHEALTHY)
		} else {
			metricsClient.RecordRedisCheck(rfNamespace, rfName, property, IP, metrics.STATUS_HEALTHY)
		}
	}
}
