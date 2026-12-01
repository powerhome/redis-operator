package redisfailover_test

import (
	"errors"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	redisfailoverv1 "github.com/spotahome/redis-operator/api/redisfailover/v1"
	"github.com/spotahome/redis-operator/log"
	"github.com/spotahome/redis-operator/metrics"
	mRFService "github.com/spotahome/redis-operator/mocks/operator/redisfailover/service"
	mK8SService "github.com/spotahome/redis-operator/mocks/service/k8s"
	rfOperator "github.com/spotahome/redis-operator/operator/redisfailover"
	rfservice "github.com/spotahome/redis-operator/operator/redisfailover/service"
)

func TestCheckAndHeal(t *testing.T) {
	tests := []struct {
		name                           string
		nMasters                       int
		nRedis                         int
		forceNewMasterNoQrm            bool
		forceNewMasterFirstBoot        bool
		singleMasterTest               bool
		slavesOK                       bool
		sentinelMonitorOK              bool
		sentinelNumberInMemoryOK       bool
		sentinelSlavesNumberInMemoryOK bool
		redisCheckNumberOK             bool
		redisSetMasterOnAllOK          bool
		bootstrapping                  bool
		allowSentinels                 bool
	}{
		{
			name:                           "Everything ok, no need to heal",
			nMasters:                       1,
			nRedis:                         3,
			singleMasterTest:               false,
			forceNewMasterNoQrm:            false,
			forceNewMasterFirstBoot:        false,
			slavesOK:                       true,
			sentinelMonitorOK:              true,
			sentinelNumberInMemoryOK:       true,
			sentinelSlavesNumberInMemoryOK: true,
			redisCheckNumberOK:             true,
			redisSetMasterOnAllOK:          true,
			bootstrapping:                  false,
			allowSentinels:                 false,
		},
		{
			name:                           "Multiple masters",
			nMasters:                       2,
			nRedis:                         3,
			singleMasterTest:               false,
			forceNewMasterNoQrm:            false,
			forceNewMasterFirstBoot:        false,
			slavesOK:                       true,
			sentinelMonitorOK:              true,
			sentinelNumberInMemoryOK:       true,
			sentinelSlavesNumberInMemoryOK: true,
			redisCheckNumberOK:             true,
			redisSetMasterOnAllOK:          true,
			bootstrapping:                  false,
			allowSentinels:                 false,
		},
		{
			name:                           "No masters but wait",
			nMasters:                       0,
			nRedis:                         3,
			singleMasterTest:               false,
			forceNewMasterNoQrm:            false,
			forceNewMasterFirstBoot:        false,
			slavesOK:                       true,
			sentinelMonitorOK:              true,
			sentinelNumberInMemoryOK:       true,
			sentinelSlavesNumberInMemoryOK: true,
			redisCheckNumberOK:             true,
			redisSetMasterOnAllOK:          true,
			bootstrapping:                  false,
			allowSentinels:                 false,
		},
		{
			name:                           "No masters, only one redis available, make master",
			nMasters:                       0,
			nRedis:                         1,
			singleMasterTest:               true,
			forceNewMasterNoQrm:            false,
			forceNewMasterFirstBoot:        false,
			slavesOK:                       true,
			sentinelMonitorOK:              true,
			sentinelNumberInMemoryOK:       true,
			sentinelSlavesNumberInMemoryOK: true,
			redisCheckNumberOK:             true,
			redisSetMasterOnAllOK:          true,
			bootstrapping:                  false,
			allowSentinels:                 false,
		},
		{
			name:                           "No masters,No sentinel quorum set random",
			nMasters:                       0,
			nRedis:                         3,
			singleMasterTest:               false,
			forceNewMasterNoQrm:            true,
			forceNewMasterFirstBoot:        false,
			slavesOK:                       true,
			sentinelMonitorOK:              true,
			sentinelNumberInMemoryOK:       true,
			redisCheckNumberOK:             true,
			redisSetMasterOnAllOK:          true,
			sentinelSlavesNumberInMemoryOK: true,
			allowSentinels:                 false,
		},
		{
			name:                           "No masters,Sentinel Quorum but slave of local host set random",
			nMasters:                       0,
			nRedis:                         3,
			singleMasterTest:               false,
			forceNewMasterNoQrm:            false,
			forceNewMasterFirstBoot:        true,
			slavesOK:                       true,
			sentinelMonitorOK:              true,
			sentinelNumberInMemoryOK:       true,
			redisCheckNumberOK:             true,
			redisSetMasterOnAllOK:          true,
			sentinelSlavesNumberInMemoryOK: true,
			allowSentinels:                 false,
		},
		{
			name:                           "Slaves from master wrong",
			nMasters:                       1,
			nRedis:                         3,
			singleMasterTest:               false,
			forceNewMasterNoQrm:            false,
			forceNewMasterFirstBoot:        false,
			slavesOK:                       false,
			sentinelMonitorOK:              true,
			sentinelNumberInMemoryOK:       true,
			sentinelSlavesNumberInMemoryOK: true,
			redisCheckNumberOK:             true,
			redisSetMasterOnAllOK:          true,
			bootstrapping:                  false,
			allowSentinels:                 false,
		},
		{
			name:                           "Sentinels not pointing correct monitor",
			nMasters:                       1,
			nRedis:                         3,
			singleMasterTest:               false,
			forceNewMasterNoQrm:            false,
			forceNewMasterFirstBoot:        false,
			slavesOK:                       true,
			sentinelMonitorOK:              false,
			sentinelNumberInMemoryOK:       true,
			sentinelSlavesNumberInMemoryOK: true,
			redisCheckNumberOK:             true,
			redisSetMasterOnAllOK:          true,
			bootstrapping:                  false,
			allowSentinels:                 false,
		},
		{
			name:                           "Sentinels with wrong number of sentinels",
			nMasters:                       1,
			nRedis:                         3,
			singleMasterTest:               false,
			forceNewMasterNoQrm:            false,
			forceNewMasterFirstBoot:        false,
			slavesOK:                       true,
			sentinelMonitorOK:              true,
			sentinelNumberInMemoryOK:       false,
			sentinelSlavesNumberInMemoryOK: true,
			redisCheckNumberOK:             true,
			redisSetMasterOnAllOK:          true,
			bootstrapping:                  false,
			allowSentinels:                 false,
		},
		{
			name:                           "Sentinels with wrong number of slaves",
			nMasters:                       1,
			nRedis:                         3,
			singleMasterTest:               false,
			forceNewMasterNoQrm:            false,
			forceNewMasterFirstBoot:        false,
			slavesOK:                       true,
			sentinelMonitorOK:              true,
			sentinelNumberInMemoryOK:       true,
			sentinelSlavesNumberInMemoryOK: false,
			redisCheckNumberOK:             true,
			redisSetMasterOnAllOK:          true,
			bootstrapping:                  false,
			allowSentinels:                 false,
		},
		{
			name:                  "Bootstrapping Mode",
			nMasters:              1,
			nRedis:                3,
			redisCheckNumberOK:    true,
			redisSetMasterOnAllOK: true,
			bootstrapping:         true,
			allowSentinels:        false,
		},
		{
			name:                  "Bootstrapping Mode with failure to check redis number",
			nMasters:              1,
			nRedis:                3,
			redisCheckNumberOK:    false,
			redisSetMasterOnAllOK: true,
			bootstrapping:         true,
			allowSentinels:        false,
		},
		{
			name:                  "Bootstrapping Mode with failure to set master on all",
			nMasters:              1,
			nRedis:                3,
			redisCheckNumberOK:    true,
			redisSetMasterOnAllOK: false,
			bootstrapping:         true,
			allowSentinels:        false,
		},
		{
			name:                           "Bootstrapping Mode that allows sentinels",
			nMasters:                       1,
			nRedis:                         3,
			redisCheckNumberOK:             true,
			redisSetMasterOnAllOK:          true,
			sentinelMonitorOK:              true,
			sentinelNumberInMemoryOK:       true,
			sentinelSlavesNumberInMemoryOK: true,
			bootstrapping:                  true,
			allowSentinels:                 true,
		},
		{
			name:                           "Bootstrapping Mode that allows sentinels sentinel monitor fails",
			nMasters:                       1,
			nRedis:                         3,
			redisCheckNumberOK:             true,
			redisSetMasterOnAllOK:          true,
			sentinelMonitorOK:              false,
			sentinelNumberInMemoryOK:       true,
			sentinelSlavesNumberInMemoryOK: true,
			bootstrapping:                  true,
			allowSentinels:                 true,
		},
		{
			name:                           "Bootstrapping Mode that allows sentinels sentinel with wrong number of sentinels",
			nMasters:                       1,
			nRedis:                         3,
			redisCheckNumberOK:             true,
			redisSetMasterOnAllOK:          true,
			sentinelMonitorOK:              true,
			sentinelNumberInMemoryOK:       false,
			sentinelSlavesNumberInMemoryOK: true,
			bootstrapping:                  true,
			allowSentinels:                 true,
		},
		{
			name:                           "Bootstrapping Mode that allows sentinels sentinel with wrong number of slaves",
			nMasters:                       1,
			nRedis:                         3,
			redisCheckNumberOK:             true,
			redisSetMasterOnAllOK:          true,
			sentinelMonitorOK:              true,
			sentinelNumberInMemoryOK:       true,
			sentinelSlavesNumberInMemoryOK: false,
			bootstrapping:                  true,
			allowSentinels:                 true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert := assert.New(t)

			allowSentinels := true
			bootstrappingTests := test.bootstrapping
			bootstrapMaster := "127.0.0.1"
			bootstrapMasterPort := "6379"

			rf := generateRF(false, bootstrappingTests)
			if bootstrappingTests {
				allowSentinels = test.allowSentinels
				rf.Spec.BootstrapNode.AllowSentinels = allowSentinels
			}
			if test.singleMasterTest {
				rf.Spec.Redis.Replicas = 1
			}

			expErr := false
			continueTests := true

			master := "0.0.0.0"
			sentinel := "1.1.1.1"

			config := generateConfig()
			mk := &mK8SService.Services{}
			mrfs := &mRFService.RedisFailoverClient{}
			mrfc := &mRFService.RedisFailoverCheck{}
			mrfh := &mRFService.RedisFailoverHeal{}

			if test.redisCheckNumberOK {
				mrfc.On("IsRedisRunning", rf).Once().Return(true)
			} else {
				continueTests = false
				mrfc.On("IsRedisRunning", rf).Once().Return(false)
			}

			if allowSentinels {
				mrfc.On("IsSentinelRunning", rf).Once().Return(true)
			}

			if bootstrappingTests && continueTests {
				// Probed for a refused credential before anything that
				// authenticates. Nothing is refusing here, so the count is
				// irrelevant and the flow carries on.
				mrfc.On("GetNumberMasters", rf).Once().Return(0, nil)
				// once to get ips for config update, once for the UpdateRedisesPods go right
				mrfc.On("GetRedisesIPs", rf).Twice().Return([]string{"0.0.0.1", "0.0.0.2", "0.0.0.3"}, nil)
				mrfh.On("SetRedisCustomConfig", "0.0.0.1", rf).Once().Return(nil)
				mrfh.On("SetRedisCustomConfig", "0.0.0.2", rf).Once().Return(nil)
				mrfh.On("SetRedisCustomConfig", "0.0.0.3", rf).Once().Return(nil)
				mrfc.On("CheckRedisSlavesReady", "0.0.0.1", rf).Once().Return(true, nil)
				mrfc.On("CheckRedisSlavesReady", "0.0.0.2", rf).Once().Return(true, nil)
				mrfc.On("CheckRedisSlavesReady", "0.0.0.3", rf).Once().Return(true, nil)
				mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("1", nil)
				mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
				mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)

				if test.redisSetMasterOnAllOK {
					mrfh.On("SetExternalMasterOnAll", bootstrapMaster, bootstrapMasterPort, rf).Once().Return(nil)
				} else {
					expErr = true
					mrfh.On("SetExternalMasterOnAll", bootstrapMaster, bootstrapMasterPort, rf).Once().Return(errors.New(""))
				}
			} else if continueTests {
				mrfc.On("GetNumberMasters", rf).Once().Return(test.nMasters, nil)
				switch test.nMasters {
				case 0:
					//mrfc.On("GetRedisesIPs", rf).Once().Return(make([]string, test.nRedis), nil)
					if rf.Spec.Redis.Replicas == 1 {
						mrfh.On("SetOldestAsMaster", rf).Once().Return(nil)
						continueTests = false
						break
					}
					mrfc.On("GetMaxRedisPodTime", rf).Once().Return(1*time.Hour, nil)
					if test.forceNewMasterNoQrm {
						mrfc.On("CheckSentinelQuorum", rf).Once().Return(1, errors.New(""))
						mrfh.On("SetOldestAsMaster", rf).Once().Return(nil)
					} else if test.forceNewMasterFirstBoot {
						mrfc.On("CheckSentinelQuorum", rf).Once().Return(3, nil)
						mrfc.On("CheckIfMasterLocalhost", rf).Once().Return(true, nil)
						mrfh.On("SetOldestAsMaster", rf).Once().Return(nil)
					} else {
						mrfc.On("CheckSentinelQuorum", rf).Once().Return(3, nil)
						mrfc.On("CheckIfMasterLocalhost", rf).Once().Return(false, nil)
						continueTests = false
					}

				case 1:
					break
				default:
					// always expect error
					expErr = true
				}
				if !expErr && continueTests {
					mrfc.On("GetMasterIP", rf).Twice().Return(master, nil)
					if test.slavesOK {
						mrfc.On("CheckAllSlavesFromMaster", master, rf).Once().Return(nil)
						mrfc.On("CheckNumberRedisConnectedSlaves", master, rf).Once().Return(nil)
					} else {
						mrfc.On("CheckAllSlavesFromMaster", master, rf).Once().Return(errors.New(""))
						mrfc.On("CheckNumberRedisConnectedSlaves", master, rf).Once().Return(errors.New(""))
						mrfh.On("ResetReplicaConnections", master, rf).Once().Return(nil)
						if test.redisSetMasterOnAllOK {
							mrfh.On("SetMasterOnAll", master, rf).Once().Return(nil)
						} else {
							expErr = true
							mrfh.On("SetMasterOnAll", master, rf).Once().Return(errors.New(""))
						}

					}
					mrfc.On("GetRedisesIPs", rf).Twice().Return([]string{master}, nil)
					mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("1", nil)
					mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
					mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
					mrfc.On("GetRedisesMasterPod", rf).Once().Return(master, nil)
					mrfc.On("GetPodRevisionHash", master, rf).Once().Return("1", nil)
					mrfh.On("SetRedisCustomConfig", master, rf).Once().Return(nil)
				}
			}

			// Replacing a stale Sentinel runs on every pass, including the ones
			// that stop early above, so these answer wherever it is reached. No
			// pod is stale here, which the rollout tests cover in their own right.
			if allowSentinels {
				mrfc.On("GetSentinelSetUpdateRevision", rf).Maybe().Return("1", nil)
				mrfc.On("GetSentinelsPods", rf).Maybe().Return([]string{"rfs-test-0"}, nil)
				mrfc.On("GetPodRevisionHash", "rfs-test-0", rf).Maybe().Return("1", nil)
			}

			if allowSentinels && !expErr && continueTests {
				mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{sentinel}, nil)
				if test.sentinelMonitorOK {
					if test.bootstrapping {
						mrfc.On("CheckSentinelMonitor", sentinel, "26379", bootstrapMaster, bootstrapMasterPort).Once().Return(nil)
					} else {
						mrfc.On("CheckSentinelMonitor", sentinel, "26379", master, "0").Once().Return(nil)
					}
				} else {
					if test.bootstrapping {
						mrfc.On("CheckSentinelMonitor", sentinel, "26379", bootstrapMaster, bootstrapMasterPort).Once().Return(errors.New(""))
						mrfh.On("NewSentinelMonitorWithPort", sentinel, bootstrapMaster, bootstrapMasterPort, rf).Once().Return(nil)
					} else {
						mrfc.On("CheckSentinelMonitor", sentinel, "26379", master, "0").Once().Return(errors.New(""))
						mrfh.On("NewSentinelMonitor", sentinel, master, rf).Once().Return(nil)
					}
				}
				if test.sentinelNumberInMemoryOK {
					mrfc.On("CheckSentinelNumberInMemory", sentinel, rf).Once().Return(nil)
				} else {
					mrfc.On("CheckSentinelNumberInMemory", sentinel, rf).Once().Return(errors.New(""))
					mrfh.On("RestoreSentinel", sentinel, "26379").Once().Return(nil)
				}
				if test.sentinelSlavesNumberInMemoryOK {
					mrfc.On("CheckSentinelSlavesNumberInMemory", sentinel, rf).Once().Return(nil)
				} else {
					mrfc.On("CheckSentinelSlavesNumberInMemory", sentinel, rf).Once().Return(errors.New(""))
					mrfh.On("RestoreSentinel", sentinel, "26379").Once().Return(nil)
				}
				mrfh.On("SetSentinelCustomConfig", sentinel, rf).Once().Return(nil)
			}

			handler := rfOperator.NewRedisFailoverHandler(config, mrfs, mrfc, mrfh, mk, metrics.Dummy, log.Dummy)
			err := handler.CheckAndHeal(rf)

			if expErr {
				assert.Error(err)
			} else {
				assert.NoError(err)
			}
			mrfc.AssertExpectations(t)
			mrfh.AssertExpectations(t)
		})
	}
}

// Adding auth.secretPath to a running failover, or rotating the secret it names,
// leaves the running Redis using a password the operator no longer has. Every
// check in CheckAndHeal authenticates, so without this the failover wedges at
// the first one and never reaches anything that could repair it.
func TestCheckAndHealAppliesACredentialChange(t *testing.T) {
	tests := []struct {
		name          string
		err           error
		staleRevs     map[string]string
		failRestart   string
		wantAttempted []string
		wantErr       bool
	}{
		{
			name:      "restarts every stale pod together",
			err:       errors.New("WRONGPASS invalid username-password pair or user is disabled."),
			staleRevs: map[string]string{"rfr-test-0": "old", "rfr-test-1": "old", "rfr-test-2": "old"},
			// Together, not one per pass: a pod that has restarted cannot
			// replicate with one that has not, so a partial restart leaves a
			// split that nothing resolves.
			wantAttempted: []string{"rfr-test-0", "rfr-test-1", "rfr-test-2"},
		},
		{
			name:          "restarts only the pods that are stale",
			err:           errors.New("NOAUTH Authentication required."),
			staleRevs:     map[string]string{"rfr-test-0": "current", "rfr-test-1": "old", "rfr-test-2": "current"},
			wantAttempted: []string{"rfr-test-1"},
		},
		{
			// Giving up here would leave some pods on the new password and some
			// on the old, replication between them refused: the split the
			// together-or-not-at-all rule exists to prevent. The failure is
			// reported once every pod has been tried.
			name:          "tries every stale pod even when one restart is refused",
			err:           errors.New("WRONGPASS invalid username-password pair or user is disabled."),
			staleRevs:     map[string]string{"rfr-test-0": "old", "rfr-test-1": "old", "rfr-test-2": "old"},
			failRestart:   "rfr-test-0",
			wantAttempted: []string{"rfr-test-0", "rfr-test-1", "rfr-test-2"},
			wantErr:       true,
		},
		{
			// Restarting cannot fix a secret that is simply wrong, and repeating
			// it would be an endless restart loop.
			name:          "refuses to restart pods that already carry the current configuration",
			err:           errors.New("WRONGPASS invalid username-password pair or user is disabled."),
			staleRevs:     map[string]string{"rfr-test-0": "current", "rfr-test-1": "current"},
			wantAttempted: nil,
			wantErr:       true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert := assert.New(t)

			config := generateConfig()
			rf := generateRF(false, false)
			mrfs := &mRFService.RedisFailoverClient{}
			mrfc := &mRFService.RedisFailoverCheck{}
			mrfh := &mRFService.RedisFailoverHeal{}
			mk := &mK8SService.Services{}

			names := []string{}
			for name := range test.staleRevs {
				names = append(names, name)
			}
			sort.Strings(names)

			mrfc.On("IsRedisRunning", rf).Once().Return(true)
			mrfc.On("IsSentinelRunning", rf).Once().Return(true)
			mrfc.On("GetNumberMasters", rf).Once().Return(0, test.err)
			stale := []string{}
			for _, name := range names {
				if test.staleRevs[name] != "current" {
					stale = append(stale, name)
				}
			}
			mrfc.On("GetRedisesPodsWithStalePassword", rf).Once().Return(stale, nil)

			// Replacing a stale Sentinel is reached on this pass too, and a
			// credential change is not what it looks at.
			mrfc.On("GetSentinelSetUpdateRevision", rf).Maybe().Return("1", nil)
			mrfc.On("GetSentinelsPods", rf).Maybe().Return([]string{}, nil)

			attempted := []string{}
			for _, name := range stale {
				call := mrfh.On("DeletePod", name, rf).Once().Run(func(args mock.Arguments) {
					attempted = append(attempted, args.Get(0).(string))
				})
				if name == test.failRestart {
					call.Return(errors.New("pods \"" + name + "\" is forbidden"))
				} else {
					call.Return(nil)
				}
			}

			handler := rfOperator.NewRedisFailoverHandler(config, mrfs, mrfc, mrfh, mk, metrics.Dummy, log.Dummy)
			err := handler.CheckAndHeal(rf)

			if test.wantErr {
				assert.Error(err)
			} else {
				assert.NoError(err)
			}
			sort.Strings(attempted)
			assert.Equal(test.wantAttempted, nilIfEmpty(attempted))
			mrfc.AssertExpectations(t)
			mrfh.AssertExpectations(t)
		})
	}
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

// A bootstrapping failover never reaches the credential handling in
// CheckAndHeal, which routes to its own path on the first line, and everything
// on that path authenticates. Without this a password change wedges there
// exactly as it used to elsewhere.
func TestCheckAndHealBootstrapModeAppliesACredentialChange(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantRoll bool
	}{
		{
			name:     "restarts the pods when Redis refuses the configured password",
			err:      errors.New("WRONGPASS invalid username-password pair or user is disabled."),
			wantRoll: true,
		},
		{
			// Every pod is a replica of the external node while bootstrapping,
			// so no masters is the normal state and must not look like a fault.
			name:     "carries on when there is simply no master among the pods",
			err:      nil,
			wantRoll: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert := assert.New(t)

			config := generateConfig()
			rf := generateRF(false, true)
			mrfs := &mRFService.RedisFailoverClient{}
			mrfc := &mRFService.RedisFailoverCheck{}
			mrfh := &mRFService.RedisFailoverHeal{}
			mk := &mK8SService.Services{}

			mrfc.On("IsRedisRunning", rf).Once().Return(true)
			mrfc.On("GetNumberMasters", rf).Once().Return(0, test.err)

			if test.wantRoll {
				mrfc.On("GetRedisesPodsWithStalePassword", rf).Once().Return([]string{"rfr-test-0", "rfr-test-1"}, nil)
				mrfh.On("DeletePod", "rfr-test-0", rf).Once().Return(nil)
				mrfh.On("DeletePod", "rfr-test-1", rf).Once().Return(nil)
			} else {
				// Reached only if the probe let the flow through.
				mrfc.On("GetRedisesIPs", rf).Twice().Return([]string{"0.0.0.1"}, nil)
				mrfc.On("CheckRedisSlavesReady", "0.0.0.1", rf).Once().Return(true, nil)
				mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("1", nil)
				mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
				mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
				mrfh.On("SetRedisCustomConfig", "0.0.0.1", rf).Once().Return(nil)
				mrfh.On("SetExternalMasterOnAll", "127.0.0.1", "6379", rf).Once().Return(nil)
			}

			handler := rfOperator.NewRedisFailoverHandler(config, mrfs, mrfc, mrfh, mk, metrics.Dummy, log.Dummy)
			assert.NoError(handler.CheckAndHeal(rf))

			mrfc.AssertExpectations(t)
			mrfh.AssertExpectations(t)
		})
	}
}

// Holding off has no time limit: a node that never answers keeps the failover
// here until someone intervenes. Saying so on the resource is the difference
// between a cluster visibly waiting on a named node and one that is merely down.
func TestCheckAndHealReportsThatTheMasterCouldNotBeDetermined(t *testing.T) {
	unreachable := errors.New("dial tcp 10.0.0.1:6379: connect: connection refused")

	t.Run("records the condition and says why", func(t *testing.T) {
		assert := assert.New(t)

		config := generateConfig()
		rf := generateRF(false, false)
		mrfs := &mRFService.RedisFailoverClient{}
		mrfc := &mRFService.RedisFailoverCheck{}
		mrfh := &mRFService.RedisFailoverHeal{}
		mk := &mK8SService.Services{}

		mrfc.On("IsRedisRunning", rf).Once().Return(true)
		mrfc.On("IsSentinelRunning", rf).Once().Return(true)
		mrfc.On("GetNumberMasters", rf).Once().Return(0, unreachable)
		mrfs.On("UpdateStatus", rf).Once().Return(rf, nil)
		mrfc.On("GetSentinelSetUpdateRevision", rf).Maybe().Return("1", nil)
		mrfc.On("GetSentinelsPods", rf).Maybe().Return([]string{}, nil)

		handler := rfOperator.NewRedisFailoverHandler(config, mrfs, mrfc, mrfh, mk, metrics.Dummy, log.Dummy)
		assert.Error(handler.CheckAndHeal(rf))

		if assert.NotEmpty(rf.Status.Conditions) {
			last := rf.Status.Conditions[len(rf.Status.Conditions)-1]
			assert.Equal(redisfailoverv1.AppStateMasterUnknown, last.Type)
			// The message is a printer column, so it has to name the cause.
			assert.Contains(last.Message, "could not be inspected")
			assert.Contains(last.Message, "connection refused")
		}
		mrfs.AssertExpectations(t)
	})

	t.Run("does not rewrite the status on every pass", func(t *testing.T) {
		assert := assert.New(t)

		config := generateConfig()
		rf := generateRF(false, false)
		rf.Status.AddCondition(redisfailoverv1.ClusterCondition{
			Status:  redisfailoverv1.ConditionTrue,
			Type:    redisfailoverv1.AppStateMasterUnknown,
			Message: "already reported",
		})

		mrfs := &mRFService.RedisFailoverClient{}
		mrfc := &mRFService.RedisFailoverCheck{}
		mrfh := &mRFService.RedisFailoverHeal{}
		mk := &mK8SService.Services{}

		mrfc.On("IsRedisRunning", rf).Once().Return(true)
		mrfc.On("GetSentinelSetUpdateRevision", rf).Maybe().Return("1", nil)
		mrfc.On("GetSentinelsPods", rf).Maybe().Return([]string{}, nil)
		mrfc.On("IsSentinelRunning", rf).Once().Return(true)
		mrfc.On("GetNumberMasters", rf).Once().Return(0, unreachable)

		handler := rfOperator.NewRedisFailoverHandler(config, mrfs, mrfc, mrfh, mk, metrics.Dummy, log.Dummy)
		assert.Error(handler.CheckAndHeal(rf))

		// The hold can last indefinitely, so writing it once is the point.
		mrfs.AssertNotCalled(t, "UpdateStatus", rf)
	})
}

func TestUpdate(t *testing.T) {
	type podStatus struct {
		pod    corev1.Pod
		ready  bool
		master bool
	}
	tests := []struct {
		name          string
		pods          []podStatus
		ssVersion     string
		errExpected   bool
		bootstrapping bool
		noMaster      bool
		// The sentinels hold no replica they could promote, so the master stays.
		noFailoverCandidate bool
	}{
		{
			name: "all ok, no change needed",
			pods: []podStatus{
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave1",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.0",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave2",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.1",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "master",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "1.1.1.1",
						},
					},
					master: true,
					ready:  true,
				},
			},
			ssVersion:     "10",
			errExpected:   false,
			bootstrapping: false,
		},
		{
			name: "syncing",
			pods: []podStatus{
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave1",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.0",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave2",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.1",
						},
					},
					master: false,
					ready:  false,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "master",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "1.1.1.1",
						},
					},
					master: true,
					ready:  true,
				},
			},
			ssVersion:     "10",
			errExpected:   false,
			bootstrapping: false,
		},
		{
			name: "pod version incorrect",
			pods: []podStatus{
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave1",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.0",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave2",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.1",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "master",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "1.1.1.1",
						},
					},
					master: true,
					ready:  true,
				},
			},
			ssVersion:     "1",
			errExpected:   false,
			bootstrapping: false,
		},
		{
			name: "master version incorrect",
			pods: []podStatus{
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave1",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.0",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave2",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.1",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "master",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "1",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "1.1.1.1",
						},
					},
					master: true,
					ready:  true,
				},
			},
			ssVersion:     "10",
			errExpected:   false,
			bootstrapping: false,
		},
		{
			name: "master held back while no sentinel could promote a replica",
			pods: []podStatus{
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave1",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.0",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave2",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.1",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "master",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "1",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "1.1.1.1",
						},
					},
					master: true,
					ready:  true,
				},
			},
			ssVersion:           "10",
			errExpected:         false,
			bootstrapping:       false,
			noFailoverCandidate: true,
		},
		{
			name: "all ok, no change needed when in bootstrap mode",
			pods: []podStatus{
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave1",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.0",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave2",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.1",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave3",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "1.1.1.1",
						},
					},
					master: false,
					ready:  true,
				},
			},
			ssVersion:     "10",
			errExpected:   false,
			bootstrapping: true,
		},
		{
			name: "syncing when in bootstrap mode",
			pods: []podStatus{
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave1",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.0",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave2",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.1",
						},
					},
					master: false,
					ready:  false,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave3",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "1.1.1.1",
						},
					},
					master: false,
					ready:  true,
				},
			},
			ssVersion:     "10",
			errExpected:   false,
			bootstrapping: true,
		},
		{
			name: "pod version incorrect when in bootstrap mode",
			pods: []podStatus{
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave1",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.0",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave2",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.1",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave3",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "1.1.1.1",
						},
					},
					master: false,
					ready:  true,
				},
			},
			ssVersion:     "1",
			errExpected:   false,
			bootstrapping: true,
		},
		{
			name: "when no master exists",
			pods: []podStatus{
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave1",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.0",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave2",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "0.0.0.1",
						},
					},
					master: false,
					ready:  true,
				},
				{
					pod: corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: "slave3",
							Labels: map[string]string{
								appsv1.ControllerRevisionHashLabelKey: "10",
							},
						},
						Status: corev1.PodStatus{
							PodIP: "1.1.1.1",
						},
					},
					master: false,
					ready:  true,
				},
			},
			ssVersion:     "10",
			errExpected:   true,
			bootstrapping: false,
			noMaster:      true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert := assert.New(t)

			rf := generateRF(false, test.bootstrapping)

			config := generateConfig()
			mrfs := &mRFService.RedisFailoverClient{}

			mrfc := &mRFService.RedisFailoverCheck{}
			mrfc.On("GetRedisesIPs", rf).Once().Return([]string{"0.0.0.0", "0.0.0.1", "1.1.1.1"}, nil)

			next := true
			if !test.bootstrapping {
				master := "1.1.1.1"
				if test.noMaster {
					master = ""
				}
				mrfc.On("GetMasterIP", rf).Once().Return(master, nil)
			}

			for _, pod := range test.pods {
				if !pod.master {
					mrfc.On("CheckRedisSlavesReady", pod.pod.Status.PodIP, rf).Once().Return(pod.ready, nil)
				}
				if !pod.ready {
					next = false
					break
				}
			}
			mrfh := &mRFService.RedisFailoverHeal{}

			if next {
				replicas := []string{"slave1", "slave2"}
				if test.bootstrapping || test.noMaster {
					replicas = append(replicas, "slave3")
				}
				mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return(test.ssVersion, nil)
				mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
				mrfc.On("GetRedisesSlavesPods", rf).Once().Return(replicas, nil)

				for _, pod := range test.pods {
					mrfc.On("GetPodRevisionHash", pod.pod.ObjectMeta.Name, rf).Once().Return(pod.pod.ObjectMeta.Labels[appsv1.ControllerRevisionHashLabelKey], nil)
					if pod.pod.ObjectMeta.Labels[appsv1.ControllerRevisionHashLabelKey] != test.ssVersion {
						if !test.bootstrapping {
							var noCandidate error
							if test.noFailoverCandidate {
								noCandidate = errors.New("sentinel 0.0.0.0 holds no replica it could promote")
							}
							mrfc.On("CheckSentinelsCanFailover", rf, mock.Anything).Once().Return(noCandidate)
							if noCandidate != nil {
								break
							}
							if pod.master && !test.noMaster {
								mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{"9.9.9.9"}, nil)
								mrfh.On("HandOverTheMaster", "1.1.1.1", []string{"9.9.9.9"}, rf).Once().Return(nil)
							}
						}
						mrfh.On("DeletePod", pod.pod.ObjectMeta.Name, rf).Once().Return(nil)
						if pod.master == false {
							next = false
							break
						}
					}
				}
				fmt.Printf("%v - %v\n", test.name, next)
				if next && !test.bootstrapping {
					if test.noMaster {
						mrfc.On("GetRedisesMasterPod", rf).Once().Return("", errors.New(""))
					} else {
						mrfc.On("GetRedisesMasterPod", rf).Once().Return("master", nil)
					}
				}
			}

			mk := &mK8SService.Services{}

			handler := rfOperator.NewRedisFailoverHandler(config, mrfs, mrfc, mrfh, mk, metrics.Dummy, log.Dummy)
			_, err := handler.UpdateRedisesPods(rf)

			if test.errExpected {
				assert.Error(err)
			} else {
				assert.NoError(err)
			}

			mrfc.AssertExpectations(t)
			mrfh.AssertExpectations(t)

		})
	}
}

func TestUpdateRedisesPodsWaitingOnFilesystemResize(t *testing.T) {
	tests := []struct {
		name     string
		waiting  map[string]bool
		expected []string
	}{
		{
			name:     "nothing waiting leaves every pod alone",
			waiting:  map[string]bool{},
			expected: []string{},
		},
		{
			name:     "a replica waiting on its filesystem is replaced",
			waiting:  map[string]bool{"slave1": true},
			expected: []string{"slave1"},
		},
		{
			name: "two replicas waiting are replaced one at a time",
			// Both are waiting. Only the first goes this round, so the failover
			// never loses two at once.
			waiting:  map[string]bool{"slave1": true, "slave2": true},
			expected: []string{"slave1"},
		},
		{
			name:     "the master is replaced only once the replicas are current",
			waiting:  map[string]bool{"master": true},
			expected: []string{"master"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert := assert.New(t)

			rf := generateRF(false, false)
			config := generateConfig()

			mrfs := &mRFService.RedisFailoverClient{}
			mrfc := &mRFService.RedisFailoverCheck{}
			mrfh := &mRFService.RedisFailoverHeal{}

			mrfc.On("GetRedisesIPs", rf).Once().Return([]string{"0.0.0.0", "0.0.0.1"}, nil)
			mrfc.On("GetMasterIP", rf).Once().Return("1.1.1.1", nil)
			mrfc.On("CheckRedisSlavesReady", "0.0.0.0", rf).Once().Return(true, nil)
			mrfc.On("CheckRedisSlavesReady", "0.0.0.1", rf).Once().Return(true, nil)

			// Every pod already runs the current pod template. A waiting claim
			// is the only thing that can cause a replacement here.
			mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("1", nil)
			mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(test.waiting, nil)
			mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{"slave1", "slave2"}, nil)
			mrfc.On("GetPodRevisionHash", mock.Anything, rf).Return("1", nil)

			// The Sentinels are current too, so replacing one is reached and
			// finds nothing to do.
			mrfc.On("GetSentinelSetUpdateRevision", rf).Maybe().Return("1", nil)
			mrfc.On("GetSentinelsPods", rf).Maybe().Return([]string{}, nil)

			if len(test.expected) == 0 || test.expected[0] == "master" {
				mrfc.On("GetRedisesMasterPod", rf).Once().Return("master", nil)
			}
			if len(test.expected) > 0 {
				mrfc.On("CheckSentinelsCanFailover", rf, mock.Anything).Once().Return(nil)
			}
			if contains(test.expected, "master") {
				mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{"9.9.9.9"}, nil)
				mrfh.On("HandOverTheMaster", "1.1.1.1", []string{"9.9.9.9"}, rf).Once().Return(nil)
			}
			for _, pod := range test.expected {
				mrfh.On("DeletePod", pod, rf).Once().Return(nil)
			}

			handler := rfOperator.NewRedisFailoverHandler(config, mrfs, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)
			_, err := handler.UpdateRedisesPods(rf)

			assert.NoError(err)
			mrfh.AssertExpectations(t)
			for _, pod := range []string{"slave1", "slave2", "master"} {
				if !contains(test.expected, pod) {
					mrfh.AssertNotCalled(t, "DeletePod", pod, rf)
				}
			}
		})
	}
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

// A failover of one Redis has no replica to promote and never will. Asking the
// sentinels whether they could fail over would hold its only pod on an old pod
// template for good.
func TestTheOnlyRedisIsReplacedWithoutAskingTheSentinels(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF(false, false)
	rf.Spec.Redis.Replicas = 1

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetRedisesIPs", rf).Once().Return([]string{"1.1.1.1"}, nil)
	mrfc.On("GetMasterIP", rf).Once().Return("1.1.1.1", nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
	mrfc.On("GetRedisesMasterPod", rf).Once().Return("master", nil)
	mrfc.On("GetPodRevisionHash", "master", rf).Once().Return("1", nil)

	mrfh := &mRFService.RedisFailoverHeal{}
	mrfh.On("DeletePod", "master", rf).Once().Return(nil)

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	replacedMaster, err := handler.UpdateRedisesPods(rf)
	assert.NoError(err)
	assert.True(replacedMaster)
	mrfh.AssertExpectations(t)
	mrfc.AssertNotCalled(t, "CheckSentinelsCanFailover", rf, mock.Anything)
	mrfh.AssertNotCalled(t, "HandOverTheMaster", "1.1.1.1", mock.Anything, rf)
}

// Once the master pod is gone, the rest of the pass would be reading a failover
// that no longer exists. Pointing the sentinels at the departed master, and
// resetting the ones whose counts no longer add up, throws away the replica list
// that the promotion about to happen depends on.
func TestReplacingTheMasterEndsTheReconcile(t *testing.T) {
	assert := assert.New(t)

	master := "1.1.1.1"
	rf := generateRF(false, false)

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("IsRedisRunning", rf).Once().Return(true)
	mrfc.On("IsSentinelRunning", rf).Once().Return(true)
	mrfc.On("GetNumberMasters", rf).Once().Return(1, nil)
	mrfc.On("GetMasterIP", rf).Return(master, nil)
	mrfc.On("CheckAllSlavesFromMaster", master, rf).Once().Return(nil)
	mrfc.On("CheckNumberRedisConnectedSlaves", master, rf).Once().Return(nil)
	mrfc.On("GetRedisesIPs", rf).Return([]string{master}, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	// Replacing a stale Sentinel runs on every pass, and none is stale here.
	mrfc.On("GetSentinelSetUpdateRevision", rf).Maybe().Return("1", nil)
	mrfc.On("GetSentinelsPods", rf).Maybe().Return([]string{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
	mrfc.On("GetRedisesMasterPod", rf).Once().Return("master", nil)
	mrfc.On("GetPodRevisionHash", "master", rf).Once().Return("1", nil)
	mrfc.On("CheckSentinelsCanFailover", rf, mock.Anything).Once().Return(nil)

	mrfh := &mRFService.RedisFailoverHeal{}
	mrfh.On("SetRedisCustomConfig", master, rf).Once().Return(nil)
	mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{"9.9.9.9"}, nil)
	mrfh.On("HandOverTheMaster", master, []string{"9.9.9.9"}, rf).Once().Return(nil)
	mrfh.On("DeletePod", "master", rf).Once().Return(nil)

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	assert.NoError(handler.CheckAndHeal(rf))

	mrfh.AssertExpectations(t)
	mrfc.AssertNotCalled(t, "CheckSentinelNumberInMemory", mock.Anything, rf)
	mrfh.AssertNotCalled(t, "SetSentinelCustomConfig", mock.Anything, rf)
}

// A Sentinel that switched to the promoted replica no longer monitors the old
// master, so the monitor repair would point it back and leave two instances
// holding the role for a person to sort out.
func TestAPromotionUnderWayEndsTheReconcileBeforeTheSentinelsAreRepointed(t *testing.T) {
	assert := assert.New(t)

	master := "1.1.1.1"
	rf := generateRF(false, false)

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("IsRedisRunning", rf).Once().Return(true)
	mrfc.On("IsSentinelRunning", rf).Once().Return(true)
	mrfc.On("GetNumberMasters", rf).Once().Return(1, nil)
	mrfc.On("GetMasterIP", rf).Return(master, nil)
	mrfc.On("CheckAllSlavesFromMaster", master, rf).Once().Return(nil)
	mrfc.On("CheckNumberRedisConnectedSlaves", master, rf).Once().Return(nil)
	mrfc.On("GetRedisesIPs", rf).Return([]string{master}, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetSentinelSetUpdateRevision", rf).Maybe().Return("1", nil)
	mrfc.On("GetSentinelsPods", rf).Maybe().Return([]string{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
	mrfc.On("GetRedisesMasterPod", rf).Once().Return("master", nil)
	mrfc.On("GetPodRevisionHash", "master", rf).Once().Return("1", nil)
	mrfc.On("CheckSentinelsCanFailover", rf, mock.Anything).Once().Return(nil)

	mrfh := &mRFService.RedisFailoverHeal{}
	mrfh.On("SetRedisCustomConfig", master, rf).Once().Return(nil)
	mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{"9.9.9.9"}, nil)
	mrfh.On("HandOverTheMaster", master, []string{"9.9.9.9"}, rf).Once().Return(fmt.Errorf("%w: %s still holds the master role", rfservice.ErrPromotionUnderWay, master))

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	assert.ErrorIs(handler.CheckAndHeal(rf), rfservice.ErrPromotionUnderWay)

	mrfh.AssertExpectations(t)
	mrfc.AssertNotCalled(t, "CheckSentinelMonitor", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	mrfh.AssertNotCalled(t, "NewSentinelMonitor", mock.Anything, mock.Anything, rf)
	mrfh.AssertNotCalled(t, "ResumeMasterWrites", master, rf)
	mrfh.AssertNotCalled(t, "DeletePod", "master", rf)
}

// Pointing a Sentinel at a master removes what it holds for mymaster first, and
// the settings come back only from checkAndHealSentinels. A Sentinel that
// refuses its master must not cost the others that call.
// sentinelReply is an answer from a Sentinel, as against a failure to reach
// one. go-redis keeps its own type for these internal to that module, and the
// RedisError method is the whole of what the operator reads.
type sentinelReply string

func (e sentinelReply) Error() string { return string(e) }

func (sentinelReply) RedisError() {}

// A Sentinel in phase Running may still be unreachable, since GetSentinelsIPs
// reads the pod's phase and not whether anything answers on its port. Such a
// Sentinel refuses nothing: the remove that precedes the monitor never landed
// either, so it keeps whatever master it had, and it says nothing about whether
// the next Sentinel would take the address. The Sentinels behind it are listed
// in a fixed order, so stopping at this one would leave the same Sentinels
// unrepointed on every pass for as long as the pod stayed up and silent.
func TestCheckAndHealRepointsTheSentinelsBehindOneItCannotReach(t *testing.T) {
	assert := assert.New(t)

	unreachable := "1.1.1.1"
	behind := "2.2.2.2"
	alsoBehind := "3.3.3.3"
	master := "0.0.0.0"

	dialFailed := errors.New("dial tcp 1.1.1.1:26379: i/o timeout")

	rf := generateRF(false, false)
	mrfc := &mRFService.RedisFailoverCheck{}
	mrfh := &mRFService.RedisFailoverHeal{}

	mrfc.On("IsRedisRunning", rf).Once().Return(true)
	mrfc.On("IsSentinelRunning", rf).Once().Return(true)
	mrfc.On("GetNumberMasters", rf).Once().Return(1, nil)
	mrfc.On("GetMasterIP", rf).Twice().Return(master, nil)
	mrfc.On("CheckAllSlavesFromMaster", master, rf).Once().Return(nil)
	mrfc.On("CheckNumberRedisConnectedSlaves", master, rf).Once().Return(nil)
	mrfc.On("GetRedisesIPs", rf).Twice().Return([]string{master}, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("1", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
	mrfc.On("GetRedisesMasterPod", rf).Once().Return(master, nil)
	mrfc.On("GetPodRevisionHash", master, rf).Once().Return("1", nil)
	mrfh.On("SetRedisCustomConfig", master, rf).Once().Return(nil)

	mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{unreachable, behind, alsoBehind}, nil)

	mrfc.On("CheckSentinelMonitor", unreachable, "26379", master, "0").Once().Return(dialFailed)
	mrfh.On("NewSentinelMonitor", unreachable, master, rf).Once().Return(dialFailed)
	for _, sip := range []string{behind, alsoBehind} {
		mrfc.On("CheckSentinelMonitor", sip, "26379", master, "0").Once().Return(errors.New("monitoring 9.9.9.9"))
		mrfh.On("NewSentinelMonitor", sip, master, rf).Once().Return(nil)
	}

	for _, sip := range []string{unreachable, behind, alsoBehind} {
		mrfc.On("CheckSentinelNumberInMemory", sip, rf).Once().Return(nil)
		mrfc.On("CheckSentinelSlavesNumberInMemory", sip, rf).Once().Return(nil)
		mrfh.On("SetSentinelCustomConfig", sip, rf).Once().Return(nil)
	}

	// Replacing a stale Sentinel is reached on this pass too, and an unreachable
	// Sentinel is not what it looks at.
	mrfc.On("GetSentinelSetUpdateRevision", rf).Maybe().Return("1", nil)
	mrfc.On("GetSentinelsPods", rf).Maybe().Return([]string{}, nil)

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	err := handler.CheckAndHeal(rf)
	assert.ErrorContains(err, "i/o timeout")

	mrfc.AssertExpectations(t)
	mrfh.AssertExpectations(t)
}

func TestCheckAndHealAppliesSentinelSettingsWhenOneSentinelRefusesTheMaster(t *testing.T) {
	assert := assert.New(t)

	refused := sentinelReply("ERR Invalid IP address or hostname specified")

	master := "0.0.0.0"
	refusing := "1.1.1.1"
	accepting := "2.2.2.2"

	config := generateConfig()
	rf := generateRF(false, false)
	mrfs := &mRFService.RedisFailoverClient{}
	mrfc := &mRFService.RedisFailoverCheck{}
	mrfh := &mRFService.RedisFailoverHeal{}
	mk := &mK8SService.Services{}

	mrfc.On("IsRedisRunning", rf).Once().Return(true)
	mrfc.On("IsSentinelRunning", rf).Once().Return(true)
	mrfc.On("GetNumberMasters", rf).Once().Return(1, nil)
	mrfc.On("GetMasterIP", rf).Twice().Return(master, nil)
	mrfc.On("CheckAllSlavesFromMaster", master, rf).Once().Return(nil)
	mrfc.On("CheckNumberRedisConnectedSlaves", master, rf).Once().Return(nil)
	mrfc.On("GetRedisesIPs", rf).Twice().Return([]string{master}, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("1", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
	mrfc.On("GetRedisesMasterPod", rf).Once().Return(master, nil)
	mrfc.On("GetPodRevisionHash", master, rf).Once().Return("1", nil)
	mrfh.On("SetRedisCustomConfig", master, rf).Once().Return(nil)

	mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{refusing, accepting}, nil)

	mrfc.On("CheckSentinelMonitor", refusing, "26379", master, "0").Once().Return(errors.New("monitoring 9.9.9.9"))
	mrfh.On("NewSentinelMonitor", refusing, master, rf).Once().Return(refused)
	// Not reached: repointing stops at the first Sentinel that rejects the master.
	mrfc.On("CheckSentinelMonitor", accepting, "26379", master, "0").Maybe().Return(nil)

	mrfc.On("CheckSentinelNumberInMemory", refusing, rf).Once().Return(nil)
	mrfc.On("CheckSentinelNumberInMemory", accepting, rf).Once().Return(nil)
	mrfc.On("CheckSentinelSlavesNumberInMemory", refusing, rf).Once().Return(nil)
	mrfc.On("CheckSentinelSlavesNumberInMemory", accepting, rf).Once().Return(nil)
	mrfh.On("SetSentinelCustomConfig", refusing, rf).Once().Return(nil)
	mrfh.On("SetSentinelCustomConfig", accepting, rf).Once().Return(nil)

	// Replacing a stale Sentinel is reached on this pass too, and a refused
	// master is not what it looks at.
	mrfc.On("GetSentinelSetUpdateRevision", rf).Maybe().Return("1", nil)
	mrfc.On("GetSentinelsPods", rf).Maybe().Return([]string{}, nil)

	handler := rfOperator.NewRedisFailoverHandler(config, mrfs, mrfc, mrfh, mk, metrics.Dummy, log.Dummy)

	err := handler.CheckAndHeal(rf)
	assert.ErrorContains(err, "Invalid IP address or hostname specified")

	mrfc.AssertExpectations(t)
	mrfh.AssertExpectations(t)
}

// The gate can only report what a Sentinel could promote once a pod is gone if
// the caller says which pod that is. Asked without one, it counts the departing
// replica among the candidates, so a failover whose only promotable replica is
// the one being replaced clears its own gate and the delete takes the candidate.
func TestTheGateIsToldWhichPodIsBeingReplaced(t *testing.T) {
	t.Run("the replica being replaced", func(t *testing.T) {
		assert := assert.New(t)

		master := "1.1.1.1"
		replica := "2.2.2.2"
		rf := generateRF(false, false)

		mrfc := &mRFService.RedisFailoverCheck{}
		mrfc.On("GetRedisesIPs", rf).Once().Return([]string{master, replica, "3.3.3.3"}, nil)
		mrfc.On("GetMasterIP", rf).Once().Return(master, nil)
		mrfc.On("CheckRedisSlavesReady", replica, rf).Once().Return(true, nil)
		mrfc.On("CheckRedisSlavesReady", "3.3.3.3", rf).Once().Return(true, nil)
		mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
		mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
		mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{"rfr-test-1"}, nil)
		mrfc.On("GetPodRevisionHash", "rfr-test-1", rf).Once().Return("1", nil)

		podNamedToTheGate := ""
		mrfc.On("CheckSentinelsCanFailover", rf, mock.Anything).Once().Run(func(args mock.Arguments) {
			podNamedToTheGate = args.Get(1).(string)
		}).Return(nil)

		mrfh := &mRFService.RedisFailoverHeal{}
		mrfh.On("DeletePod", "rfr-test-1", rf).Once().Return(nil)

		handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

		replacedMaster, err := handler.UpdateRedisesPods(rf)
		assert.NoError(err)
		assert.False(replacedMaster)
		assert.Equal("rfr-test-1", podNamedToTheGate)
		mrfc.AssertExpectations(t)
		mrfh.AssertExpectations(t)
	})

	// One master and one replica has nothing to spare. Excluding the replica
	// always leaves zero promotable, so a gate that excluded it would refuse
	// every pass and the pod would never be replaced at all.
	t.Run("nothing is excluded when there is no replica to spare", func(t *testing.T) {
		assert := assert.New(t)

		master := "1.1.1.1"
		replica := "2.2.2.2"
		rf := generateRF(false, false)
		rf.Spec.Redis.Replicas = 2

		mrfc := &mRFService.RedisFailoverCheck{}
		mrfc.On("GetRedisesIPs", rf).Once().Return([]string{master, replica}, nil)
		mrfc.On("GetMasterIP", rf).Once().Return(master, nil)
		mrfc.On("CheckRedisSlavesReady", replica, rf).Once().Return(true, nil)
		mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
		mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
		mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{"rfr-test-1"}, nil)
		mrfc.On("GetPodRevisionHash", "rfr-test-1", rf).Once().Return("1", nil)

		podNamedToTheGate := "unset"
		mrfc.On("CheckSentinelsCanFailover", rf, mock.Anything).Once().Run(func(args mock.Arguments) {
			podNamedToTheGate = args.Get(1).(string)
		}).Return(nil)

		mrfh := &mRFService.RedisFailoverHeal{}
		mrfh.On("DeletePod", "rfr-test-1", rf).Once().Return(nil)

		handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

		replacedMaster, err := handler.UpdateRedisesPods(rf)
		assert.NoError(err)
		assert.False(replacedMaster)
		assert.Equal("", podNamedToTheGate)
		mrfc.AssertExpectations(t)
		mrfh.AssertExpectations(t)
	})

	t.Run("the master being replaced", func(t *testing.T) {
		assert := assert.New(t)

		master := "1.1.1.1"
		rf := generateRF(false, false)

		mrfc := &mRFService.RedisFailoverCheck{}
		mrfc.On("GetRedisesIPs", rf).Once().Return([]string{master}, nil)
		mrfc.On("GetMasterIP", rf).Once().Return(master, nil)
		mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
		mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
		mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
		mrfc.On("GetRedisesMasterPod", rf).Once().Return("rfr-test-0", nil)
		mrfc.On("GetPodRevisionHash", "rfr-test-0", rf).Once().Return("1", nil)

		podNamedToTheGate := ""
		mrfc.On("CheckSentinelsCanFailover", rf, mock.Anything).Once().Run(func(args mock.Arguments) {
			podNamedToTheGate = args.Get(1).(string)
		}).Return(nil)

		mrfh := &mRFService.RedisFailoverHeal{}
		mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{"9.9.9.9"}, nil)
		mrfh.On("HandOverTheMaster", master, []string{"9.9.9.9"}, rf).Once().Return(nil)
		mrfh.On("DeletePod", "rfr-test-0", rf).Once().Return(nil)

		handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

		replacedMaster, err := handler.UpdateRedisesPods(rf)
		assert.NoError(err)
		assert.True(replacedMaster)
		assert.Equal("", podNamedToTheGate)
		mrfc.AssertExpectations(t)
		mrfh.AssertExpectations(t)
	})
}

// The pod a Sentinel will not promote is the pod most in need of replacing, and
// excluding any other pod leaves that one as the whole count. So the gate
// refuses the healthy stale pods and permits only the unpromotable one, which it
// reaches only if a refusal does not end the pass.
func TestARefusedPodDoesNotBlockTheStalePodsBehindIt(t *testing.T) {
	assert := assert.New(t)

	master := "1.1.1.1"
	healthy := "2.2.2.2"
	unpromotable := "3.3.3.3"
	rf := generateRF(false, false)
	rf.Spec.Redis.Replicas = 3

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetRedisesIPs", rf).Once().Return([]string{master, healthy, unpromotable}, nil)
	mrfc.On("GetMasterIP", rf).Once().Return(master, nil)
	mrfc.On("CheckRedisSlavesReady", healthy, rf).Once().Return(true, nil)
	mrfc.On("CheckRedisSlavesReady", unpromotable, rf).Once().Return(true, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	// Sorted by name, as the Kubernetes API returns them, so the healthy pod is
	// reached first and its refusal would otherwise end the pass.
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{"rfr-test-1", "rfr-test-2"}, nil)
	mrfc.On("GetPodRevisionHash", "rfr-test-1", rf).Once().Return("1", nil)
	mrfc.On("GetPodRevisionHash", "rfr-test-2", rf).Once().Return("1", nil)

	noCandidate := errors.New("sentinel 9.9.9.9 holds no replica it could promote once rfr-test-1 is gone")
	mrfc.On("CheckSentinelsCanFailover", rf, "rfr-test-1").Once().Return(noCandidate)
	mrfc.On("CheckSentinelsCanFailover", rf, "rfr-test-2").Once().Return(nil)

	mrfh := &mRFService.RedisFailoverHeal{}
	mrfh.On("DeletePod", "rfr-test-2", rf).Once().Return(nil)

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	replacedMaster, err := handler.UpdateRedisesPods(rf)
	assert.NoError(err)
	assert.False(replacedMaster)
	mrfc.AssertExpectations(t)
	mrfh.AssertExpectations(t)
	mrfh.AssertNotCalled(t, "DeletePod", "rfr-test-1", rf)
}

func TestARefusedReplicaDoesNotHoldBackTheMaster(t *testing.T) {
	assert := assert.New(t)

	master := "1.1.1.1"
	onlyCandidate := "2.2.2.2"
	unpromotable := "3.3.3.3"
	rf := generateRF(false, false)
	rf.Spec.Redis.Replicas = 3

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetRedisesIPs", rf).Once().Return([]string{master, onlyCandidate, unpromotable}, nil)
	mrfc.On("GetMasterIP", rf).Once().Return(master, nil)
	mrfc.On("CheckRedisSlavesReady", onlyCandidate, rf).Once().Return(true, nil)
	mrfc.On("CheckRedisSlavesReady", unpromotable, rf).Once().Return(true, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{"rfr-test-1", "rfr-test-2"}, nil)
	mrfc.On("GetPodRevisionHash", "rfr-test-1", rf).Once().Return("1", nil)
	mrfc.On("GetPodRevisionHash", "rfr-test-2", rf).Once().Return("2", nil)
	mrfc.On("GetRedisesMasterPod", rf).Once().Return("rfr-test-0", nil)
	mrfc.On("GetPodRevisionHash", "rfr-test-0", rf).Once().Return("1", nil)

	noCandidate := errors.New("sentinel 9.9.9.9 holds no replica it could promote once rfr-test-1 is gone")
	mrfc.On("CheckSentinelsCanFailover", rf, "rfr-test-1").Once().Return(noCandidate)
	mrfc.On("CheckSentinelsCanFailover", rf, "").Once().Return(nil)

	mrfh := &mRFService.RedisFailoverHeal{}
	mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{"9.9.9.9"}, nil)
	mrfh.On("HandOverTheMaster", master, []string{"9.9.9.9"}, rf).Once().Return(nil)
	mrfh.On("DeletePod", "rfr-test-0", rf).Once().Return(nil)

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	replacedMaster, err := handler.UpdateRedisesPods(rf)
	assert.NoError(err)
	assert.True(replacedMaster)
	mrfc.AssertExpectations(t)
	mrfh.AssertExpectations(t)
	mrfh.AssertNotCalled(t, "DeletePod", "rfr-test-1", rf)
}

// A failover following an external master loses its timings to SENTINEL REMOVE
// exactly as any other does, so one Sentinel refusing that master must not cost
// the others their settings here either.
func TestCheckAndHealBootstrapModeAppliesSentinelSettingsWhenOneSentinelRefusesTheMaster(t *testing.T) {
	assert := assert.New(t)

	refused := sentinelReply("ERR Invalid IP address or hostname specified")
	refusing := "1.1.1.1"
	accepting := "2.2.2.2"

	rf := generateRF(false, true)
	rf.Spec.BootstrapNode.AllowSentinels = true

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfh := &mRFService.RedisFailoverHeal{}

	mrfc.On("IsRedisRunning", rf).Once().Return(true)
	mrfc.On("GetNumberMasters", rf).Once().Return(0, nil)
	mrfc.On("GetRedisesIPs", rf).Twice().Return([]string{"0.0.0.1"}, nil)
	mrfc.On("CheckRedisSlavesReady", "0.0.0.1", rf).Once().Return(true, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("1", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
	mrfh.On("SetRedisCustomConfig", "0.0.0.1", rf).Once().Return(nil)
	mrfh.On("SetExternalMasterOnAll", "127.0.0.1", "6379", rf).Once().Return(nil)

	mrfc.On("IsSentinelRunning", rf).Once().Return(true)
	mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{refusing, accepting}, nil)
	mrfc.On("CheckSentinelMonitor", refusing, "26379", "127.0.0.1", "6379").Once().Return(errors.New("monitoring 9.9.9.9"))
	mrfh.On("NewSentinelMonitorWithPort", refusing, "127.0.0.1", "6379", rf).Once().Return(refused)
	mrfc.On("CheckSentinelMonitor", accepting, "26379", "127.0.0.1", "6379").Maybe().Return(nil)

	mrfc.On("CheckSentinelNumberInMemory", refusing, rf).Once().Return(nil)
	mrfc.On("CheckSentinelNumberInMemory", accepting, rf).Once().Return(nil)
	mrfc.On("CheckSentinelSlavesNumberInMemory", refusing, rf).Once().Return(nil)
	mrfc.On("CheckSentinelSlavesNumberInMemory", accepting, rf).Once().Return(nil)
	mrfh.On("SetSentinelCustomConfig", refusing, rf).Once().Return(nil)
	mrfh.On("SetSentinelCustomConfig", accepting, rf).Once().Return(nil)

	// Replacing a stale Sentinel is reached on this pass too, and a refused
	// master is not what it looks at.
	mrfc.On("GetSentinelSetUpdateRevision", rf).Maybe().Return("1", nil)
	mrfc.On("GetSentinelsPods", rf).Maybe().Return([]string{}, nil)

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	err := handler.CheckAndHeal(rf)
	assert.ErrorContains(err, "Invalid IP address or hostname specified")

	mrfc.AssertExpectations(t)
	mrfh.AssertExpectations(t)
}

// The bootstrap path dials the same Sentinels and loses the same settings, so an
// unreachable one must not hold back the rest there either.
func TestCheckAndHealBootstrapModeRepointsTheSentinelsBehindOneItCannotReach(t *testing.T) {
	assert := assert.New(t)

	unreachable := "1.1.1.1"
	behind := "2.2.2.2"

	dialFailed := errors.New("dial tcp 1.1.1.1:26379: i/o timeout")

	rf := generateRF(false, true)
	rf.Spec.BootstrapNode.AllowSentinels = true

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfh := &mRFService.RedisFailoverHeal{}

	mrfc.On("IsRedisRunning", rf).Once().Return(true)
	mrfc.On("GetNumberMasters", rf).Once().Return(0, nil)
	mrfc.On("GetRedisesIPs", rf).Twice().Return([]string{"0.0.0.1"}, nil)
	mrfc.On("CheckRedisSlavesReady", "0.0.0.1", rf).Once().Return(true, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("1", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
	mrfh.On("SetRedisCustomConfig", "0.0.0.1", rf).Once().Return(nil)
	mrfh.On("SetExternalMasterOnAll", "127.0.0.1", "6379", rf).Once().Return(nil)

	mrfc.On("IsSentinelRunning", rf).Once().Return(true)
	mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{unreachable, behind}, nil)

	mrfc.On("CheckSentinelMonitor", unreachable, "26379", "127.0.0.1", "6379").Once().Return(dialFailed)
	mrfh.On("NewSentinelMonitorWithPort", unreachable, "127.0.0.1", "6379", rf).Once().Return(dialFailed)
	mrfc.On("CheckSentinelMonitor", behind, "26379", "127.0.0.1", "6379").Once().Return(errors.New("monitoring 9.9.9.9"))
	mrfh.On("NewSentinelMonitorWithPort", behind, "127.0.0.1", "6379", rf).Once().Return(nil)

	for _, sip := range []string{unreachable, behind} {
		mrfc.On("CheckSentinelNumberInMemory", sip, rf).Once().Return(nil)
		mrfc.On("CheckSentinelSlavesNumberInMemory", sip, rf).Once().Return(nil)
		mrfh.On("SetSentinelCustomConfig", sip, rf).Once().Return(nil)
	}

	mrfc.On("GetSentinelSetUpdateRevision", rf).Maybe().Return("1", nil)
	mrfc.On("GetSentinelsPods", rf).Maybe().Return([]string{}, nil)

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	err := handler.CheckAndHeal(rf)
	assert.ErrorContains(err, "i/o timeout")

	mrfc.AssertExpectations(t)
	mrfh.AssertExpectations(t)
}

func TestTheMasterIsHandedOverBeforeItsPodGoes(t *testing.T) {
	assert := assert.New(t)

	master := "1.1.1.1"
	rf := generateRF(false, false)

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetRedisesIPs", rf).Once().Return([]string{master, "2.2.2.2"}, nil)
	mrfc.On("GetMasterIP", rf).Once().Return(master, nil)
	mrfc.On("CheckRedisSlavesReady", "2.2.2.2", rf).Once().Return(true, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
	mrfc.On("GetRedisesMasterPod", rf).Once().Return("rfr-test-0", nil)
	mrfc.On("GetPodRevisionHash", "rfr-test-0", rf).Once().Return("1", nil)
	mrfc.On("CheckSentinelsCanFailover", rf, "").Once().Return(nil)

	order := []string{}
	mrfh := &mRFService.RedisFailoverHeal{}
	mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{"9.9.9.9"}, nil)
	mrfh.On("HandOverTheMaster", master, []string{"9.9.9.9"}, rf).Once().Run(func(mock.Arguments) {
		order = append(order, "hand over")
	}).Return(nil)
	mrfh.On("DeletePod", "rfr-test-0", rf).Once().Run(func(mock.Arguments) {
		order = append(order, "delete")
	}).Return(nil)

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	replacedMaster, err := handler.UpdateRedisesPods(rf)
	assert.NoError(err)
	assert.True(replacedMaster)
	assert.Equal([]string{"hand over", "delete"}, order)
	mrfh.AssertExpectations(t)
	mrfh.AssertNotCalled(t, "ResumeMasterWrites", master, rf)
}

// The handover has already left the master a replica, so the pod it could not
// delete answers no writes. Lifting the pause costs nothing and leaves the
// failover as the next pass expects to find it.
func TestAMasterWhosePodSurvivesTakesWritesAgain(t *testing.T) {
	assert := assert.New(t)

	master := "1.1.1.1"
	rf := generateRF(false, false)

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetRedisesIPs", rf).Once().Return([]string{master, "2.2.2.2"}, nil)
	mrfc.On("GetMasterIP", rf).Once().Return(master, nil)
	mrfc.On("CheckRedisSlavesReady", "2.2.2.2", rf).Once().Return(true, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
	mrfc.On("GetRedisesMasterPod", rf).Once().Return("rfr-test-0", nil)
	mrfc.On("GetPodRevisionHash", "rfr-test-0", rf).Once().Return("1", nil)
	mrfc.On("CheckSentinelsCanFailover", rf, "").Once().Return(nil)

	mrfh := &mRFService.RedisFailoverHeal{}
	mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{"9.9.9.9"}, nil)
	mrfh.On("HandOverTheMaster", master, []string{"9.9.9.9"}, rf).Once().Return(nil)
	mrfh.On("DeletePod", "rfr-test-0", rf).Once().Return(errors.New("pods \"rfr-test-0\" not found"))
	mrfh.On("ResumeMasterWrites", master, rf).Once().Return(nil)

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	replacedMaster, err := handler.UpdateRedisesPods(rf)
	assert.Error(err)
	assert.False(replacedMaster)
	mrfh.AssertExpectations(t)
}

func TestAMasterThatCannotBeHandedOverKeepsServing(t *testing.T) {
	assert := assert.New(t)

	master := "1.1.1.1"
	rf := generateRF(false, false)

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetRedisesIPs", rf).Once().Return([]string{master, "2.2.2.2"}, nil)
	mrfc.On("GetMasterIP", rf).Once().Return(master, nil)
	mrfc.On("CheckRedisSlavesReady", "2.2.2.2", rf).Once().Return(true, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
	mrfc.On("GetRedisesMasterPod", rf).Once().Return("rfr-test-0", nil)
	mrfc.On("GetPodRevisionHash", "rfr-test-0", rf).Once().Return("1", nil)
	mrfc.On("CheckSentinelsCanFailover", rf, "").Once().Return(nil)

	mrfh := &mRFService.RedisFailoverHeal{}
	mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{"9.9.9.9"}, nil)
	mrfh.On("HandOverTheMaster", master, []string{"9.9.9.9"}, rf).Once().Return(errors.New("1 of 2 replicas hold every write the master took"))
	mrfh.On("ResumeMasterWrites", master, rf).Once().Return(nil)

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	replacedMaster, err := handler.UpdateRedisesPods(rf)
	assert.NoError(err)
	assert.False(replacedMaster)
	mrfh.AssertExpectations(t)
	mrfh.AssertNotCalled(t, "DeletePod", "rfr-test-0", rf)
}

func TestAMasterStaysPausedWhileSentinelPromotesAReplica(t *testing.T) {
	assert := assert.New(t)

	master := "1.1.1.1"
	rf := generateRF(false, false)

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetRedisesIPs", rf).Once().Return([]string{master, "2.2.2.2"}, nil)
	mrfc.On("GetMasterIP", rf).Once().Return(master, nil)
	mrfc.On("CheckRedisSlavesReady", "2.2.2.2", rf).Once().Return(true, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
	mrfc.On("GetRedisesMasterPod", rf).Once().Return("rfr-test-0", nil)
	mrfc.On("GetPodRevisionHash", "rfr-test-0", rf).Once().Return("1", nil)
	mrfc.On("CheckSentinelsCanFailover", rf, "").Once().Return(nil)

	mrfh := &mRFService.RedisFailoverHeal{}
	mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{"9.9.9.9"}, nil)
	mrfh.On("HandOverTheMaster", master, []string{"9.9.9.9"}, rf).Once().Return(fmt.Errorf("%w: %s still holds the master role", rfservice.ErrPromotionUnderWay, master))

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	replacedMaster, err := handler.UpdateRedisesPods(rf)
	assert.ErrorIs(err, rfservice.ErrPromotionUnderWay)
	assert.False(replacedMaster)
	mrfh.AssertExpectations(t)
	mrfh.AssertNotCalled(t, "ResumeMasterWrites", master, rf)
	mrfh.AssertNotCalled(t, "DeletePod", "rfr-test-0", rf)
}

func TestAMasterTheOperatorCannotNameIsNotReplaced(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF(false, false)

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetRedisesIPs", rf).Once().Return([]string{"1.1.1.1", "2.2.2.2"}, nil)
	mrfc.On("GetMasterIP", rf).Once().Return("", errors.New("number of redis masters is 2"))
	mrfc.On("CheckRedisSlavesReady", "1.1.1.1", rf).Once().Return(true, nil)
	mrfc.On("CheckRedisSlavesReady", "2.2.2.2", rf).Once().Return(true, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
	mrfc.On("GetRedisesMasterPod", rf).Once().Return("rfr-test-0", nil)
	mrfc.On("GetPodRevisionHash", "rfr-test-0", rf).Once().Return("1", nil)
	mrfc.On("CheckSentinelsCanFailover", rf, "").Once().Return(nil)

	mrfh := &mRFService.RedisFailoverHeal{}

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	replacedMaster, err := handler.UpdateRedisesPods(rf)
	assert.NoError(err)
	assert.False(replacedMaster)
	mrfh.AssertNotCalled(t, "HandOverTheMaster", mock.Anything, mock.Anything, rf)
	mrfh.AssertNotCalled(t, "DeletePod", "rfr-test-0", rf)
}

// A RedisFailover replicating from bootstrapNode.host takes no writes of its
// own, so it has nothing to hand over. Keeping the whole master branch behind
// Bootstrapping is what holds the handover away from one.
func TestABootstrappingFailoverHandsNothingOver(t *testing.T) {
	assert := assert.New(t)

	rf := generateRF(false, true)

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetRedisesIPs", rf).Once().Return([]string{"1.1.1.1", "2.2.2.2"}, nil)
	mrfc.On("CheckRedisSlavesReady", "1.1.1.1", rf).Once().Return(true, nil)
	mrfc.On("CheckRedisSlavesReady", "2.2.2.2", rf).Once().Return(true, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)

	mrfh := &mRFService.RedisFailoverHeal{}

	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, metrics.Dummy, log.Dummy)

	replacedMaster, err := handler.UpdateRedisesPods(rf)
	assert.NoError(err)
	assert.False(replacedMaster)
	mrfc.AssertExpectations(t)
	mrfc.AssertNotCalled(t, "GetMasterIP", rf)
	mrfc.AssertNotCalled(t, "GetRedisesMasterPod", rf)
	mrfh.AssertNotCalled(t, "HandOverTheMaster", mock.Anything, mock.Anything, rf)
}

// heldBackCounts reads the two series the MASTER_HELD_BACK indicator writes,
// so a pass that counts against both of them is visible.
func heldBackCounts(t *testing.T, registry *prometheus.Registry) (healthy, unhealthy float64) {
	t.Helper()

	families, err := registry.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != "redis_operator_controller_redis_checks_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			indicator, status := "", ""
			for _, label := range metric.GetLabel() {
				switch label.GetName() {
				case "indicator":
					indicator = label.GetValue()
				case "status":
					status = label.GetValue()
				}
			}
			if indicator != metrics.MASTER_HELD_BACK {
				continue
			}
			switch status {
			case metrics.STATUS_HEALTHY:
				healthy += metric.GetCounter().GetValue()
			case metrics.STATUS_UNHEALTHY:
				unhealthy += metric.GetCounter().GetValue()
			}
		}
	}
	return healthy, unhealthy
}

// The indicator answers one question, so each pass counts against one of its
// two statuses. A pass counted both ways leaves a ratio of the two reading
// half held back however long the roll stays stuck.
func TestAHeldBackMasterIsCountedOnlyAsUnhealthy(t *testing.T) {
	assert := assert.New(t)

	master := "1.1.1.1"
	rf := generateRF(false, false)

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetRedisesIPs", rf).Once().Return([]string{master, "2.2.2.2"}, nil)
	mrfc.On("GetMasterIP", rf).Once().Return(master, nil)
	mrfc.On("CheckRedisSlavesReady", "2.2.2.2", rf).Once().Return(true, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
	mrfc.On("GetRedisesMasterPod", rf).Once().Return("rfr-test-0", nil)
	mrfc.On("GetPodRevisionHash", "rfr-test-0", rf).Once().Return("1", nil)
	mrfc.On("CheckSentinelsCanFailover", rf, "").Once().Return(nil)
	mrfc.On("GetSentinelsIPs", rf).Once().Return([]string{"9.9.9.9"}, nil)

	mrfh := &mRFService.RedisFailoverHeal{}
	mrfh.On("HandOverTheMaster", master, []string{"9.9.9.9"}, rf).Once().Return(errors.New("2.2.2.2 (4096 bytes behind)"))
	mrfh.On("ResumeMasterWrites", master, rf).Once().Return(nil)

	registry := prometheus.NewRegistry()
	recorder := metrics.NewRecorder("redis_operator", registry)
	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, recorder, log.Dummy)

	_, err := handler.UpdateRedisesPods(rf)
	assert.NoError(err)

	healthy, unhealthy := heldBackCounts(t, registry)
	assert.Equal(float64(1), unhealthy, "a held-back master should count as unhealthy")
	assert.Equal(float64(0), healthy, "a held-back master should not also count as healthy")
}

// A master already running the pod template the rest of the RedisFailover
// runs was not held back, which is what gives the unhealthy count something
// to be read against.
func TestAMasterThatNeedsNoReplacementIsCountedHealthy(t *testing.T) {
	assert := assert.New(t)

	master := "1.1.1.1"
	rf := generateRF(false, false)

	mrfc := &mRFService.RedisFailoverCheck{}
	mrfc.On("GetRedisesIPs", rf).Once().Return([]string{master, "2.2.2.2"}, nil)
	mrfc.On("GetMasterIP", rf).Once().Return(master, nil)
	mrfc.On("CheckRedisSlavesReady", "2.2.2.2", rf).Once().Return(true, nil)
	mrfc.On("GetStatefulSetUpdateRevision", rf).Once().Return("2", nil)
	mrfc.On("GetRedisesPodsWaitingOnFilesystemResize", rf).Once().Return(map[string]bool{}, nil)
	mrfc.On("GetRedisesSlavesPods", rf).Once().Return([]string{}, nil)
	mrfc.On("GetRedisesMasterPod", rf).Once().Return("rfr-test-0", nil)
	mrfc.On("GetPodRevisionHash", "rfr-test-0", rf).Once().Return("2", nil)

	mrfh := &mRFService.RedisFailoverHeal{}

	registry := prometheus.NewRegistry()
	recorder := metrics.NewRecorder("redis_operator", registry)
	handler := rfOperator.NewRedisFailoverHandler(generateConfig(), &mRFService.RedisFailoverClient{}, mrfc, mrfh, &mK8SService.Services{}, recorder, log.Dummy)

	replacedMaster, err := handler.UpdateRedisesPods(rf)
	assert.NoError(err)
	assert.False(replacedMaster)

	healthy, unhealthy := heldBackCounts(t, registry)
	assert.Equal(float64(1), healthy, "a master needing no replacement should count as healthy")
	assert.Equal(float64(0), unhealthy)
	mrfh.AssertNotCalled(t, "HandOverTheMaster", master, mock.Anything, rf)
}
