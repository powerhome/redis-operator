package service

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	redisfailoverv1 "github.com/spotahome/redis-operator/api/redisfailover/v1"
	"github.com/spotahome/redis-operator/log"
	"github.com/spotahome/redis-operator/service/k8s"
	"github.com/spotahome/redis-operator/service/redis"
	v1 "k8s.io/api/core/v1"
)

// RedisFailoverHeal defines the interface able to fix the problems on the redis failovers
type RedisFailoverHeal interface {
	MakeMaster(ip string, rFailover *redisfailoverv1.RedisFailover) error
	ResetReplicaConnections(ip string, rFailover *redisfailoverv1.RedisFailover) error
	SetOldestAsMaster(rFailover *redisfailoverv1.RedisFailover) error
	SetMasterOnAll(masterIP string, rFailover *redisfailoverv1.RedisFailover) error
	SetExternalMasterOnAll(masterIP string, masterPort string, rFailover *redisfailoverv1.RedisFailover) error
	NewSentinelMonitor(ip string, monitor string, rFailover *redisfailoverv1.RedisFailover) error
	NewSentinelMonitorWithPort(ip string, monitor string, port string, rFailover *redisfailoverv1.RedisFailover) error
	RestoreSentinel(ip string, port string) error
	SetSentinelCustomConfig(ip string, rFailover *redisfailoverv1.RedisFailover) error
	SetRedisCustomConfig(ip string, rFailover *redisfailoverv1.RedisFailover) error
	DeletePod(podName string, rFailover *redisfailoverv1.RedisFailover) error
	HandOverTheMaster(ip string, sentinelIPs []string, rFailover *redisfailoverv1.RedisFailover) error
	ResumeMasterWrites(ip string, rFailover *redisfailoverv1.RedisFailover) error
}

// Default timings for handing the master over, used when the corresponding
// HandoverTimings value is unset. Settled in
// docs/cir/CIR-018-hand-the-master-over-before-replacing-it.md.
const (
	DefaultWritePauseWindow              = 40 * time.Second
	DefaultReplicaAcknowledgementTimeout = 2 * time.Second
	DefaultReplicaAcknowledgementPoll    = 50 * time.Millisecond
	DefaultMasterStepsDownTimeout        = 20 * time.Second
	DefaultMasterStepsDownPoll           = 200 * time.Millisecond
)

// ErrPromotionUnderWay marks a handover a Sentinel may be part way through,
// whether it accepted the failover or never said. A write the master answers
// while Sentinel promotes a replica is discarded when Sentinel demotes it, so
// the master stays paused, and Redis lifts the pause when the window expires.
var ErrPromotionUnderWay = errors.New("a sentinel is promoting a replica")

// HandoverTimings bounds each step of handing the master over to a replica.
type HandoverTimings struct {
	WritePauseWindow              time.Duration
	ReplicaAcknowledgementTimeout time.Duration
	ReplicaAcknowledgementPoll    time.Duration
	MasterStepsDownTimeout        time.Duration
	MasterStepsDownPoll           time.Duration
}

func (t HandoverTimings) orDefaults() HandoverTimings {
	if t.WritePauseWindow <= 0 {
		t.WritePauseWindow = DefaultWritePauseWindow
	}
	if t.ReplicaAcknowledgementTimeout <= 0 {
		t.ReplicaAcknowledgementTimeout = DefaultReplicaAcknowledgementTimeout
	}
	if t.ReplicaAcknowledgementPoll <= 0 {
		t.ReplicaAcknowledgementPoll = DefaultReplicaAcknowledgementPoll
	}
	if t.MasterStepsDownTimeout <= 0 {
		t.MasterStepsDownTimeout = DefaultMasterStepsDownTimeout
	}
	if t.MasterStepsDownPoll <= 0 {
		t.MasterStepsDownPoll = DefaultMasterStepsDownPoll
	}
	return t
}

// HealerOption configures a RedisFailoverHealer.
type HealerOption func(*RedisFailoverHealer)

// WithHandoverTimings bounds each step of handing the master over. Every unset
// field takes the Default beside it.
func WithHandoverTimings(timings HandoverTimings) HealerOption {
	return func(r *RedisFailoverHealer) {
		r.handover = timings.orDefaults()
	}
}

// RedisFailoverHealer is our implementation of RedisFailoverCheck interface
type RedisFailoverHealer struct {
	k8sService  k8s.Services
	redisClient redis.Client
	logger      log.Logger
	handover    HandoverTimings
}

// NewRedisFailoverHealer creates an object of the RedisFailoverChecker struct
func NewRedisFailoverHealer(k8sService k8s.Services, redisClient redis.Client, logger log.Logger, opts ...HealerOption) *RedisFailoverHealer {
	logger = logger.With("service", "redis.healer")
	healer := &RedisFailoverHealer{
		k8sService:  k8sService,
		redisClient: redisClient,
		logger:      logger,
		handover:    HandoverTimings{}.orDefaults(),
	}
	for _, opt := range opts {
		opt(healer)
	}
	return healer
}

func (r *RedisFailoverHealer) setMasterLabelIfNecessary(namespace string, pod v1.Pod) error {
	for labelKey, labelValue := range pod.ObjectMeta.Labels {
		if labelKey == redisRoleLabelKey && labelValue == redisRoleLabelMaster {
			return nil
		}
	}
	return r.k8sService.UpdatePodLabels(namespace, pod.ObjectMeta.Name, generateRedisMasterRoleLabel())
}

func (r *RedisFailoverHealer) setSlaveLabelIfNecessary(namespace string, pod v1.Pod) error {
	for labelKey, labelValue := range pod.ObjectMeta.Labels {
		if labelKey == redisRoleLabelKey && labelValue == redisRoleLabelSlave {
			return nil
		}
	}
	return r.k8sService.UpdatePodLabels(namespace, pod.ObjectMeta.Name, generateRedisSlaveRoleLabel())
}

func (r *RedisFailoverHealer) MakeMaster(ip string, rf *redisfailoverv1.RedisFailover) error {
	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return err
	}

	port := rf.Spec.Redis.Port.ToString()
	err = r.redisClient.MakeMaster(ip, port, password)
	if err != nil {
		return err
	}

	rps, err := r.k8sService.GetStatefulSetPods(rf.Namespace, GetRedisName(rf))
	if err != nil {
		return err
	}
	for _, rp := range rps.Items {
		if rp.Status.PodIP == ip {
			return r.setMasterLabelIfNecessary(rf.Namespace, rp)
		}
	}
	return nil
}

func (r *RedisFailoverHealer) ResetReplicaConnections(ip string, rf *redisfailoverv1.RedisFailover) error {
	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return err
	}

	port := rf.Spec.Redis.Port.ToString()
	err = r.redisClient.ResetReplicaConnections(ip, port, password)
	if err != nil {
		return err
	}

	return nil
}

// SetOldestAsMaster puts all redis to the same master, choosen by order of appearance
func (r *RedisFailoverHealer) SetOldestAsMaster(rf *redisfailoverv1.RedisFailover) error {
	ssp, err := r.k8sService.GetStatefulSetPods(rf.Namespace, GetRedisName(rf))
	if err != nil {
		return err
	}
	if len(ssp.Items) < 1 {
		return errors.New("number of redis pods are 0")
	}

	// Order the pods so we start by the oldest one
	sort.Slice(ssp.Items, func(i, j int) bool {
		return ssp.Items[i].CreationTimestamp.Before(&ssp.Items[j].CreationTimestamp)
	})

	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return err
	}

	port := rf.Spec.Redis.Port.ToString()
	newMasterIP := ""
	// A pod that could not be demoted is still a master. Carrying on demotes as
	// many of the rest as possible, which is the best available outcome, but the
	// caller has to be told: reporting success here leaves the failover with
	// more than one master and nothing looking for it. Every failure is kept,
	// since each one is a node still acting as a master.
	var demotionErr error
	for _, pod := range ssp.Items {
		if newMasterIP == "" {
			newMasterIP = pod.Status.PodIP
			r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Infof("New master is %s with ip %s", pod.Name, newMasterIP)
			if err := r.redisClient.MakeMaster(newMasterIP, port, password); err != nil {
				newMasterIP = ""
				r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Errorf("Make new master failed, master ip: %s, error: %v", pod.Status.PodIP, err)
				continue
			}

			err = r.setMasterLabelIfNecessary(rf.Namespace, pod)
			if err != nil {
				return err
			}

			newMasterIP = pod.Status.PodIP
		} else {
			r.logger.Infof("Making pod %s slave of %s", pod.Name, newMasterIP)
			if err := r.redisClient.MakeSlaveOfWithPort(pod.Status.PodIP, port, newMasterIP, port, password); err != nil {
				r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Errorf("Make slave failed, slave pod ip: %s, master ip: %s, error: %v", pod.Status.PodIP, newMasterIP, err)
				demotionErr = errors.Join(demotionErr, err)
				continue
			}

			err = r.setSlaveLabelIfNecessary(rf.Namespace, pod)
			if err != nil {
				return err
			}
		}
	}
	if newMasterIP == "" {
		return errors.New("SetOldestAsMaster- unable to set master")
	}

	return demotionErr
}

// SetMasterOnAll puts all redis nodes as a slave of a given master
func (r *RedisFailoverHealer) SetMasterOnAll(masterIP string, rf *redisfailoverv1.RedisFailover) error {
	ssp, err := r.k8sService.GetStatefulSetPods(rf.Namespace, GetRedisName(rf))
	if err != nil {
		return err
	}

	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return err
	}

	port := rf.Spec.Redis.Port.ToString()
	for _, pod := range ssp.Items {
		//During this configuration process if there is a new master selected , bailout
		isMaster, err := r.redisClient.IsMaster(masterIP, port, password)
		if err != nil || !isMaster {
			r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Errorf("check master failed maybe this node is not ready(ip changed), or sentinel made a switch: %s", masterIP)
			return err
		} else {
			if pod.Status.PodIP == masterIP {
				continue
			}
			r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Infof("Making pod %s slave of %s", pod.Name, masterIP)
			if err := r.redisClient.MakeSlaveOfWithPort(pod.Status.PodIP, port, masterIP, port, password); err != nil {
				r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Errorf("Make slave failed, slave ip: %s, master ip: %s, error: %v", pod.Status.PodIP, masterIP, err)
				return err
			}

			err = r.setSlaveLabelIfNecessary(rf.Namespace, pod)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// SetExternalMasterOnAll puts all redis nodes as a slave of a given master outside of
// the current RedisFailover instance
func (r *RedisFailoverHealer) SetExternalMasterOnAll(masterIP, masterPort string, rf *redisfailoverv1.RedisFailover) error {
	ssp, err := r.k8sService.GetStatefulSetPods(rf.Namespace, GetRedisName(rf))
	if err != nil {
		return err
	}

	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return err
	}

	port := rf.Spec.Redis.Port.ToString()

	// A pod that cannot be reached is recorded and the loop carries on, so one
	// unreachable pod does not stop the rest being demoted and relabelled. Every
	// failure is joined into the returned error.
	var demotionErr error
	for _, pod := range ssp.Items {
		r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Infof("Making pod %s slave of %s:%s", pod.Name, masterIP, masterPort)
		if err := r.redisClient.MakeSlaveOfWithPort(pod.Status.PodIP, port, masterIP, masterPort, password); err != nil {
			demotionErr = errors.Join(demotionErr, err)
			continue
		}

		// Every pod here follows a master outside this set, so none of them is
		// this failover's master. The label comes after the demotion, so a pod
		// that failed to demote keeps its old label rather than claiming a state
		// it never reached.
		if err := r.setSlaveLabelIfNecessary(rf.Namespace, pod); err != nil {
			demotionErr = errors.Join(demotionErr, err)
		}
	}
	return demotionErr
}

// NewSentinelMonitor changes the master that Sentinel has to monitor
func (r *RedisFailoverHealer) NewSentinelMonitor(ip string, monitor string, rf *redisfailoverv1.RedisFailover) error {
	quorum := strconv.Itoa(int(getQuorum(rf)))

	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return err
	}

	port := rf.Spec.Redis.Port.ToString()
	sentinelPort := rf.Spec.Sentinel.Port.ToString()
	return r.redisClient.MonitorRedisWithPort(ip, monitor, port, quorum, password, sentinelPort)
}

// NewSentinelMonitorWithPort changes the master that Sentinel has to monitor by the provided IP and Port
func (r *RedisFailoverHealer) NewSentinelMonitorWithPort(ip string, monitor string, monitorPort string, rf *redisfailoverv1.RedisFailover) error {
	quorum := strconv.Itoa(int(getQuorum(rf)))

	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return err
	}
	sentinelPort := rf.Spec.Sentinel.Port.ToString()
	return r.redisClient.MonitorRedisWithPort(ip, monitor, monitorPort, quorum, password, sentinelPort)
}

// RestoreSentinel clear the number of sentinels on memory
func (r *RedisFailoverHealer) RestoreSentinel(ip string, sentinelPort string) error {
	r.logger.Debugf("Restoring sentinel %s on port %s", ip, sentinelPort)
	return r.redisClient.ResetSentinel(ip, sentinelPort)
}

// SetSentinelCustomConfig will call sentinel to set the configuration given in config
func (r *RedisFailoverHealer) SetSentinelCustomConfig(ip string, rf *redisfailoverv1.RedisFailover) error {
	r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Debugf("Setting the custom config on sentinel %s...", ip)
	sentinelPort := rf.Spec.Sentinel.Port.ToString()
	return r.redisClient.SetCustomSentinelConfig(ip, sentinelPort, rf.Spec.Sentinel.CustomConfig)
}

// SetRedisCustomConfig will call redis to set the configuration given in config
func (r *RedisFailoverHealer) SetRedisCustomConfig(ip string, rf *redisfailoverv1.RedisFailover) error {
	r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace).Debugf("Setting the custom config on redis %s...", ip)

	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return err
	}

	port := rf.Spec.Redis.Port.ToString()
	return r.redisClient.SetCustomRedisConfig(ip, port, rf.Spec.Redis.CustomConfig, password)
}

// DeletePod delete a failing pod so kubernetes relaunch it again
func (r *RedisFailoverHealer) DeletePod(podName string, rFailover *redisfailoverv1.RedisFailover) error {
	r.logger.WithField("redisfailover", rFailover.ObjectMeta.Name).WithField("namespace", rFailover.ObjectMeta.Namespace).Infof("Deleting pods %s...", podName)
	return r.k8sService.DeletePod(rFailover.Namespace, podName)
}

// HandOverTheMaster returns once a Sentinel has promoted one of the master's
// replicas and the master reports itself a replica. Writes are still paused when
// it returns, and ResumeMasterWrites lifts the pause. It refuses where a replica
// does not acknowledge in time, where every Sentinel refuses the failover, and
// where the master keeps the role. An error wrapping ErrPromotionUnderWay says
// a Sentinel may be promoting a replica, and the caller leaves writes paused.
// See
// docs/cir/CIR-018-hand-the-master-over-before-replacing-it.md.
func (r *RedisFailoverHealer) HandOverTheMaster(ip string, sentinelIPs []string, rf *redisfailoverv1.RedisFailover) error {
	logger := r.logger.WithField("redisfailover", rf.ObjectMeta.Name).WithField("namespace", rf.ObjectMeta.Namespace)
	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return err
	}
	port := rf.Spec.Redis.Port.ToString()

	pauseEnds, err := r.drainTheMaster(ip, port, password, logger)
	if err != nil {
		return err
	}
	if err := r.askForAFailover(sentinelIPs, rf); err != nil {
		return err
	}
	if err := r.waitForTheMasterToStepDown(ip, port, password, pauseEnds, logger); err != nil {
		if err := r.recordAPromotionTheMasterIgnored(ip, port, password, sentinelIPs, rf, pauseEnds, err, logger); err != nil {
			return fmt.Errorf("%w: %w", ErrPromotionUnderWay, err)
		}
	}
	return nil
}

// recordAPromotionTheMasterIgnored makes the paused master a replica of
// whatever the Sentinels monitor instead of it, and answers with the caller's
// own error where they still monitor it. See
// docs/cir/CIR-018-hand-the-master-over-before-replacing-it.md, and ADR-001 for
// what the operator may record.
func (r *RedisFailoverHealer) recordAPromotionTheMasterIgnored(ip, port, password string, sentinelIPs []string, rf *redisfailoverv1.RedisFailover, pauseEnds time.Time, stepDown error, logger log.Logger) error {
	sentinelPort := rf.Spec.Sentinel.Port.ToString()
	for _, sentinelIP := range sentinelIPs {
		// Past the pause the master answers writes again, and making it a
		// replica would discard them. A failover that needs repair is visible;
		// a discarded write is not.
		if time.Now().After(pauseEnds) {
			return stepDown
		}
		promotedIP, promotedPort, err := r.redisClient.GetSentinelMonitor(sentinelIP, sentinelPort)
		if err != nil {
			continue
		}
		if promotedIP == ip {
			continue
		}
		promoted, err := r.redisClient.IsMaster(promotedIP, promotedPort, password)
		if err != nil || !promoted {
			continue
		}
		if err := r.redisClient.MakeSlaveOfWithPort(ip, port, promotedIP, promotedPort, password); err != nil {
			return fmt.Errorf("%w, and %s could not be made its replica: %w", stepDown, ip, err)
		}
		logger.Infof("Sentinel %s monitors %s, so %s is now its replica", sentinelIP, promotedIP, ip)
		return nil
	}
	return stepDown
}

// drainTheMaster stops the master taking writes and returns once its replicas
// hold every write it answered, with the moment Redis lifts the pause by
// itself.
func (r *RedisFailoverHealer) drainTheMaster(ip, port, password string, logger log.Logger) (time.Time, error) {
	attached, err := r.redisClient.GetReplicationProgress(ip, port, password)
	if err != nil {
		return time.Time{}, err
	}
	if len(attached.Replicas) == 0 {
		return time.Time{}, errors.New("no replica is attached to the master, so no replica can hold its writes")
	}
	if _, promotable := replicasBehind(attached); promotable == 0 {
		return time.Time{}, fmt.Errorf("every replica of %s is taking its first copy of the dataset, so sentinel can promote none of them", ip)
	}

	if err := r.redisClient.PauseWrites(ip, port, password, r.handover.WritePauseWindow); err != nil {
		return time.Time{}, fmt.Errorf("%s did not pause its writes, which needs redis 6.2 or newer: %w", ip, err)
	}
	pauseEnds := time.Now().Add(r.handover.WritePauseWindow)

	if err := r.waitForTheReplicasToCatchUp(ip, port, password, pauseEnds, logger); err != nil {
		return pauseEnds, err
	}
	return pauseEnds, nil
}

// waitForTheReplicasToCatchUp returns once every replica Sentinel could
// promote has acknowledged everything the master holds. The master is paused,
// so its offset moves only by the keepalives it sends its replicas, and a
// replica that reaches it stays level.
func (r *RedisFailoverHealer) waitForTheReplicasToCatchUp(ip, port, password string, pauseEnds time.Time, logger log.Logger) error {
	start := time.Now()
	deadline := start.Add(r.handover.ReplicaAcknowledgementTimeout)
	if deadline.After(pauseEnds) {
		deadline = pauseEnds
	}

	for {
		progress, err := r.redisClient.GetReplicationProgress(ip, port, password)
		if err != nil {
			return err
		}
		behind, promotable := replicasBehind(progress)
		if promotable == 0 {
			return fmt.Errorf("every replica of %s is taking its first copy of the dataset, so sentinel can promote none of them", ip)
		}
		if len(behind) == 0 {
			logger.Infof("Master %s is not taking writes, and its %d replicas hold every write it answered", ip, promotable)
			return nil
		}
		if time.Now().After(deadline) {
			waited := time.Since(start).Round(time.Millisecond)
			return fmt.Errorf("%s answered writes that %s has not acknowledged, across %s", ip, strings.Join(behind, " and "), waited)
		}
		time.Sleep(r.handover.ReplicaAcknowledgementPoll)
	}
}

// replicasBehind names the replicas that have not acknowledged everything the
// master holds, and counts the replicas Sentinel could promote at all. A
// replica taking its first copy of the dataset is neither: Sentinel does not
// promote one, so the master's writes do not have to reach it.
func replicasBehind(progress redis.ReplicationProgress) (behind []string, promotable int) {
	for _, replica := range progress.Replicas {
		if replica.Syncing {
			continue
		}
		promotable++
		if replica.Offset < progress.Offset {
			behind = append(behind, fmt.Sprintf("%s (%d bytes behind)", replica.Address, progress.Offset-replica.Offset))
		}
	}
	return behind, promotable
}

// askForAFailover returns once a Sentinel has accepted the promotion of one of
// the master's replicas. An error wrapping ErrPromotionUnderWay says a Sentinel
// may be promoting one without having told the operator so, and the caller
// leaves writes paused on it.
func (r *RedisFailoverHealer) askForAFailover(sentinelIPs []string, rf *redisfailoverv1.RedisFailover) error {
	if len(sentinelIPs) == 0 {
		return errors.New("no sentinel is running to promote a replica")
	}
	port := rf.Spec.Sentinel.Port.ToString()
	var refusals, unanswered []string
	for _, sentinelIP := range sentinelIPs {
		err := r.redisClient.StartFailover(sentinelIP, port)
		if err == nil {
			return nil
		}
		// A Sentinel already promoting a replica refuses the command while doing
		// what the command asked for, and no other Sentinel has to be asked.
		if redis.IsFailoverUnderWay(err) {
			return fmt.Errorf("%w: %s is already promoting one", ErrPromotionUnderWay, sentinelIP)
		}
		// Any other reply refuses the failover and leaves nothing in motion, so
		// this Sentinel promoted nothing and the next is still worth asking.
		if redis.IsServerRejection(err) {
			refusals = append(refusals, fmt.Sprintf("%s: %s", sentinelIP, err.Error()))
			continue
		}
		// What is left leaves the request unaccounted for. Sentinel answers
		// SENTINEL FAILOVER once it has accepted the failover, so a request that
		// never arrived and an answer that never came back read the same here.
		unanswered = append(unanswered, fmt.Sprintf("%s: %s", sentinelIP, err.Error()))
	}
	// Where no Sentinel accepted and one was never heard from, the master stays
	// paused. A write it answers while a Sentinel demotes it is discarded, and
	// the pause costs reads nothing and expires by itself.
	if len(unanswered) > 0 {
		return fmt.Errorf("%w: %s did not say whether it accepted the failover", ErrPromotionUnderWay, strings.Join(unanswered, "; "))
	}
	return fmt.Errorf("every sentinel refused to promote a replica (%s)", strings.Join(refusals, "; "))
}

func (r *RedisFailoverHealer) waitForTheMasterToStepDown(ip, port, password string, pauseEnds time.Time, logger log.Logger) error {
	start := time.Now()
	deadline := start.Add(r.handover.MasterStepsDownTimeout)
	if deadline.After(pauseEnds) {
		deadline = pauseEnds
	}
	var unanswered error
	for {
		isMaster, err := r.redisClient.IsMaster(ip, port, password)
		if err == nil && !isMaster {
			logger.Infof("Master %s has stepped down and a replica holds its writes", ip)
			return nil
		}
		// A Redis that does not answer has not been shown to have stepped down,
		// so the wait runs to its deadline. Concluding from one failed answer
		// abandons a promotion that is still under way.
		unanswered = err
		if time.Now().After(deadline) {
			waited := time.Since(start).Round(time.Millisecond)
			if unanswered != nil {
				return fmt.Errorf("%s did not say whether it still holds the master role, across %s: %w", ip, waited, unanswered)
			}
			return fmt.Errorf("%s still holds the master role %s after a sentinel took the failover", ip, waited)
		}
		time.Sleep(r.handover.MasterStepsDownPoll)
	}
}

// ResumeMasterWrites lets a master take writes again. It is safe to call on a
// Redis that is not paused.
func (r *RedisFailoverHealer) ResumeMasterWrites(ip string, rf *redisfailoverv1.RedisFailover) error {
	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return err
	}
	return r.redisClient.ResumeWrites(ip, rf.Spec.Redis.Port.ToString(), password)
}
