package service

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	redisfailoverv1 "github.com/spotahome/redis-operator/api/redisfailover/v1"
	"github.com/spotahome/redis-operator/log"
	"github.com/spotahome/redis-operator/metrics"
	"github.com/spotahome/redis-operator/operator/redisfailover/util"
	"github.com/spotahome/redis-operator/service/k8s"
	"github.com/spotahome/redis-operator/service/redis"
)

// RedisFailoverCheck defines the interface able to check the correct status of a redis failover
type RedisFailoverCheck interface {
	CheckRedisNumber(rFailover *redisfailoverv1.RedisFailover) error
	CheckAllSlavesFromMaster(master string, rFailover *redisfailoverv1.RedisFailover) error
	CheckSentinelNumberInMemory(sentinel string, rFailover *redisfailoverv1.RedisFailover) error
	CheckNumberRedisConnectedSlaves(masterIP string, rFailover *redisfailoverv1.RedisFailover) error
	CheckSentinelSlavesNumberInMemory(sentinel string, rFailover *redisfailoverv1.RedisFailover) error
	CheckSentinelQuorum(rFailover *redisfailoverv1.RedisFailover) (int, error)
	CheckSentinelsCanFailover(rFailover *redisfailoverv1.RedisFailover, podBeingReplaced string) error
	CheckIfMasterLocalhost(rFailover *redisfailoverv1.RedisFailover) (bool, error)
	CheckSentinelMonitor(sentinel string, sentinelPort string, monitor ...string) error
	GetMasterIP(rFailover *redisfailoverv1.RedisFailover) (string, error)
	GetNumberMasters(rFailover *redisfailoverv1.RedisFailover) (int, error)
	GetRedisesIPs(rFailover *redisfailoverv1.RedisFailover) ([]string, error)
	GetRedisesAddresses(rFailover *redisfailoverv1.RedisFailover) (map[string]string, error)
	GetSentinelsIPs(rFailover *redisfailoverv1.RedisFailover) ([]string, error)
	GetSentinelsAddresses(rFailover *redisfailoverv1.RedisFailover) (map[string]string, error)
	GetMaxRedisPodTime(rFailover *redisfailoverv1.RedisFailover) (time.Duration, error)
	GetRedisesPodsWithStalePassword(rFailover *redisfailoverv1.RedisFailover) ([]string, error)
	GetRedisesSlavesPods(rFailover *redisfailoverv1.RedisFailover) ([]string, error)
	GetRedisesMasterPod(rFailover *redisfailoverv1.RedisFailover) (string, error)
	GetStatefulSetUpdateRevision(rFailover *redisfailoverv1.RedisFailover) (string, error)
	GetSentinelSetUpdateRevision(rFailover *redisfailoverv1.RedisFailover) (string, error)
	GetPodRevisionHash(podName string, rFailover *redisfailoverv1.RedisFailover) (string, error)
	GetSentinelsPods(rFailover *redisfailoverv1.RedisFailover) ([]string, error)
	CheckSentinelsCanSpareOne(rFailover *redisfailoverv1.RedisFailover, reporting, losing int32) error
	GetRedisesPodsWaitingOnFilesystemResize(rFailover *redisfailoverv1.RedisFailover) (map[string]bool, error)
	CheckRedisReplicaSync(ip string, rFailover *redisfailoverv1.RedisFailover) (redis.ReplicaSync, error)
	IsRedisRunning(rFailover *redisfailoverv1.RedisFailover) bool
	IsSentinelRunning(rFailover *redisfailoverv1.RedisFailover) bool
	IsClusterRunning(rFailover *redisfailoverv1.RedisFailover) bool
	IsHAProxyRunning(rFailover *redisfailoverv1.RedisFailover) bool
}

// RedisFailoverChecker is our implementation of RedisFailoverCheck interface
type RedisFailoverChecker struct {
	k8sService    k8s.Services
	redisClient   redis.Client
	logger        log.Logger
	metricsClient metrics.Recorder
}

// NewRedisFailoverChecker creates an object of the RedisFailoverChecker struct
func NewRedisFailoverChecker(k8sService k8s.Services, redisClient redis.Client, logger log.Logger, metricsClient metrics.Recorder) *RedisFailoverChecker {
	return &RedisFailoverChecker{
		k8sService:    k8sService,
		redisClient:   redisClient,
		logger:        logger,
		metricsClient: metricsClient,
	}
}

// CheckRedisNumber controlls that the number of deployed redis is the same than the requested on the spec
func (r *RedisFailoverChecker) CheckRedisNumber(rf *redisfailoverv1.RedisFailover) error {
	ss, err := r.k8sService.GetStatefulSet(rf.Namespace, GetRedisName(rf))
	if err != nil {
		return err
	}
	if rf.Spec.Redis.Replicas != *ss.Spec.Replicas {
		return errors.New("number of redis pods differ from specification")
	}
	return nil
}

func (r *RedisFailoverChecker) setMasterLabelIfNecessary(namespace string, pod corev1.Pod) error {
	for labelKey, labelValue := range pod.ObjectMeta.Labels {
		if labelKey == redisRoleLabelKey && labelValue == redisRoleLabelMaster {
			return nil
		}
	}
	return r.k8sService.UpdatePodLabels(namespace, pod.ObjectMeta.Name, generateRedisMasterRoleLabel())
}

func (r *RedisFailoverChecker) setSlaveLabelIfNecessary(namespace string, pod corev1.Pod) error {
	for labelKey, labelValue := range pod.ObjectMeta.Labels {
		if labelKey == redisRoleLabelKey && labelValue == redisRoleLabelSlave {
			return nil
		}
	}
	return r.k8sService.UpdatePodLabels(namespace, pod.ObjectMeta.Name, generateRedisSlaveRoleLabel())
}

// CheckAllSlavesFromMaster controlls that all slaves have the same master (the real one)
func (r *RedisFailoverChecker) CheckAllSlavesFromMaster(master string, rf *redisfailoverv1.RedisFailover) error {
	rps, err := r.k8sService.GetStatefulSetPods(rf.Namespace, GetRedisName(rf))
	if err != nil {
		return err
	}

	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return err
	}

	// A replica answers with the address it was told to replicate from, which is
	// the master's name once the master announces one. Holding both forms
	// recognizes that answer either way. A master address the set does not list
	// leaves the name empty, and the comparison reads the address alone.
	masterAddress := redis.InstanceAddress{IP: master}
	for _, rp := range rps.Items {
		// A pod with no address of its own is nobody's master, whatever the
		// caller passed as one.
		if rp.Status.PodIP != "" && rp.Status.PodIP == master {
			masterAddress.Hostname = GetRedisPodHostname(rf, rp.Name)
			break
		}
	}

	rport := rf.Spec.Redis.Port.ToString()
	for _, rp := range rps.Items {
		if rp.Status.PodIP == master {
			err = r.setMasterLabelIfNecessary(rf.Namespace, rp)
			if err != nil {
				return err
			}
		} else {
			err = r.setSlaveLabelIfNecessary(rf.Namespace, rp)
			if err != nil {
				return err
			}
		}

		slave, err := r.redisClient.GetSlaveOf(rp.Status.PodIP, rport, password)
		if err != nil {
			r.logger.Errorf("Get slave of master failed, maybe this node is not ready, pod ip: %s", rp.Status.PodIP)
			return err
		}
		if slave != "" && !masterAddress.Names(slave) {
			return fmt.Errorf("slave %s don't have the master %s, has %s", rp.Status.PodIP, master, slave)
		}
	}
	return nil
}

// CheckSentinelNumberInMemory controls that the provided sentinel has only the living sentinels on its memory.
func (r *RedisFailoverChecker) CheckSentinelNumberInMemory(sentinel string, rf *redisfailoverv1.RedisFailover) error {
	portString := rf.Spec.Sentinel.Port.ToString()
	nSentinels, err := r.redisClient.GetNumberSentinelsInMemory(sentinel, portString)
	if err != nil {
		return err
	} else if nSentinels != rf.Spec.Sentinel.Replicas {
		return errors.New("sentinels in memory mismatch")
	}
	return nil
}

// This function will check if the local host ip is set as the master for all currently available pods
// This  can be used to detect the fresh boot of all the redis pods
// This function returns true if it all available pods have local host ip as master,
// false if atleast one of the ip is not local hostip
// false and error if any function fails
func (r *RedisFailoverChecker) CheckIfMasterLocalhost(rFailover *redisfailoverv1.RedisFailover) (bool, error) {

	var lhmaster int = 0
	redisIps, err := r.GetRedisesIPs(rFailover)
	if len(redisIps) == 0 || err != nil {
		r.logger.Warningf("CheckIfMasterLocalhost GetRedisesIPs Failed- unable to fetch any redis Ips Currently")
		return false, errors.New("unable to fetch any redis Ips Currently")
	}
	password, err := k8s.GetRedisPassword(r.k8sService, rFailover)
	if err != nil {
		r.logger.Errorf("CheckIfMasterLocalhost -- GetRedisPassword Failed")
		return false, err
	}
	rport := rFailover.Spec.Redis.Port.ToString()
	for _, sip := range redisIps {
		master, err := r.redisClient.GetSlaveOf(sip, rport, password)
		if err != nil {
			r.logger.Warningf("CheckIfMasterLocalhost -- GetSlaveOf Failed")
			return false, err
		} else if master == "" {
			r.logger.Warningf("CheckIfMasterLocalhost -- Master already available ?? check manually")
			return false, errors.New("unexpected master state, fix manually")
		} else {
			if master == noMasterYet {
				lhmaster++
			}
		}
	}
	if lhmaster == len(redisIps) {
		r.logger.Infof("all available redis configured localhost as master , operator must heal")
		return true, nil
	}
	r.logger.Infof("atleast one pod does not have localhost as master , operator should not heal")
	return false, nil
}

// This function will call the sentinel client apis to check with sentinel if the sentinel is in a state
// to heal the redis system
func (r *RedisFailoverChecker) CheckSentinelQuorum(rFailover *redisfailoverv1.RedisFailover) (int, error) {

	var unhealthyCnt int = -1

	sentinels, err := r.GetSentinelsIPs(rFailover)
	if err != nil {
		r.logger.Warningf("CheckSentinelQuorum Error in getting sentinel Ip's")
		return unhealthyCnt, err
	}
	if len(sentinels) < int(getQuorum(rFailover)) {
		unhealthyCnt = int(getQuorum(rFailover)) - len(sentinels)
		r.logger.Warningf("insufficnet sentinel to reach Quorum - Unhealthy count: %d", unhealthyCnt)
		return unhealthyCnt, errors.New("insufficnet sentinel to reach Quorum")
	}

	portString := strconv.Itoa(int(rFailover.Spec.Sentinel.Port))

	unhealthyCnt = 0
	for _, sip := range sentinels {
		err = r.redisClient.SentinelCheckQuorum(sip, portString)
		if err != nil {
			unhealthyCnt += 1
		} else {
			continue
		}
	}
	if unhealthyCnt < int(getQuorum(rFailover)) {
		return unhealthyCnt, nil
	} else {
		r.logger.Errorf("insufficnet sentinel to reach Quorum - Unhealthy count: %d", unhealthyCnt)
		return unhealthyCnt, errors.New("insufficnet sentinel to reach Quorum")
	}
}

// SentinelHold says which Sentinel holds a replacement back. Reason names the
// Sentinel and reads the same on each pass, so a status message can carry it.
// Err is the error that caused the hold, if any. Its text can change on each
// pass, for example with the local port of a timed-out connection.
//
// An error of another type comes from reading pods in Kubernetes, before any
// Sentinel was asked.
type SentinelHold struct {
	Reason string
	Err    error
}

func (e *SentinelHold) Error() string {
	if e.Err == nil {
		return e.Reason
	}
	return e.Reason + ": " + e.Err.Error()
}

func (e *SentinelHold) Unwrap() error {
	return e.Err
}

// CheckSentinelsCanFailover reports whether every Sentinel holds a replica it
// could promote, which is what taking the master away asks them to do. It
// returns a *SentinelHold when a Sentinel does not hold one, or does not say.
//
// A Sentinel learns replicas by reading the master's replica list, and both
// SENTINEL REMOVE and SENTINEL RESET discard what it learned. Until it has read
// that list again it will answer a missing master with
// -failover-abort-no-good-slave, indefinitely.
//
// Every Sentinel rather than one, because any of them may be the leader that
// has to carry out the promotion.
//
// The pod the caller is about to delete does not count, because a replica cannot
// take over for a master once it is itself gone.
func (r *RedisFailoverChecker) CheckSentinelsCanFailover(rf *redisfailoverv1.RedisFailover, podBeingReplaced string) error {
	leaving, err := r.redisInstanceAddressOf(rf, podBeingReplaced)
	if err != nil {
		return err
	}

	sentinels, err := r.GetSentinelsIPs(rf)
	if err != nil {
		return err
	}
	if len(sentinels) == 0 {
		return &SentinelHold{Reason: "no sentinel is running to fail over"}
	}

	port := rf.Spec.Sentinel.Port.ToString()
	for _, sip := range sentinels {
		up, err := r.redisClient.ReplicasUp(sip, port, leaving)
		if err != nil {
			return &SentinelHold{Reason: fmt.Sprintf("sentinel %s did not say which replica it could promote", sip), Err: err}
		}
		if up == 0 {
			if podBeingReplaced == "" {
				return &SentinelHold{Reason: fmt.Sprintf("sentinel %s holds no replica it could promote", sip)}
			}
			return &SentinelHold{Reason: fmt.Sprintf("sentinel %s holds no replica it could promote once %s is gone", sip, podBeingReplaced)}
		}
	}
	return nil
}

// redisInstanceAddressOf names the given Redis pod in both of the forms
// Sentinel can report it under, so that a Sentinel holding either one
// recognizes the pod. Sentinel reports the address until the pod announces a
// name for itself, and the name from then on.
func (r *RedisFailoverChecker) redisInstanceAddressOf(rf *redisfailoverv1.RedisFailover, podName string) (redis.InstanceAddress, error) {
	if podName == "" {
		return redis.InstanceAddress{}, nil
	}

	pods, err := r.k8sService.GetStatefulSetPods(rf.Namespace, GetRedisName(rf))
	if err != nil {
		return redis.InstanceAddress{}, err
	}
	for _, pod := range pods.Items {
		if pod.Name == podName && pod.Status.PodIP != "" {
			return redis.InstanceAddress{
				IP:       pod.Status.PodIP,
				Hostname: GetRedisPodHostname(rf, podName),
			}, nil
		}
	}
	// Refusing, rather than excluding nothing. An address this cannot produce is
	// one a Sentinel may still be holding, and a count that includes the departing
	// replica is the fault this check exists to prevent. Both callers name a pod
	// the set reported as running, so there is no ordinary route here, and a
	// silent return would leave the check reading as though it worked.
	return redis.InstanceAddress{}, fmt.Errorf("no address for redis pod %s", podName)
}

// CheckSentinelSlavesNumberInMemory controls that the provided sentinel has only the expected slaves number.
func (r *RedisFailoverChecker) CheckSentinelSlavesNumberInMemory(sentinel string, rf *redisfailoverv1.RedisFailover) error {
	portString := rf.Spec.Sentinel.Port.ToString()
	nSlaves, err := r.redisClient.GetNumberSentinelSlavesInMemory(sentinel, portString)
	if err != nil {
		return err
	} else {
		if rf.Bootstrapping() {
			if nSlaves != rf.Spec.Redis.Replicas {
				return errors.New("redis slaves in sentinel memory mismatch")
			}
		} else {
			if nSlaves != rf.Spec.Redis.Replicas-1 {
				return errors.New("redis slaves in sentinel memory mismatch")
			}
		}
	}
	return nil
}

func (r *RedisFailoverChecker) CheckNumberRedisConnectedSlaves(masterIP string, rf *redisfailoverv1.RedisFailover) error {
	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return fmt.Errorf("resolving redis password: %w", err)
	}

	portString := rf.Spec.Redis.Port.ToString()
	nSlaves, err := r.redisClient.GetNumberRedisConnectedSlaves(masterIP, portString, password)
	if err != nil {
		return err
	} else {
		if nSlaves != rf.Spec.Redis.Replicas-1 {
			return errors.New("redis number of slaves mismatch")
		}
	}
	return nil
}

// CheckSentinelMonitor controls if the sentinels are monitoring the expected master
func (r *RedisFailoverChecker) CheckSentinelMonitor(sentinel string, sentinelPort string, monitor ...string) error {
	monitorIP := monitor[0]
	monitorPort := ""
	if len(monitor) > 1 {
		monitorPort = monitor[1]
	}

	actualMonitorIP, actualMonitorPort, err := r.redisClient.GetSentinelMonitor(sentinel, sentinelPort)
	if err != nil {
		return err
	}
	if actualMonitorIP != monitorIP || (monitorPort != "" && monitorPort != actualMonitorPort) {
		return fmt.Errorf("sentinel monitoring %s:%s instead %s:%s", actualMonitorIP, actualMonitorPort, monitorIP, monitorPort)
	}
	return nil
}

// GetMasterIP connects to all redis and returns the master of the redis failover
func (r *RedisFailoverChecker) GetMasterIP(rf *redisfailoverv1.RedisFailover) (string, error) {
	rips, err := r.GetRedisesIPs(rf)
	if err != nil {
		return "", err
	}

	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return "", err
	}

	masters := []string{}
	rport := rf.Spec.Redis.Port.ToString()
	for _, rip := range rips {
		master, err := r.redisClient.IsMaster(rip, rport, password)
		if err != nil {
			r.logger.Errorf("Get redis info failed, maybe this node is not ready, pod ip: %s", rip)
			continue
		}
		if master {
			masters = append(masters, rip)
		}
	}

	if len(masters) != 1 {
		return "", errors.New("number of redis nodes known as master is different than 1")
	}
	return masters[0], nil
}

// GetNumberMasters returns the number of redis nodes that are working as a master
func (r *RedisFailoverChecker) GetNumberMasters(rf *redisfailoverv1.RedisFailover) (int, error) {
	nMasters := 0
	rips, err := r.GetRedisesIPs(rf)
	if err != nil {
		r.logger.Error(err)
		return nMasters, err
	}

	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		r.logger.Errorf("Error getting password: %s", err.Error())
		return nMasters, err
	}

	rport := rf.Spec.Redis.Port.ToString()
	// A node that could not be asked is unknown, not answered. It may be the
	// master, and the caller promotes a node on the strength of this count
	// reaching zero, so reporting a node we never reached as simply "not a
	// master" is how a running master gets replaced by an arbitrary replica.
	//
	// A refused credential is kept apart from every other fault because it is
	// the one the caller can repair, by restarting the pods onto the password
	// the failover is configured with.
	var authErr, unreachableErr error
	for _, rip := range rips {
		master, err := r.redisClient.IsMaster(rip, rport, password)
		if err != nil {
			if redis.IsAuthError(err) {
				authErr = err
			} else if unreachableErr == nil {
				unreachableErr = err
			}
			r.logger.Errorf("Get redis info failed, maybe this node is not ready, pod ip: %s", rip)
			continue
		}
		if master {
			nMasters++
		}
	}

	// Both only matter when nothing answered as a master. A reachable master
	// makes the rest moot: there is no recovery to hold back, and while a
	// password is being applied some pods hold the new one and some the old.
	//
	// The refusal goes first when both happened, since it is the actionable one.
	if nMasters == 0 {
		if authErr != nil {
			return nMasters, authErr
		}
		if unreachableErr != nil {
			return nMasters, unreachableErr
		}
	}

	return nMasters, nil
}

// GetRedisesIPs returns the IPs of the Redis nodes
func (r *RedisFailoverChecker) GetRedisesIPs(rf *redisfailoverv1.RedisFailover) ([]string, error) {
	redises := []string{}
	rps, err := r.k8sService.GetStatefulSetPods(rf.Namespace, GetRedisName(rf))
	if err != nil {
		return nil, err
	}
	for _, rp := range rps.Items {
		if rp.Status.Phase == corev1.PodRunning && rp.DeletionTimestamp == nil { // Only work with running pods
			redises = append(redises, rp.Status.PodIP)
		}
	}
	return redises, nil
}

// GetRedisesAddresses maps each running Redis pod to its address, so a
// report can name the pod that an address belongs to.
func (r *RedisFailoverChecker) GetRedisesAddresses(rf *redisfailoverv1.RedisFailover) (map[string]string, error) {
	pods, err := r.k8sService.GetStatefulSetPods(rf.Namespace, GetRedisName(rf))
	if err != nil {
		return nil, err
	}

	addresses := map[string]string{}
	for _, rp := range pods.Items {
		if rp.Status.Phase == corev1.PodRunning && rp.DeletionTimestamp == nil {
			addresses[rp.ObjectMeta.Name] = rp.Status.PodIP
		}
	}
	return addresses, nil
}

func (r *RedisFailoverChecker) getSentinelPods(rf *redisfailoverv1.RedisFailover) (*corev1.PodList, error) {
	return r.k8sService.GetStatefulSetPods(rf.Namespace, GetSentinelName(rf))
}

// GetSentinelsIPs returns the IPs of the Sentinel nodes
func (r *RedisFailoverChecker) GetSentinelsIPs(rf *redisfailoverv1.RedisFailover) ([]string, error) {
	sentinels := []string{}
	rps, err := r.getSentinelPods(rf)
	if err != nil {
		return nil, err
	}
	for _, sp := range rps.Items {
		if sp.Status.Phase == corev1.PodRunning && sp.DeletionTimestamp == nil { // Only work with running pods
			sentinels = append(sentinels, sp.Status.PodIP)
		}
	}
	return sentinels, nil
}

// GetSentinelsAddresses maps each running Sentinel pod to the address it
// answers on.
//
// GetSentinelsIPs gives the same addresses without saying which pod each
// belongs to, which is enough to ask every Sentinel a question and not enough
// to know whether a particular one answered.
func (r *RedisFailoverChecker) GetSentinelsAddresses(rf *redisfailoverv1.RedisFailover) (map[string]string, error) {
	pods, err := r.getSentinelPods(rf)
	if err != nil {
		return nil, err
	}

	addresses := map[string]string{}
	for _, sp := range pods.Items {
		if sp.Status.Phase == corev1.PodRunning && sp.DeletionTimestamp == nil {
			addresses[sp.ObjectMeta.Name] = sp.Status.PodIP
		}
	}
	return addresses, nil
}

// GetMaxRedisPodTime returns the MAX uptime among the active Pods
func (r *RedisFailoverChecker) GetMaxRedisPodTime(rf *redisfailoverv1.RedisFailover) (time.Duration, error) {
	maxTime := 0 * time.Hour
	rps, err := r.k8sService.GetStatefulSetPods(rf.Namespace, GetRedisName(rf))
	if err != nil {
		return maxTime, err
	}
	for _, redisNode := range rps.Items {
		if redisNode.Status.StartTime == nil {
			continue
		}
		start := redisNode.Status.StartTime.Round(time.Second)
		alive := time.Since(start)
		r.logger.Debugf("Pod %s has been alive for %.f seconds", redisNode.Status.PodIP, alive.Seconds())
		if alive > maxTime {
			maxTime = alive
		}
	}
	return maxTime, nil
}

// GetRedisesPodsWithStalePassword returns the names of the running Redis pods
// that were built for a different password than the failover is now configured
// with, and so are still serving the old one.
//
// The pods carry a digest of their password, inherited from the StatefulSet's
// pod template. Asking them directly is deliberate: every other pod lookup here
// decides what it needs by querying Redis, which is unavailable precisely when
// Redis is refusing the operator's credential, and comparing pod revisions
// instead would depend on the StatefulSet having already been updated this pass.
func (r *RedisFailoverChecker) GetRedisesPodsWithStalePassword(rf *redisfailoverv1.RedisFailover) ([]string, error) {
	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return nil, err
	}

	pods, err := redisPodsInService(r.k8sService, rf)
	if err != nil {
		return nil, err
	}

	current := redisPasswordChecksum(rf, password)
	stale := []string{}
	for _, pod := range pods {
		if !redisPodBuiltForPassword(pod, current) {
			stale = append(stale, pod.Name)
		}
	}

	return stale, nil
}

// GetRedisesSlavesPods returns pods names of the Redis slave nodes
func (r *RedisFailoverChecker) GetRedisesSlavesPods(rf *redisfailoverv1.RedisFailover) ([]string, error) {
	redises := []string{}
	rps, err := r.k8sService.GetStatefulSetPods(rf.Namespace, GetRedisName(rf))
	if err != nil {
		return nil, err
	}

	password, err := k8s.GetRedisPassword(r.k8sService, rf)
	if err != nil {
		return redises, err
	}

	rport := rf.Spec.Redis.Port.ToString()
	for _, rp := range rps.Items {
		if rp.Status.Phase == corev1.PodRunning && rp.DeletionTimestamp == nil { // Only work with running
			master, err := r.redisClient.IsMaster(rp.Status.PodIP, rport, password)
			if err != nil {
				return []string{}, err
			}
			if !master {
				redises = append(redises, rp.ObjectMeta.Name)
			}
		}
	}
	return redises, nil
}

// GetRedisesMasterPod returns pods names of the Redis slave nodes
func (r *RedisFailoverChecker) GetRedisesMasterPod(rFailover *redisfailoverv1.RedisFailover) (string, error) {
	rps, err := r.k8sService.GetStatefulSetPods(rFailover.Namespace, GetRedisName(rFailover))
	if err != nil {
		return "", err
	}

	password, err := k8s.GetRedisPassword(r.k8sService, rFailover)
	if err != nil {
		return "", err
	}

	rport := rFailover.Spec.Redis.Port.ToString()
	for _, rp := range rps.Items {
		if rp.Status.Phase == corev1.PodRunning && rp.DeletionTimestamp == nil { // Only work with running
			master, err := r.redisClient.IsMaster(rp.Status.PodIP, rport, password)
			if err != nil {
				return "", err
			}
			if master {
				return rp.ObjectMeta.Name, nil
			}
		}
	}
	return "", errors.New("redis nodes known as master not found")
}

// GetRedisesPodsWaitingOnFilesystemResize names the Redis pods that must
// restart before their filesystem grows to match their claim.
func (r *RedisFailoverChecker) GetRedisesPodsWaitingOnFilesystemResize(rFailover *redisfailoverv1.RedisFailover) (map[string]bool, error) {
	return r.k8sService.PodsWaitingOnFilesystemResize(rFailover.Namespace, GetRedisName(rFailover))
}

// GetStatefulSetUpdateRevision returns current version for the statefulSet
// If the label don't exists, we return an empty value and no error, so previous versions don't break
func (r *RedisFailoverChecker) GetStatefulSetUpdateRevision(rFailover *redisfailoverv1.RedisFailover) (string, error) {
	return r.updateRevisionOf(rFailover, GetRedisName(rFailover))
}

// GetSentinelSetUpdateRevision returns the revision the Sentinel set would
// create a pod from now.
func (r *RedisFailoverChecker) GetSentinelSetUpdateRevision(rFailover *redisfailoverv1.RedisFailover) (string, error) {
	return r.updateRevisionOf(rFailover, GetSentinelName(rFailover))
}

func (r *RedisFailoverChecker) updateRevisionOf(rFailover *redisfailoverv1.RedisFailover, name string) (string, error) {
	ss, err := r.k8sService.GetStatefulSet(rFailover.Namespace, name)
	if err != nil {
		return "", err
	}

	if ss == nil {
		return "", errors.New("statefulSet not found")
	}

	return ss.Status.UpdateRevision, nil
}

// GetSentinelsPods names the Sentinel pods, as GetSentinelsIPs addresses them.
func (r *RedisFailoverChecker) GetSentinelsPods(rFailover *redisfailoverv1.RedisFailover) ([]string, error) {
	pods, err := r.getSentinelPods(rFailover)
	if err != nil {
		return nil, err
	}

	names := []string{}
	for _, sp := range pods.Items {
		if sp.DeletionTimestamp == nil {
			names = append(names, sp.ObjectMeta.Name)
		}
	}
	return names, nil
}

// CheckSentinelsCanSpareOne reports whether taking one Sentinel away leaves
// enough of them to agree a failover.
//
// reporting is how many answered with the master they were expected to be
// watching, which is what agreeing a failover depends on.
//
// Not pod readiness, which the same question reaches through a probe carrying
// `initialDelaySeconds: 30`: a Sentinel that is already monitoring the master
// and able to vote reads unready for half a minute, and waiting that out would
// hold each replacement back for no reason.
func (r *RedisFailoverChecker) CheckSentinelsCanSpareOne(rFailover *redisfailoverv1.RedisFailover, reporting, losing int32) error {
	quorum := getQuorum(rFailover)
	replicas := rFailover.Spec.Sentinel.Replicas

	// A pod that is already down is not in reporting, so losing is zero and this
	// subtracts nothing. The failover is no worse off and the check below lets
	// the replacement go ahead.
	//
	// When no Sentinel reports, stillReporting is zero and that same check
	// refuses. The operator cannot see the Sentinels, so it must not delete
	// them one per pass while their quorum may be intact.
	stillReporting := reporting - losing

	// Only one and two Sentinel failovers reach here: one needs one Sentinel to
	// agree a failover, two need two, so replacing either leaves too few. A
	// quorum rule would refuse every time and strand the pod on its old
	// template, so this asks for less: that every Sentinel except the one being
	// replaced reports. Such a failover spends the replacement below quorum.
	if replicas <= quorum {
		if stillReporting < replicas-1 {
			return fmt.Errorf("%d of %d sentinels would still report the master, and this failover has none to spare", stillReporting, replicas)
		}
		return nil
	}

	if stillReporting < quorum {
		return fmt.Errorf("%d of %d sentinels would still report the master, and %d are needed to agree a failover", stillReporting, replicas, quorum)
	}
	return nil
}

// GetPodRevisionHash returns the revision the pod was created from.
func (r *RedisFailoverChecker) GetPodRevisionHash(podName string, rFailover *redisfailoverv1.RedisFailover) (string, error) {
	pod, err := r.k8sService.GetPod(rFailover.Namespace, podName)
	if err != nil {
		return "", err
	}

	if pod == nil {
		return "", errors.New("pod not found")
	}

	if pod.ObjectMeta.Labels == nil {
		return "", errors.New("labels not found")
	}

	val := pod.ObjectMeta.Labels[appsv1.ControllerRevisionHashLabelKey]

	return val, nil
}

// CheckRedisReplicaSync reads what a replica says about its link to its
// master: whether it is in sync and, on Redis 8.2 and later, whether its sync
// has stalled.
func (r *RedisFailoverChecker) CheckRedisReplicaSync(ip string, rFailover *redisfailoverv1.RedisFailover) (redis.ReplicaSync, error) {
	password, err := k8s.GetRedisPassword(r.k8sService, rFailover)
	if err != nil {
		return redis.ReplicaSync{}, err
	}

	port := rFailover.Spec.Redis.Port.ToString()
	return r.redisClient.ReplicaSync(ip, port, password)
}

// IsRedisRunning returns true if all the pods are Running
func (r *RedisFailoverChecker) IsRedisRunning(rFailover *redisfailoverv1.RedisFailover) bool {
	dp, err := r.k8sService.GetStatefulSetPods(rFailover.Namespace, GetRedisName(rFailover))
	return err == nil && len(dp.Items) > int(rFailover.Spec.Redis.Replicas-1) && AreAllRunning(dp, int(rFailover.Spec.Redis.Replicas))
}

// IsSentinelRunning returns true if all the pods are Running
func (r *RedisFailoverChecker) IsSentinelRunning(rFailover *redisfailoverv1.RedisFailover) bool {
	dp, err := r.getSentinelPods(rFailover)
	return err == nil && len(dp.Items) > int(rFailover.Spec.Sentinel.Replicas-1) && AreAllRunning(dp, int(rFailover.Spec.Sentinel.Replicas))
}

// IsHAProxyRunning returns true if all the pods are Running
func (r *RedisFailoverChecker) IsHAProxyRunning(rFailover *redisfailoverv1.RedisFailover) bool {
	if rFailover.Spec.Haproxy == nil {
		return true
	}
	haproxyName := GetHaproxyMasterName(rFailover)
	dp, err := r.k8sService.GetDeploymentPods(rFailover.Namespace, haproxyName)
	return err == nil && len(dp.Items) > int(rFailover.Spec.Haproxy.Replicas-1) && AreAllRunning(dp, int(rFailover.Spec.Haproxy.Replicas))
}

// IsClusterRunning returns true if all the pods in the given RedisFailover are running.
func (r *RedisFailoverChecker) IsClusterRunning(rf *redisfailoverv1.RedisFailover) bool {
	if rf.Bootstrapping() {
		if !rf.SentinelsAllowed() {
			return r.IsRedisRunning(rf)
		}
		return r.IsRedisRunning(rf) && r.IsSentinelRunning(rf)
	}

	// In normal mode, Redis, Sentinel, and HAProxy must all be running
	return r.IsRedisRunning(rf) &&
		r.IsSentinelRunning(rf) &&
		r.IsHAProxyRunning(rf)
}

func AreAllRunning(pods *corev1.PodList, expectedRunningPods int) bool {
	var runningPods int
	for _, pod := range pods.Items {
		if util.PodIsScheduling(&pod) {
			return false
		}
		if util.PodIsTerminal(&pod) {
			continue
		}
		runningPods++
	}
	return runningPods >= expectedRunningPods
}
