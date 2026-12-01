package redis

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	rediscli "github.com/go-redis/redis/v8"
	"github.com/spotahome/redis-operator/log"
	"github.com/spotahome/redis-operator/metrics"
)

// Client defines the functions neccesary to connect to redis and sentinel to get or set what we nned
type Client interface {
	GetNumberSentinelsInMemory(ip string, port string) (int32, error)
	GetNumberSentinelSlavesInMemory(ip string, port string) (int32, error)
	GetNumberRedisConnectedSlaves(ip, port, password string) (int32, error)
	ResetSentinel(ip string, port string) error
	GetSlaveOf(ip, port, password string) (string, error)
	IsMaster(ip, port, password string) (bool, error)
	MonitorRedis(ip, monitor, quorum, password string, port string) error
	MonitorRedisWithPort(ip, monitor, port, quorum, password string, sentinelPort string) error
	MakeMaster(ip, port, password string) error
	ResetReplicaConnections(ip, port, password string) error
	MakeSlaveOf(ip, masterIP, password string) error
	MakeSlaveOfWithPort(ip, port, masterIP, masterPort, password string) error
	GetSentinelMonitor(ip string, port string) (string, string, error)
	SetCustomSentinelConfig(ip string, port string, configs []string) error
	SetCustomRedisConfig(ip string, port string, configs []string, password string) error
	SlaveIsReady(ip, port, password string) (bool, error)
	SentinelCheckQuorum(ip string, port string) error
	ReplicasUp(ip string, port string, leaving InstanceAddress) (int32, error)
	PauseWrites(ip, port, password string, window time.Duration) error
	ResumeWrites(ip, port, password string) error
	GetReplicationProgress(ip, port, password string) (ReplicationProgress, error)
	StartFailover(ip, sentinelPort string) error
}

type client struct {
	metricsRecorder metrics.Recorder
}

// New returns a redis client
func New(metricsRecorder metrics.Recorder) Client {
	return &client{
		metricsRecorder: metricsRecorder,
	}
}

// NoMasterYet is the address a Redis or Sentinel holds for its master before
// anything has told it otherwise. The operator's generated configuration starts
// every instance here, and a readiness check treats it as not ready.
const NoMasterYet = "127.0.0.1"

const (
	sentinelsNumberREString = "sentinels=([0-9]+)"
	slaveNumberREString     = "slaves=([0-9]+)"
	sentinelStatusREString  = "status=([a-z]+)"
	// Reads a name as well as an address, because what a replica answers with
	// depends on who told it to replicate. See TestMasterHostIsReadInEitherForm.
	redisMasterHostREString      = `master_host:(\S+)`
	redisConnectedSlavesREString = "connected_slaves:([0-9]+)"
	redisRoleMaster              = "role:master"
	redisSyncing                 = "master_sync_in_progress:1"
	// What a replica reports before anything has told it who its master is.
	redisToldNoMaster = "master_host:" + NoMasterYet
	redisLinkUp       = "master_link_status:up"

	redisPort  = "6379"
	masterName = "mymaster"
)

var (
	sentinelNumberRE       = regexp.MustCompile(sentinelsNumberREString)
	sentinelStatusRE       = regexp.MustCompile(sentinelStatusREString)
	slaveNumberRE          = regexp.MustCompile(slaveNumberREString)
	redisMasterHostRE      = regexp.MustCompile(redisMasterHostREString)
	redisConnectedSlavesRE = regexp.MustCompile(redisConnectedSlavesREString)
)

// GetNumberSentinelsInMemory return the number of sentinels that the requested sentinel has
func (c *client) GetNumberSentinelsInMemory(ip string, sentinelPort string) (int32, error) {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, sentinelPort),
		Password: "",
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	info, err := rClient.Info(context.TODO(), "sentinel").Result()
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_NUM_SENTINELS_IN_MEM, metrics.FAIL, getRedisError(err))
		return 0, err
	}
	if err2 := isSentinelReady(info); err2 != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_NUM_SENTINELS_IN_MEM, metrics.FAIL, metrics.SENTINEL_NOT_READY)
		return 0, err2
	}
	match := sentinelNumberRE.FindStringSubmatch(info)
	if len(match) == 0 {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_NUM_SENTINELS_IN_MEM, metrics.FAIL, metrics.REGEX_NOT_FOUND)
		return 0, errors.New("seninel regex not found")
	}
	nSentinels, err := strconv.Atoi(match[1])
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_NUM_SENTINELS_IN_MEM, metrics.FAIL, metrics.MISC)
		return 0, err
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_NUM_SENTINELS_IN_MEM, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return int32(nSentinels), nil
}

// GetNumberSentinelsInMemory return the number of sentinels that the requested sentinel has
func (c *client) GetNumberSentinelSlavesInMemory(ip string, sentinelPort string) (int32, error) {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, sentinelPort),
		Password: "",
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	info, err := rClient.Info(context.TODO(), "sentinel").Result()
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_NUM_REDIS_SLAVES_IN_MEM, metrics.FAIL, getRedisError(err))
		return 0, err
	}
	if err2 := isSentinelReady(info); err2 != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_NUM_REDIS_SLAVES_IN_MEM, metrics.FAIL, metrics.SENTINEL_NOT_READY)
		return 0, err2
	}
	match := slaveNumberRE.FindStringSubmatch(info)
	if len(match) == 0 {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_NUM_REDIS_SLAVES_IN_MEM, metrics.FAIL, metrics.REGEX_NOT_FOUND)
		return 0, errors.New("slaves regex not found")
	}
	nSlaves, err := strconv.Atoi(match[1])
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_NUM_REDIS_SLAVES_IN_MEM, metrics.FAIL, metrics.MISC)
		return 0, err
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_NUM_REDIS_SLAVES_IN_MEM, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return int32(nSlaves), nil
}

// GetNumberRedisConnectedSlaves return the number of slaves that the requested redis has
// ReplicasUp returns how many replicas of the monitored master this Sentinel
// both knows about and can currently reach. Sentinel promotes one of these when
// the master goes away, and it knows none until it has read the master's replica
// list, which SENTINEL REMOVE and SENTINEL RESET both discard.
//
// The replica the caller is about to take away does not count: asking whether a
// failover could happen after a pod goes means asking about the replicas that
// will still be there. The caller names that replica by address and by name,
// because Sentinel reports whichever of the two the instance announced.
func (c *client) ReplicasUp(ip string, sentinelPort string, leaving InstanceAddress) (int32, error) {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, sentinelPort),
		Password: "",
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()

	cmd := rediscli.NewSliceCmd(context.TODO(), "SENTINEL", "replicas", masterName)
	if err := rClient.Process(context.TODO(), cmd); err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_NUM_REDIS_SLAVES_IN_MEM, metrics.FAIL, getRedisError(err))
		return 0, err
	}
	replicas, err := cmd.Result()
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_NUM_REDIS_SLAVES_IN_MEM, metrics.FAIL, getRedisError(err))
		return 0, err
	}

	var up int32
	for _, replica := range replicas {
		described, ok := replica.([]interface{})
		if !ok {
			c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_NUM_REDIS_SLAVES_IN_MEM, metrics.FAIL, metrics.MISC)
			return 0, fmt.Errorf("sentinel described a replica as %T, expected a list of fields", replica)
		}
		fields := fieldsOf(described)
		if leaving.Names(fields["ip"]) {
			continue
		}
		if isReachable(fields["flags"]) && isPromotable(fields["slave-priority"]) {
			up++
		}
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_NUM_REDIS_SLAVES_IN_MEM, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return up, nil
}

// Sentinel describes an instance as a flat list of alternating names and values.
func fieldsOf(described []interface{}) map[string]string {
	fields := map[string]string{}
	for i := 0; i+1 < len(described); i += 2 {
		name, nameOk := described[i].(string)
		value, valueOk := described[i+1].(string)
		if nameOk && valueOk {
			fields[name] = value
		}
	}
	return fields
}

// Sentinel never promotes a replica whose priority is zero, whatever its flags
// say, so a failover whose replicas all carry it cannot fail over at all.
//
// `spec.redis.customConfig` is one list applied to every Redis, so a zero there
// marks all of them. The operator also sets it itself while a failover follows
// an external master, which is why the caller of this skips bootstrapping
// failovers rather than relying on this.
//
// An absent or unparseable value counts as promotable: Sentinel's own default is
// 100, and refusing to promote on a field this did not understand would hold a
// master for a reason nobody could see.
func isPromotable(priority string) bool {
	return priority != "0"
}

// Sentinel will not promote a replica it has stopped hearing from, whether it
// decided that alone (s_down), agreed it with the other Sentinels (o_down), or
// simply has no connection to it.
func isReachable(flags string) bool {
	for _, flag := range strings.Split(flags, ",") {
		switch flag {
		case "s_down", "o_down", "disconnected":
			return false
		}
	}
	return flags != ""
}

func (c *client) GetNumberRedisConnectedSlaves(ip, port, password string) (int32, error) {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, port),
		Password: password,
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	info, err := rClient.Info(context.TODO(), "replication").Result()
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.GET_NUM_REDIS_SLAVES_IN_MEM, metrics.FAIL, getRedisError(err))
		return 0, err
	}

	match := redisConnectedSlavesRE.FindStringSubmatch(info)
	if len(match) == 0 {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.GET_NUM_REDIS_SLAVES_IN_MEM, metrics.FAIL, metrics.REGEX_NOT_FOUND)
		return 0, errors.New("slaves regex not found")
	}
	nSlaves, err := strconv.Atoi(match[1])
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.GET_NUM_REDIS_SLAVES_IN_MEM, metrics.FAIL, metrics.MISC)
		return 0, err
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.GET_NUM_REDIS_SLAVES_IN_MEM, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return int32(nSlaves), nil
}

func isSentinelReady(info string) error {
	matchStatus := sentinelStatusRE.FindStringSubmatch(info)
	if len(matchStatus) == 0 || matchStatus[1] != "ok" {
		return errors.New("sentinels not ready")
	}
	return nil
}

// ResetSentinel sends a sentinel reset * for the given sentinel
func (c *client) ResetSentinel(ip string, sentinelPort string) error {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, sentinelPort),
		Password: "",
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	cmd := rediscli.NewIntCmd(context.TODO(), "SENTINEL", "reset", "*")
	err := rClient.Process(context.TODO(), cmd)
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.RESET_SENTINEL, metrics.FAIL, getRedisError(err))
		return err
	}
	_, err = cmd.Result()
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.RESET_SENTINEL, metrics.FAIL, getRedisError(err))
		return err
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.RESET_SENTINEL, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return nil
}

// GetSlaveOf returns the master of the given redis, or nil if it's master
func (c *client) GetSlaveOf(ip, port, password string) (string, error) {

	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, port),
		Password: password,
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	info, err := rClient.Info(context.TODO(), "replication").Result()
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.GET_SLAVE_OF, metrics.FAIL, getRedisError(err))
		log.Errorf("error while getting masterIP : Failed to get info replication while querying redis instance %v", ip)
		return "", err
	}
	match := redisMasterHostRE.FindStringSubmatch(info)
	if len(match) == 0 {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.GET_SLAVE_OF, metrics.SUCCESS, metrics.NOT_APPLICABLE)
		return "", nil
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.GET_SLAVE_OF, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return match[1], nil
}

func (c *client) IsMaster(ip, port, password string) (bool, error) {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, port),
		Password: password,
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	info, err := rClient.Info(context.TODO(), "replication").Result()
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.IS_MASTER, metrics.FAIL, getRedisError(err))
		return false, err
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.IS_MASTER, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return strings.Contains(info, redisRoleMaster), nil
}

func (c *client) MonitorRedis(ip, monitor, quorum, password string, sentinelPort string) error {
	return c.MonitorRedisWithPort(ip, monitor, redisPort, quorum, password, sentinelPort)
}

func (c *client) MonitorRedisWithPort(ip, monitor, port, quorum, password string, sentinelPort string) error {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, sentinelPort),
		Password: "",
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	cmd := rediscli.NewBoolCmd(context.TODO(), "SENTINEL", "REMOVE", masterName)
	_ = rClient.Process(context.TODO(), cmd)
	// We'll continue even if it fails, the priority is to have the redises monitored
	cmd = rediscli.NewBoolCmd(context.TODO(), "SENTINEL", "MONITOR", masterName, monitor, port, quorum)
	err := rClient.Process(context.TODO(), cmd)
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.MONITOR_REDIS_WITH_PORT, metrics.FAIL, getRedisError(err))
		return err
	}
	_, err = cmd.Result()
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.MONITOR_REDIS_WITH_PORT, metrics.FAIL, getRedisError(err))
		return err
	}

	if password != "" {
		cmd = rediscli.NewBoolCmd(context.TODO(), "SENTINEL", "SET", masterName, "auth-pass", password)
		err := rClient.Process(context.TODO(), cmd)
		if err != nil {
			c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.MONITOR_REDIS_WITH_PORT, metrics.FAIL, getRedisError(err))
			return err
		}
		_, err = cmd.Result()
		if err != nil {
			c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.MONITOR_REDIS_WITH_PORT, metrics.FAIL, getRedisError(err))
			return err
		}
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.MONITOR_REDIS_WITH_PORT, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return nil
}

func (c *client) MakeMaster(ip string, port string, password string) error {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, port),
		Password: password,
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	if res := rClient.SlaveOf(context.TODO(), "NO", "ONE"); res.Err() != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.MAKE_MASTER, metrics.FAIL, getRedisError(res.Err()))
		return res.Err()
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.MAKE_MASTER, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return nil
}

func (c client) ResetReplicaConnections(ip string, port string, password string) error {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, port),
		Password: password,
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	if res := rClient.ClientKillByFilter(context.TODO(), "TYPE", "REPLICA"); res.Err() != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.RESET_REPLICA_CONNECTIONS, metrics.FAIL, getRedisError(res.Err()))
		return res.Err()
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.RESET_REPLICA_CONNECTIONS, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return nil
}

// PauseWrites stops a Redis answering write commands for window, leaving reads
// and replication working. Redis lifts the pause itself when window expires:
// https://redis.io/docs/latest/commands/client-pause/
func (c *client) PauseWrites(ip, port, password string, window time.Duration) error {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, port),
		Password: password,
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	cmd := rediscli.NewStatusCmd(context.TODO(), "CLIENT", "PAUSE", window.Milliseconds(), "WRITE")
	if err := rClient.Process(context.TODO(), cmd); err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.PAUSE_WRITES, metrics.FAIL, getRedisError(err))
		return err
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.PAUSE_WRITES, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return nil
}

// ResumeWrites lets a Redis answer write commands again before the window
// PauseWrites set has expired.
func (c *client) ResumeWrites(ip, port, password string) error {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, port),
		Password: password,
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	cmd := rediscli.NewStatusCmd(context.TODO(), "CLIENT", "UNPAUSE")
	if err := rClient.Process(context.TODO(), cmd); err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.RESUME_WRITES, metrics.FAIL, getRedisError(err))
		return err
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.RESUME_WRITES, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return nil
}

// GetReplicationProgress reports the point this Redis has reached in its
// replication stream, with the point each replica attached to it has
// acknowledged. One `INFO replication` reply carries both, so the two
// describe the same moment.
//
// `WAIT` answers a narrower question than it appears to. It waits for the
// writes of the connection that calls it, judged by that connection's own
// write offset, so a connection that has written nothing is answered at once
// with the number of replicas attached, whatever their offsets. The operator
// never writes, so it has to compare the offsets itself.
func (c *client) GetReplicationProgress(ip, port, password string) (ReplicationProgress, error) {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, port),
		Password: password,
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	info, err := rClient.Info(context.TODO(), "replication").Result()
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.GET_REPLICATION_PROGRESS, metrics.FAIL, getRedisError(err))
		return ReplicationProgress{}, err
	}

	progress, err := readReplicationProgress(info)
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.GET_REPLICATION_PROGRESS, metrics.FAIL, metrics.REGEX_NOT_FOUND)
		return ReplicationProgress{}, err
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.GET_REPLICATION_PROGRESS, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return progress, nil
}

// StartFailover asks a Sentinel to promote one of the master's replicas. The
// Sentinel asked carries the failover out on its own, without the agreement of
// the others, and it chooses which replica:
// https://redis.io/docs/latest/commands/sentinel-failover/
func (c *client) StartFailover(ip, sentinelPort string) error {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, sentinelPort),
		Password: "",
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	cmd := rediscli.NewStatusCmd(context.TODO(), "SENTINEL", "failover", masterName)
	if err := rClient.Process(context.TODO(), cmd); err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.START_FAILOVER, metrics.FAIL, getRedisError(err))
		return err
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.START_FAILOVER, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return nil
}

func (c *client) MakeSlaveOf(ip, masterIP, password string) error {
	return c.MakeSlaveOfWithPort(ip, redisPort, masterIP, redisPort, password)
}

func (c *client) MakeSlaveOfWithPort(ip, port, masterIP, masterPort, password string) error {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, port), // this is IP and Port for the RedisFailover redis
		Password: password,
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	if res := rClient.SlaveOf(context.TODO(), masterIP, masterPort); res.Err() != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.MAKE_SLAVE_OF, metrics.FAIL, getRedisError(res.Err()))
		return res.Err()
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, ip, metrics.MAKE_SLAVE_OF, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return nil
}

func (c *client) GetSentinelMonitor(ip string, sentinelPort string) (string, string, error) {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, sentinelPort),
		Password: "",
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	cmd := rediscli.NewSliceCmd(context.TODO(), "SENTINEL", "master", masterName)
	err := rClient.Process(context.TODO(), cmd)
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_SENTINEL_MONITOR, metrics.FAIL, getRedisError(err))
		return "", "", err
	}
	res, err := cmd.Result()
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_SENTINEL_MONITOR, metrics.FAIL, getRedisError(err))
		return "", "", err
	}
	masterIP := res[3].(string)
	masterPort := res[5].(string)
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.GET_SENTINEL_MONITOR, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return masterIP, masterPort, nil
}

func (c *client) SetCustomSentinelConfig(ip string, sentinelPort string, configs []string) error {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, sentinelPort),
		Password: "",
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()

	for _, config := range configs {
		param, value, err := c.getConfigParameters(config)
		if err != nil {
			return err
		}
		if err := c.applySentinelConfig(param, value, rClient); err != nil {
			return err
		}
	}
	return nil
}

func (c *client) SentinelCheckQuorum(ip string, sentinelPort string) error {

	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, sentinelPort),
		Password: "",
		DB:       0,
	}
	rClient := rediscli.NewSentinelClient(options)
	defer rClient.Close()
	cmd := rClient.CkQuorum(context.TODO(), masterName)
	res, err := cmd.Result()

	if err != nil {
		log.Warnf("Unable to get result for CKQUORUM comand")
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.CHECK_SENTINEL_QUORUM, metrics.FAIL, getRedisError(err))
		return err
	}
	log.Debugf("SentinelCheckQuorum cmd result: %s", res)
	s := strings.Split(res, " ")
	status := s[0]
	quorum := s[1]

	if status == "" {
		log.Errorf("quorum command result unexpected output")
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.CHECK_SENTINEL_QUORUM, metrics.FAIL, "quorum command result unexpected output")
		return fmt.Errorf("quorum command result unexpected output")
	}
	if status == "(error)" && quorum == "NOQUORUM" {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.CHECK_SENTINEL_QUORUM, metrics.SUCCESS, "NOQUORUM")
		return fmt.Errorf("quorum Not available")

	} else if status == "OK" {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.CHECK_SENTINEL_QUORUM, metrics.SUCCESS, "QUORUM")
		return nil
	} else {
		log.Errorf("quorum command status unexpected !!!")
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, ip, metrics.CHECK_SENTINEL_QUORUM, metrics.FAIL, "quorum command status unexpected output")
		return fmt.Errorf("quorum status unexpected %s", status)
	}

}
func (c *client) SetCustomRedisConfig(ip string, port string, configs []string, password string) error {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, port),
		Password: password,
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()

	for _, config := range configs {
		param, value, err := c.getConfigParameters(config)
		if err != nil {
			return err
		}
		// If the configuration is an empty line , it will result in an incorrect configSet, which will not run properly down the line.
		// `config set save ""` should support
		if strings.TrimSpace(param) == "" {
			continue
		}
		if err := c.applyRedisConfig(param, value, rClient); err != nil {
			return err
		}
	}
	return nil
}

func (c *client) applyRedisConfig(parameter string, value string, rClient *rediscli.Client) error {
	result := rClient.ConfigSet(context.TODO(), parameter, value)
	if nil != result.Err() {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, strings.Split(rClient.Options().Addr, ":")[0], metrics.APPLY_REDIS_CONFIG, metrics.FAIL, getRedisError(result.Err()))
		return result.Err()
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, strings.Split(rClient.Options().Addr, ":")[0], metrics.APPLY_REDIS_CONFIG, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return result.Err()
}

func (c *client) applySentinelConfig(parameter string, value string, rClient *rediscli.Client) error {
	cmd := rediscli.NewStatusCmd(context.TODO(), "SENTINEL", "set", masterName, parameter, value)
	err := rClient.Process(context.TODO(), cmd)
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, strings.Split(rClient.Options().Addr, ":")[0], metrics.APPLY_SENTINEL_CONFIG, metrics.FAIL, getRedisError(err))
		return err
	}
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_SENTINEL, strings.Split(rClient.Options().Addr, ":")[0], metrics.APPLY_SENTINEL_CONFIG, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return cmd.Err()
}

func (c *client) getConfigParameters(config string) (parameter string, value string, err error) {
	s := strings.Split(config, " ")
	if len(s) < 2 {
		return "", "", fmt.Errorf("configuration '%s' malformed", config)
	}
	if len(s) == 2 && s[1] == `""` {
		return s[0], "", nil
	}
	return s[0], strings.Join(s[1:], " "), nil
}

func (c *client) SlaveIsReady(ip, port, password string) (bool, error) {
	options := &rediscli.Options{
		Addr:     net.JoinHostPort(ip, port),
		Password: password,
		DB:       0,
	}
	rClient := rediscli.NewClient(options)
	defer rClient.Close()
	info, err := rClient.Info(context.TODO(), "replication").Result()
	if err != nil {
		c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, strings.Split(rClient.Options().Addr, ":")[0], metrics.SLAVE_IS_READY, metrics.FAIL, getRedisError(err))
		return false, err
	}

	ok := !strings.Contains(info, redisSyncing) &&
		!strings.Contains(info, redisToldNoMaster) &&
		strings.Contains(info, redisLinkUp)
	c.metricsRecorder.RecordRedisOperation(metrics.KIND_REDIS, strings.Split(rClient.Options().Addr, ":")[0], metrics.SLAVE_IS_READY, metrics.SUCCESS, metrics.NOT_APPLICABLE)
	return ok, nil
}

// How Redis says it is unhappy with the credential it was offered. Matching on
// the reply text is the only signal available, so the operator's ability to
// recover from a password change rests on these strings.
const (
	// It wants a password and got none.
	noAuthReply = "NOAUTH"
	// It got the wrong one.
	wrongPassReply = "WRONGPASS"
	// It wants none and got one, which is what adding auth.secretPath to a
	// failover whose pods are already running produces.
	noPasswordSetReply       = "without any password configured"
	noPasswordSetLegacyReply = "but no password is set"
)

// IsAuthError reports whether Redis refused the credential we offered, rather
// than failing for some other reason.
//
// All three answers mean the same thing to the operator: the running Redis is
// not using the password the RedisFailover's secret currently holds. Redis
// answers NOAUTH when it wants a password and got none, WRONGPASS when it got
// the wrong one, and complains that no password is configured when it wants
// none and got one. That last case is the one an operator hits first, by adding
// auth.secretPath to a failover whose pods are already running.
//
// Waiting cannot resolve any of them. The pods have to restart to pick up the
// credential the spec now describes.
func IsAuthError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, noAuthReply) ||
		strings.Contains(msg, wrongPassReply) ||
		strings.Contains(msg, noPasswordSetReply) ||
		strings.Contains(msg, noPasswordSetLegacyReply)
}

// IsServerRejection reports whether a Redis instance replied to refuse a
// command, as against the operator failing to reach it. Only a reply means the
// command was considered and found unacceptable, which is what makes the next
// instance's answer predictable. A dial failure, a timeout or a closed client
// leaves the command untried and says nothing about it.
func IsServerRejection(err error) bool {
	var reply rediscli.Error
	return errors.As(err, &reply)
}

// The reply a Sentinel gives to a failover it will not start because it is
// already running one for that master.
const failoverInProgressReply = "INPROG"

// IsFailoverUnderWay reports whether a Sentinel replied that it is already
// promoting a replica of the master it was asked about. The reply refuses the
// command, and it says the promotion the command asked for is happening, so a
// caller reading every refusal as nothing in motion has this one backwards.
func IsFailoverUnderWay(err error) bool {
	return err != nil && strings.Contains(err.Error(), failoverInProgressReply)
}

func getRedisError(err error) string {
	if strings.Contains(err.Error(), noAuthReply) {
		return metrics.NOAUTH
	} else if strings.Contains(err.Error(), wrongPassReply) {
		return metrics.WRONG_PASSWORD_USED
	} else if strings.Contains(err.Error(), "NOPERM") {
		return metrics.NOPERM
	} else if strings.Contains(err.Error(), "i/o timeout") {
		return metrics.IO_TIMEOUT
	} else if strings.Contains(err.Error(), "connection refused") {
		return metrics.CONNECTION_REFUSED
	} else {
		return "MISC"
	}
}
