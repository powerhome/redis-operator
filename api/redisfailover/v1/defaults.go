package v1

const (
	defaultRedisNumber             = 3
	defaultSentinelNumber          = 3
	defaultHaproxyNumber           = 2
	defaultRedisPort               = 6379
	DefaultHaproxyExporterPort     = 8405
	DefaultHaproxyExporterPortName = "metrics"
)

// The images a failover runs when it names none of its own. Each one names a tag
// and the digest that tag resolves to, so the operator version decides the bytes
// that run. A registry that repoints a tag cannot change what this release runs.
const (
	defaultSentinelExporterImage = "leominov/redis_sentinel_exporter:1.7.1@sha256:812e617d2201d0ee8ba51d60b9fe9590a46bed84abc95746f554e1ca04e5478a"
	defaultExporterImage         = "quay.io/oliver006/redis_exporter:v1.100.0@sha256:726d1dfe7f19aba7118541081a4991e367f6e6fda012756ab3cea3a3a9852ea9"
	defaultImage                 = "redis:7.2.17-alpine@sha256:2f66de68111e64c3927859f158f8e666066dae2b97d9f82770a6f37a5aa1c335"
	defaultHAProxyImage          = "haproxy:3.5.0@sha256:963e56e93ee970ee2d1c88fe32664d274259e3b21ade20c3a87f98a30f410290"
)

var (
	defaultSentinelCustomConfig = []string{
		"down-after-milliseconds 5000",
		"failover-timeout 10000",
		"parallel-syncs 1",
	}
	defaultRedisCustomConfig = []string{
		"replica-priority 100",
	}
	bootstrappingRedisCustomConfig = []string{
		"replica-priority 0",
	}
)
