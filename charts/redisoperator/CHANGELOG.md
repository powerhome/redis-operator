# Changelog

Notable changes to the `redis-operator` Helm chart.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and the chart follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

The chart's `version` moves independently of the operator's, so a chart-only fix
ships without a fake operator release. `appVersion` names the operator a given
chart version installs. Changes to the operator are recorded in the
[repository changelog](https://github.com/powerhome/redis-operator/blob/master/CHANGELOG.md); this file covers the chart alone.

## Unreleased

## [4.10.0] - 2026-12-20

Installs operator `v6.0.0`, up from `v5.3.0`. That release changes the shape of
`status.conditions` and the columns of `kubectl get redisfailover`, and a
script, alert or runbook that reads either must move. Read the upgrade note in
the [repository changelog](https://github.com/powerhome/redis-operator/blob/master/CHANGELOG.md)
before you upgrade.

The `RedisFailover` custom resource definition the chart installs now declares
`reason`, `observedGeneration` and `lastTransitionTime` for each condition. None
of them is required, so `v5.3.0` can still write its own status under this
definition, and a rollback works. The printer columns `READY`, `REDIS UPDATE`
and `SENTINEL UPDATE` take the place of `STATUS`. The definition no longer
declares `NAME` as a column, so `kubectl get` shows the name once. A `RedisFailover` the earlier definition accepted is still
accepted. Nothing else in the chart changed.

Apply that definition yourself, before you upgrade the chart. It lives in
`crds/`, which Helm installs once and never upgrades, so `helm upgrade` leaves
whichever definition installed the chart. Apply it with `kubectl apply
--server-side`, because `kubectl apply -f` fails on it with
`metadata.annotations: Too long`. Against the older definition, the operator
logs one error at start and shows no reasons.

## [4.9.0] - 2026-11-19

Installs operator `v5.3.0`, up from `v5.2.0`. That release moves the default
Redis image to 7.2.17-alpine, which replaces the Redis and the Sentinel pods of
every `RedisFailover` that takes the default. Every `RedisFailover` then has the
Service `rfr-<name>`, which publishes a DNS record for each Redis pod. Where
the Redis exporter is off, that release creates it. Where it exists already, it
gains `publishNotReadyAddresses`. Read the upgrade note in the
[repository changelog](https://github.com/powerhome/redis-operator/blob/master/CHANGELOG.md)
before you upgrade.

The `RedisFailover` custom resource definition the chart installs accepts 155
properties it did not accept before. They come from the Kubernetes API types the
operator compiles against, and every one of them is optional. The regeneration
removes no property and changes no property's type, so a `RedisFailover` the
earlier definition accepted is still accepted. Nothing else in the chart changed.

Apply that definition yourself. It lives in `crds/`, which Helm installs once
and never upgrades, so `helm upgrade` leaves whichever definition installed the
chart. `kubectl apply -f` on this definition fails with
`metadata.annotations: Too long`, so apply it with `kubectl apply
--server-side`.

## [4.8.2] - 2026-11-13

Installs operator `v5.2.0`, up from `v5.1.0`. That release moves the default
HAProxy and Redis exporter images, which replaces the pods that carry them.
Read the upgrade note in the
[repository changelog](https://github.com/powerhome/redis-operator/blob/master/CHANGELOG.md)
before you upgrade.

Nothing else in the chart changed.

## [4.8.1] - 2026-11-11

Installs operator `v5.1.0`, up from `v5.0.0`. That release pins each default
container image to its digest, which replaces every pod whose template carries
one. Read the upgrade note in the
[repository changelog](https://github.com/powerhome/redis-operator/blob/master/CHANGELOG.md)
before you upgrade.

Nothing else in the chart changed.

## [4.8.0] - 2026-11-05

Installs operator `v5.0.0`, up from `v4.8.0`. That release changes behaviour
anyone upgrading has to know about, and the
[repository changelog](https://github.com/powerhome/redis-operator/blob/master/CHANGELOG.md)
carries its upgrade note.

The `RedisFailover` custom resource definition the chart installs now records a
minimum and its reason on `redis.replicas`, `sentinel.replicas` and
`haproxy.replicas`, which `kubectl explain` shows, and declares the
`status.warnings` field the operator writes them to. Nothing else in the chart
changed.

Apply that definition yourself. It lives in `crds/`, which Helm installs once
and never upgrades, so `helm upgrade` leaves whichever definition installed the
chart. A stale one declares no `status.warnings`, and the API server drops that
field and reports nothing, so a replica count below its minimum reaches the log
and the gauge and not the resource. `kubectl apply -f` on this definition fails
with `metadata.annotations: Too long`, so apply it with
`kubectl apply --server-side`.

## [4.7.0] - 2026-10-02

Installs operator `v4.8.0`, up from `v4.7.1`. The `RedisFailover` custom resource
definition the chart installs now records that `hostNetwork` and `dnsPolicy` are
deprecated on both the Redis and the Sentinel settings, which `kubectl explain`
shows. Nothing else in the chart changed. See the
[repository changelog](https://github.com/powerhome/redis-operator/blob/master/CHANGELOG.md)
for what that operator release contains.

## [4.6.3] - 2026-09-25

Installs operator `v4.7.1`, up from `v4.7.0`. Nothing else in the chart
changed. See the [repository changelog](https://github.com/powerhome/redis-operator/blob/master/CHANGELOG.md)
for what that operator release contains.

## [4.6.2] - 2026-09-15

Installs operator `v4.7.0`, up from `v4.6.0`. Nothing else in the chart
changed. See the [repository changelog](https://github.com/powerhome/redis-operator/blob/master/CHANGELOG.md)
for what that operator release contains.

## [4.6.1] - 2026-09-14

Installs operator `v4.6.0`.

### Changed

- The operator image is pulled from `ghcr.io/powerhome/redis-operator`, which is
  also where this chart is published, so a cluster needs credentials for one
  registry rather than two. Docker Hub carries the same tags under
  `powerhome/redis-operator`, and remains the only place `v4.5.0` and earlier
  exist.

## [4.6.0] - 2026-09-11

Installs operator `v4.6.0`. First version published to
`oci://ghcr.io/powerhome/charts/redis-operator`. Supersedes `3.3.0`, which
installed `1.3.0`.

### Added

- The bundled custom resource definition is generated from the operator's API, so
  the chart stops shipping a definition older than the operator it installs.
- The ClusterRole grants `redisfailovers/status` and the `networkpolicies` rules
  the operator needs.

### Changed

- The operator image is `powerhome/redis-operator`, at the version this chart
  declares, rather than an upstream image at a version the fork never released.
