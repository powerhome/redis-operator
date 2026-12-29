package redisfailover

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"time"

	"github.com/spotahome/kooper/v2/controller"
	"github.com/spotahome/kooper/v2/controller/leaderelection"
	kooperlog "github.com/spotahome/kooper/v2/log"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	clientleaderelection "k8s.io/client-go/tools/leaderelection"

	redisfailoverv1 "github.com/spotahome/redis-operator/api/redisfailover/v1"
	"github.com/spotahome/redis-operator/log"
	"github.com/spotahome/redis-operator/metrics"
	rfservice "github.com/spotahome/redis-operator/operator/redisfailover/service"
	"github.com/spotahome/redis-operator/service/k8s"
	"github.com/spotahome/redis-operator/service/redis"
)

const (
	resync       = 30 * time.Second
	operatorName = "redis-operator"
	lockKey      = "redis-failover-lease"
)

// New will create an operator that is responsible of managing all the required stuff
// to create redis failovers.
func New(cfg Config, k8sService k8s.Services, k8sClient kubernetes.Interface, lockNamespace string, redisClient redis.Client, kooperMetricsRecorder metrics.Recorder, logger log.Logger) (controller.Controller, error) {
	// Create internal services.
	rfService := rfservice.NewRedisFailoverKubeClient(k8sService, logger, kooperMetricsRecorder)
	rfChecker := rfservice.NewRedisFailoverChecker(k8sService, redisClient, logger, kooperMetricsRecorder)
	rfHealer := rfservice.NewRedisFailoverHealer(k8sService, redisClient, logger)
	watchNamespace := os.Getenv("WATCH_NAMESPACE")

	// Create the handlers.
	rfHandler := NewRedisFailoverHandler(cfg, rfService, rfChecker, rfHealer, k8sService, kooperMetricsRecorder, logger)
	rfRetriever := NewRedisFailoverRetriever(cfg, k8sService, watchNamespace)

	kooperLogger := kooperlogger{Logger: logger.WithField("operator", "redisfailover")}
	lockCfg, err := leaderElectionLockConfig(cfg)
	if err != nil {
		return nil, err
	}
	// Leader election service.
	leSVC, err := leaderelection.New(lockKey, lockNamespace, lockCfg, k8sClient, kooperLogger)
	if err != nil {
		return nil, err
	}

	// Create our controller.
	return controller.New(&controller.Config{
		Handler:           rfHandler,
		Retriever:         rfRetriever,
		LeaderElector:     leSVC,
		MetricsRecorder:   kooperMetricsRecorder,
		Logger:            kooperLogger,
		Name:              "redisfailover",
		ResyncInterval:    resync,
		ConcurrentWorkers: cfg.Concurrency,
	})
}

func leaderElectionLockConfig(cfg Config) (*leaderelection.LockConfig, error) {
	leaseDuration := cfg.LeaderElectionLeaseDuration
	if leaseDuration <= 0 {
		leaseDuration = DefaultLeaderElectionLeaseDuration
	}

	renewDeadline := cfg.LeaderElectionRenewDeadline
	if renewDeadline <= 0 {
		renewDeadline = DefaultLeaderElectionRenewDeadline
	}

	retryPeriod := cfg.LeaderElectionRetryPeriod
	if retryPeriod <= 0 {
		retryPeriod = DefaultLeaderElectionRetryPeriod
	}

	if leaseDuration <= renewDeadline {
		return nil, fmt.Errorf("invalid leader election configuration: lease duration (%s) should be greater than renew deadline (%s)", leaseDuration, renewDeadline)
	}
	if renewDeadline <= time.Duration(clientleaderelection.JitterFactor*float64(retryPeriod)) {
		return nil, fmt.Errorf("invalid leader election configuration: renew deadline (%s) should be greater than retry period (%s) times the client-go jitter factor (%v)", renewDeadline, retryPeriod, clientleaderelection.JitterFactor)
	}

	return &leaderelection.LockConfig{
		LeaseDuration: leaseDuration,
		RenewDeadline: renewDeadline,
		RetryPeriod:   retryPeriod,
	}, nil
}

func NewRedisFailoverRetriever(cfg Config, cli k8s.Services, watchNamespace string) controller.Retriever {
	isNamespaceSupported := func(rf redisfailoverv1.RedisFailover) bool {
		match, _ := regexp.Match(cfg.SupportedNamespacesRegex, []byte(rf.Namespace))
		return match
	}
	// check in the startup whether the regex compiles

	return controller.MustRetrieverFromListerWatcher(&cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			rfList, err := cli.ListRedisFailovers(ctx, watchNamespace, options)
			if err != nil {
				return rfList, err
			}

			targetRFList := make([]redisfailoverv1.RedisFailover, 0)
			for _, rf := range rfList.Items {
				if isNamespaceSupported(rf) {
					targetRFList = append(targetRFList, rf)
				}
			}
			rfList.Items = targetRFList

			return rfList, err
		},
		WatchFuncWithContext: func(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
			watcher, err := cli.WatchRedisFailovers(ctx, watchNamespace, options)
			if err != nil {
				return nil, err
			}
			return watch.Filter(watcher, func(event watch.Event) (watch.Event, bool) {
				// Bookmarks and errors apply to the whole watch. Without the
				// initial bookmark, client-go never finishes syncing its cache.
				if event.Type == watch.Bookmark || event.Type == watch.Error {
					return event, true
				}
				rf, ok := event.Object.(*redisfailoverv1.RedisFailover)
				return event, ok && isNamespaceSupported(*rf)
			}), nil
		},
	})
}

type kooperlogger struct {
	log.Logger
}

func (k kooperlogger) WithKV(kv kooperlog.KV) kooperlog.Logger {
	return kooperlogger{Logger: k.Logger.WithFields(kv)}
}
