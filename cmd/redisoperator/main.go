package main

import (
	"context"
	"fmt"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	apiextensionsclientset "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	_ "k8s.io/client-go/plugin/pkg/client/auth/oidc"

	redisfailoverv1 "github.com/spotahome/redis-operator/api/redisfailover/v1"
	"github.com/spotahome/redis-operator/cmd/utils"
	"github.com/spotahome/redis-operator/log"
	"github.com/spotahome/redis-operator/metrics"
	"github.com/spotahome/redis-operator/operator/redisfailover"
	"github.com/spotahome/redis-operator/service/k8s"
	"github.com/spotahome/redis-operator/service/redis"
)

const (
	gracePeriod      = 5 * time.Second
	metricsNamespace = "redis_operator"
)

// Main is the  main runner.
type Main struct {
	flags  *utils.CMDFlags
	logger log.Logger
	stopC  chan struct{}
}

// New returns a Main object.
func New(logger log.Logger) Main {
	// Init flags.
	flgs := &utils.CMDFlags{}
	flgs.Init()

	return Main{
		logger: logger,
		flags:  flgs,
	}
}

// Run execs the program.
func (m *Main) Run() error {
	// Create signal channels.
	m.stopC = make(chan struct{})
	errC := make(chan error)

	// Set correct logging.
	err := m.logger.Set(log.Level(strings.ToLower(m.flags.LogLevel)))
	if err != nil {
		return err
	}

	// Create the metrics client.
	metricsRecorder := metrics.NewRecorder(metricsNamespace, prometheus.DefaultRegisterer)

	// Serve metrics.
	go func() {
		log.Infof("Listening on %s for metrics exposure on URL %s", m.flags.ListenAddr, m.flags.MetricsPath)
		http.Handle(m.flags.MetricsPath, promhttp.Handler())
		err := http.ListenAndServe(m.flags.ListenAddr, nil)
		if err != nil {
			log.Fatal(err)
		}
	}()

	// Kubernetes clients.
	k8sClient, customClient, aeClientset, err := utils.CreateKubernetesClients(m.flags)
	if err != nil {
		return err
	}

	// Create kubernetes service.
	k8sservice := k8s.New(k8sClient, customClient, aeClientset, m.logger, metricsRecorder)

	// Create the redis clients
	redisClient := redis.New(metricsRecorder)

	// Get lease lock resource namespace
	lockNamespace := getNamespace()

	// Create operator and run.
	config := m.flags.ToRedisOperatorConfig()
	config.ConditionsKeepReason = conditionsKeepReason(aeClientset, m.logger)
	redisfailoverOperator, err := redisfailover.New(config, k8sservice, k8sClient, lockNamespace, redisClient, metricsRecorder, m.logger)
	if err != nil {
		return err
	}

	go func() {
		errC <- redisfailoverOperator.Run(context.Background())
	}()

	// Await signals.
	sigC := m.createSignalCapturer()
	var finalErr error
	select {
	case <-sigC:
		m.logger.Infof("Signal captured, exiting...")
	case err := <-errC:
		m.logger.Errorf("Error received: %s, exiting...", err)
		finalErr = err
	}

	m.stop(m.stopC)
	return finalErr
}

func (m *Main) createSignalCapturer() <-chan os.Signal {
	sigC := make(chan os.Signal, 1)
	signal.Notify(sigC, syscall.SIGTERM, syscall.SIGINT)
	return sigC
}

func (m *Main) stop(stopC chan struct{}) {
	m.logger.Infof("Stopping everything, waiting %s...", gracePeriod)

	// stop everything and let them time to stop
	close(stopC)
	time.Sleep(gracePeriod)
}

func getNamespace() string {
	// This way assumes you've set the POD_NAMESPACE environment
	// variable using the downward API.  This check has to be done first
	// for backwards compatibility with the way InClusterConfig was
	// originally set up
	if ns, ok := os.LookupEnv("POD_NAMESPACE"); ok {
		return ns
	}

	// Fall back to the namespace associated with the service account
	// token, if available
	if data, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace"); err == nil {
		if ns := strings.TrimSpace(string(data)); len(ns) > 0 {
			return ns
		}
	}

	return "default"
}

// Run app.
func main() {
	logger := log.Base()
	m := New(logger)

	if err := m.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "error executing: %s", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// conditionsKeepReason reads the RedisFailover CRD once at start. The CRD of
// v5.3.0 declares no reason for a condition, and the API server then drops
// it without an error. The operator says so once, here, and keeps writing
// status with the comparison that this CRD needs.
func conditionsKeepReason(cli apiextensionsclientset.Interface, logger log.Logger) bool {
	crd, err := cli.ApiextensionsV1().CustomResourceDefinitions().Get(context.Background(), redisfailoverv1.CRDName, metav1.GetOptions{})
	if err != nil {
		logger.Errorf("Could not read the %s CRD, so the operator compares conditions without their reason: %s", redisfailoverv1.CRDName, err)
		return false
	}
	if !redisfailoverv1.ConditionsKeepReason(crd) {
		logger.Errorf("The %s CRD is out of date: it declares no reason for a condition, so status shows no reasons. Apply the CRD of this release with kubectl apply --server-side, then restart the operator", redisfailoverv1.CRDName)
		return false
	}
	return true
}
