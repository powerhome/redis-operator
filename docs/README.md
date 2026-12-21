# redis-operator

[![Build Status](https://github.com/powerhome/redis-operator/actions/workflows/ci.yaml/badge.svg?branch=master)](https://github.com/powerhome/redis-operator/actions/workflows/ci.yaml)

Redis Operator creates/configures/manages redis-failovers atop Kubernetes.

## Requirements

Redis version: 7 or higher

Tested against the Kubernetes versions in the [integration matrix](/.github/workflows/ci.yaml), which is the authority.
All dependencies have been vendored, so there's no need for any additional download.

## Operator deployment on Kubernetes

In order to create Redis failovers inside a Kubernetes cluster, the operator has to be deployed.
It can be done with plain old [deployment](/example/operator), using [Kustomize](/manifests/kustomize) or with the provided [Helm chart](/charts/redisoperator).

### Using the Helm chart

The chart is published to ghcr.io as an OCI artifact under the `powerhome`
organization. Install it directly from the registry:

```
helm install redis-operator oci://ghcr.io/powerhome/charts/redis-operator
```

That installs the newest chart version. Add `--version` to pin one.
`helm show chart oci://ghcr.io/powerhome/charts/redis-operator` reports the
newest, and the [chart changelog](/charts/redisoperator/CHANGELOG.md) lists
what each version changed.

#### Update helm chart

Helm only manages the CRD on first install. To pick up CRD changes on an
upgrade you must apply the CRD directly. Read the CRD from the exact chart
version you are upgrading to (the chart version is independent of the operator
git tag, so pull the CRD from the chart, not from a branch) and pin the upgrade
to that same version:

```
# The chart version you are upgrading to, not the operator version.
CHART_VERSION=<version>
helm show crds oci://ghcr.io/powerhome/charts/redis-operator --version "${CHART_VERSION}" \
  | kubectl apply --server-side --force-conflicts -f -
helm upgrade redis-operator oci://ghcr.io/powerhome/charts/redis-operator --version "${CHART_VERSION}"
```
### Using kubectl

To create the operator, you can directly create it with kubectl:

```
REDIS_OPERATOR_VERSION=v6.0.0
kubectl create -f https://raw.githubusercontent.com/powerhome/redis-operator/${REDIS_OPERATOR_VERSION}/manifests/databases.spotahome.com_redisfailovers.yaml
kubectl apply -f https://raw.githubusercontent.com/powerhome/redis-operator/${REDIS_OPERATOR_VERSION}/example/operator/all-redis-operator-resources.yaml
```

This will create a deployment named `redisoperator`.

The manifest includes a `ServiceMonitor` and a `PodMonitor`. Both are skipped with a
`no matches for kind` message on a cluster without the Prometheus operator's custom
resource definitions installed; the operator itself still starts.

### Using kustomize

The kustomize setup included in this repo is highly customizable using [components](https://kubectl.docs.kubernetes.io/guides/config_management/components/),
but it also comes with a few presets (in the form of overlays) supporting the most common use cases.

To install the operator with default settings and every necessary resource (including RBAC, service account, default resource limits, etc), install the `default` overlay:

```shell
kustomize build github.com/powerhome/redis-operator/manifests/kustomize/overlays/default \
  | kubectl apply --server-side -f -
```

`--server-side` is required rather than preferred. The custom resource definition is
over a megabyte, and a client-side apply stores what it sent in an annotation capped at
256KiB, so it is rejected with `metadata.annotations: Too long`.

If you would like to customize RBAC or the service account used, you can install the `minimal` overlay.

Finally, you can install the `full` overlay if you want everything this operator has to offer, including Prometheus ServiceMonitor resources.

It's always a good practice to pin the version of the operator in your configuration to make sure you are not surprised by changes on the latest development branch:

```shell
kustomize build github.com/powerhome/redis-operator/manifests/kustomize/overlays/default?ref=v4.6.0
```

You can easily create your own config by creating a `kustomization.yaml` file
(for example to apply custom resource limits, to add custom labels or to customize the namespace):

```yaml
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization

namespace: redis-operator

commonLabels:
    foo: bar

resources:
  - github.com/powerhome/redis-operator/manifests/kustomize/overlays/full
```

Take a look at the manifests inside [manifests/kustomize](/manifests/kustomize) for more details.

### Leader election configuration

The operator uses a Kubernetes Lease (`redis-failover-lease`) for leader
election. The renewal cadence is tunable via command-line flags:

| flag | default | description |
|---|---|---|
| `-leader-election-lease-duration-seconds` | 60 | How long a lease is valid before non-leaders may take over |
| `-leader-election-renew-deadline-seconds` | 40 | How long the leader keeps retrying a failed renewal before giving up leadership |
| `-leader-election-retry-period-seconds` | 10 | How often the leader renews the lease (each renewal is an API write) |

The defaults renew the lease every 10 seconds. Values must satisfy
`lease duration > renew deadline > retry period`; the operator refuses to start
otherwise. Longer periods mean fewer Kubernetes API writes (less audit-log
volume) at the cost of a slower takeover when the leader dies — with a single
operator replica there is no takeover to wait for, so longer values are safe.

## Usage

Once the operator is deployed inside a Kubernetes cluster, a new API will be accesible, so you'll be able to create, update and delete redisfailovers.

In order to deploy a new redis-failover a [specification](/example/redisfailover/basic.yaml) has to be created:

```
REDIS_OPERATOR_VERSION=v6.0.0
kubectl create -f https://raw.githubusercontent.com/powerhome/redis-operator/${REDIS_OPERATOR_VERSION}/example/redisfailover/basic.yaml
```

This redis-failover will be managed by the operator, resulting in the following elements created inside Kubernetes:

- `rfr-<NAME>`: Redis configmap
- `rfr-<NAME>`: Redis statefulset
- `rfr-<NAME>`: Redis service, which names each Redis pod in DNS
- `rfs-<NAME>`: Sentinel configmap
- `rfs-<NAME>`: Sentinel statefulset
- `rfs-<NAME>`: Sentinel service
- `rfs-h-<NAME>`: Sentinel headless service, which names each Sentinel pod in DNS

**NOTE**: `NAME` is the named provided when creating the RedisFailover.
**IMPORTANT**: the name of the redis-failover to be created cannot be longer that 48 characters, due to prepend of redis/sentinel identification and statefulset limitation.

### Reading the status

`status.conditions` holds the current answer to each question the operator
reports, one condition for each. Each condition is healthy when its `status` is
`True`, so a `False` condition is worth reading. `reason` is one word for
scripts and alerts, `message` is the sentence for people, and
`lastTransitionTime` is when `status` last changed.

| Condition | `True` reasons | `False` reasons |
|---|---|---|
| `Ready` | `Running`: a pass found every pod Running after the last spec change | None. On a spec change the operator removes `Ready` until a pass finds every pod Running |
| `MasterKnown` | `Found`, or `ExternalMaster` in bootstrap mode | `NodeNotInspected`: the operator could not inspect every Redis node, so it does not choose a master. The message gives the error that kept it from inspecting the nodes |
| `RedisUpdated` | `Complete`: every Redis pod runs the current pod template | `InProgress`: the operator replaced the pod that the message names. `Syncing`: a replica is not in sync, so the next replacement waits. `Stalled`: the replica's link is down after three or more sync attempts. `WaitingForSentinels`: the Sentinels could not carry out a failover without the pod. The message names the Sentinel that holds the pod back, or says that the operator could not get the pod addresses for the check. The error is in the Debug log. |
| `SentinelUpdated` | `Complete`: every Sentinel pod runs the current pod template. `Disabled`: bootstrap mode runs no Sentinels. | `InProgress`: the operator replaced the Sentinel that the message names. `NoAgreedMaster`: the operator cannot find the master to compare the Sentinels with. The error is in the Debug log. `CannotSpareOne`: too few Sentinels agree on the master to lose one. |

`Ready` does not wait for an update to finish. On a spec change the operator
removes it, and writes it `True` again when every pod is Running, which can be
before the operator replaces any pod. After that, `Ready` stays `True` until
the next spec change, also when a pod stops. `MasterKnown` goes `True` again
only at the end of a pass that finds every pod Running, so it can stay `False`
while a pod is not Running.
`status.observedGeneration` is the generation that
`Ready` answers for. krane, through the annotation
`krane.shopify.io/instance-rollout-conditions: "true"`, ends a deploy when
`Ready` is `True` for the current generation, and waits while `Ready` is
missing.

The operator replaces one pod at a time, and a healthy roll shows `Syncing`
while each new replica syncs. A sync that cannot finish shows `Stalled`, and
it stays `Stalled` until someone removes the cause. A healthy sync that starts
after failed attempts also shows `Stalled`, until it finishes. The message names the pod that waits and the replica it waits on. A
`Stalled` sync shows only on Redis 8.2 and later, which report
`master_current_sync_attempts`. On older versions the reason stays `Syncing`,
and the message says that this version does not report a stalled sync. A
replica out of sync with no pod to replace holds nothing, so the reason is
`Complete`.

The operator logs each change of a condition once: at Warn when it goes
`False`, and at Info otherwise. The `Waiting to replace` lines log at Debug.

Two gauges report a held update for each component, `redis` and `sentinel`:

- `redis_operator_controller_update_held{namespace,resource,component}` is 1
  while the operator holds the next pod replacement, and 0 otherwise. A pass
  that replaces a pod holds nothing.
- `redis_operator_controller_update_stalled{namespace,resource,component}` is 1
  while a replica with a stalled sync holds it. It shows only on Redis 8.2 and
  later, and it is always 0 for Sentinels.

The gauges have no `reason` label. The conditions give the reason. A healthy
roll holds for a short time at each replacement, for example while the Sentinels
learn about a new replica. So alert on the stalled gauge.
A healthy full sync that starts after failed attempts also shows as stalled
until it finishes. Give the alert a `for:` that is longer than your longest
full sync:

```yaml
- alert: RedisFailoverUpdateStalled
  expr: redis_operator_controller_update_stalled == 1
  for: 15m
```

```
$ kubectl get redisfailover
NAME    REDIS   SENTINELS   AGE   READY   REDIS UPDATE   SENTINEL UPDATE
redis   2       3           63d   True    Complete       Complete
boot    2       3           12d   True    Stalled        Disabled
```

`READY` shows the status of `Ready`. `REDIS UPDATE` and `SENTINEL UPDATE` show
the reason of `RedisUpdated` and `SentinelUpdated`. A column is empty until the
operator writes its condition. `kubectl describe redisfailover` shows the
messages. See
[ADR-005](adr/ADR-005-status-reports-current-state-as-conditions.md) for the
design.

### How many of each to run

A failover survives losing a pod only if enough of each component is left to
replace it. The counts below are what that takes.

| Component | Default | Minimum | Why |
|---|---|---|---|
| `redis.replicas` | 3 | 2 | Losing the master is survived by promoting a replica. One Redis has none to promote. |
| `sentinel.replicas` | 3 | 3 | A failover is carried out by a Sentinel the others elect, and an election needs a majority of all of them. Two Sentinels cannot reach one after losing either. This is [the minimum Redis documents](https://redis.io/docs/latest/operate/oss_and_stack/management/sentinel/). |
| `haproxy.replicas` | 2 | 2 | A proxy is the client path to the master. One of them is lost to a drain, an eviction or a lost node with nothing left serving, and no disruption budget covers HAProxy. |

The default is not the minimum, and for Redis the two differ on purpose. A
minimum is where the mechanism starts working at all. A default is the count
worth running.

Two Redis can fail over once. Promoting the only replica leaves a master and
nothing to promote, so the next failure waits for the replacement to be created
and to finish syncing, and a rolling update holds each pod until it has. Three
Redis leaves a promotable replica standing after a promotion, so the failover
survives a failure and is still able to survive the next one. That is why three
is the default and two is the floor.

Sentinel and HAProxy have no such gap. Three Sentinels is both the minimum and
the smallest useful count, and two proxies is the minimum, above which more
proxies are capacity rather than safety.

Run an odd number of Sentinels. Four Sentinels need three to elect, the same as
five, so the fourth adds cost and no tolerance.

A count below its minimum is reported, not refused. The operator reconciles the
failover as it always did and names what it cannot make safe in
`status.warnings`:

```
kubectl get redisfailover my-failover -o jsonpath='{.status.warnings}'
["sentinel.replicas is 2. A failover needs 3 Sentinels to elect the one that carries it out."]
```

The entry leaves when the count does, with no restart and no other edit. The
operator logs each sentence once, as a warning, when it starts being true. When
the last of them clears it logs `every replica count can survive a failure` at
info level.

Below a minimum, a disruption budget keeps all but one pod rather than the
whole set, so a node drain still completes. Such a failover cannot survive the
loss whatever the budget holds, and a budget that permits no eviction would
block the drain for as long as it exists.

### Persistence

The operator has the ability of add persistence to Redis data. By default an `emptyDir` will be used, so the data is not saved.

In order to have persistence, a `PersistentVolumeClaim` usage is allowed. The full [PVC definition has to be added](/example/redisfailover/persistent-storage.yaml) to the Redis Failover Spec under the `Storage` section.

**IMPORTANT**: By default, the persistent volume claims will be deleted when the Redis Failover is. If this is not the expected usage, a `keepAfterDeletion` flag can be added under the `storage` section of Redis. [An example is given](/example/redisfailover/persistent-storage-no-pvc-deletion.yaml).

### NodeAffinity and Tolerations

You can use NodeAffinity and Tolerations to deploy Pods to isolated groups of Nodes. Examples are given for [node affinity](/example/redisfailover/node-affinity.yaml), [pod anti affinity](/example/redisfailover/pod-anti-affinity.yaml) and [tolerations](/example/redisfailover/tolerations.yaml).

## Topology Spread Contraints

You can use the `topologySpreadContraints` to ensure the pods of a type(redis or sentinel) are evenly distributed across zones/nodes. Examples are for using [topology spread constraints](/example/redisfailover/topology-spread-contraints.yaml). Further document on how `topologySpreadConstraints` work could be found [here](https://kubernetes.io/docs/concepts/scheduling-eviction/topology-spread-constraints/).

### Custom configurations

It is possible to configure both Redis and Sentinel. This is done with the `customConfig` option inside their spec. It is a list of configurations and their values. Example are given in the [custom config example file](/example/redisfailover/custom-config.yaml).

In order to have the ability of this configurations to be changed "on the fly", without the need of reload the redis/sentinel processes, the operator will apply them with calls to the redises/sentinels, using `config set` or `sentinel set mymaster` respectively. Because of this, **no changes on the configmaps** will appear regarding this custom configurations and the entries of `customConfig` from Redis spec will not be written on `redis.conf` file. To verify the actual Redis configuration use [`redis-cli CONFIG GET *`](https://redis.io/commands/config-get).

**Important**: in the Sentinel options, there are some "conversions" to be made:

- Configuration on the `sentinel.conf`: `sentinel down-after-milliseconds mymaster 2000`
- Configuration on the `configOptions`: `down-after-milliseconds 2000`

**Important 2**: do **NOT** change the options used for control the redis/sentinel such as `port`, `bind`, `dir`, etc.

### Custom shutdown script

By default, a custom shutdown file is given. This file makes redis to `SAVE` it's data, and in the case that redis is master, it'll call sentinel to ask for a failover.

This behavior is configurable, creating a configmap and indicating to use it. An example about how to use this option can be found on the [shutdown example file](/example/redisfailover/custom-shutdown.yaml).

**Important**: the configmap has to be in the same namespace. The configmap has to have a `shutdown.sh` data, containing the script.

### Custom SecurityContext

By default Kubernetes will run containers as the user specified in the Dockerfile (or the root user if not specified), this is not always desirable.
If you need the containers to run as a specific user (or provide any other PodSecurityContext options) then you can specify a custom `securityContext` in the
`redisfailover` object. See the [SecurityContext example file](/example/redisfailover/security-context.yaml) for an example. You can visit kubernetes documentation for detailed docs about [security context](https://kubernetes.io/docs/tasks/configure-pod-container/security-context/)

### Custom containerSecurityContext at container level

By default Kubernetes will run containers with default docker capabilities for exemple, this is not always desirable.
If you need the containers to run with specific capabilities or with read only root file system (or provide any other securityContext options) then you can specify a custom `containerSecurityContext` in the
`redisfailover` object. See the [ContainerSecurityContext example file](/example/redisfailover/container-security-context.yaml) for an example. Keys available under containerSecurityContext are detailed [here](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.20/#securitycontext-v1-core)

### Custom command

By default, redis and sentinel will be called with the basic command, giving the configuration file:

- Redis: `redis-server /redis/redis.conf`
- Sentinel: `redis-server /redis/sentinel.conf --sentinel`

If necessary, this command can be changed with the `command` option inside redis/sentinel spec. An example can be found in the [custom command example file](/example/redisfailover/custom-command.yaml).

### Custom Priority Class
In order to use a custom Kubernetes [Priority Class](https://kubernetes.io/docs/concepts/configuration/pod-priority-preemption/#priorityclass) for Redis and/or Sentinel pods, you can set the `priorityClassName` in the redis/sentinel spec, this attribute has no default and depends on the specific cluster configuration. **Note:** the operator doesn't create the referenced `Priority Class` resource.

### Custom Service Account
In order to use a custom Kubernetes [Service Account](https://kubernetes.io/docs/tasks/configure-pod-container/configure-service-account/) for Redis and/or Sentinel pods, you can set the `serviceAccountName` in the redis/sentinel spec, if not specified the `default` Service Account will be used. **Note:** the operator doesn't create the referenced `Service Account` resource.

### Custom Pod Annotations
By default, no pod annotations will be applied to Redis nor Sentinel pods.

In order to apply custom pod Annotations, you can provide the `podAnnotations` option inside redis/sentinel spec. An example can be found in the [custom annotations example file](/example/redisfailover/custom-annotations.yaml).
### Custom Service Annotations
By default, no service annotations will be applied to the Redis nor Sentinel services.

In order to apply custom service Annotations, you can provide the `serviceAnnotations` option inside redis/sentinel spec. An example can be found in the [custom annotations example file](/example/redisfailover/custom-annotations.yaml).

### Allow Operator to Be Namespace-Scoped
By default operator is cluster wide.

In order to make operator namespace-scoped you can provide the env variable `WATCH_NAMESPACE` to the redisoperator deployment manifest.

```
env:
  - name: WATCH_NAMESPACE
    valueFrom:
      fieldRef:
        fieldPath: metadata.namespace
```


### Control of label propagation.
By default the operator will propagate all labels on the CRD down to the resources that it creates.  This can be problematic if the
labels on the CRD are not fully under your own control (for example: being deployed by a gitops operator)
as a change to a labels value can fail on immutable resources such as PodDisruptionBudgets.  To control what labels the operator propagates
to resource is creates you can modify the labelWhitelist option in the spec.

By default specifying no whitelist or an empty whitelist will cause all labels to still be copied as not to break backwards compatibility.

Items in the array should be regular expressions, see [here](/example/redisfailover/control-label-propagation.yaml) as an example of how they can be used and
[here](https://github.com/google/re2/wiki/Syntax) for a syntax reference.

The whitelist can also be used as a form of blacklist by specifying a regular expression that will not match any label.

NOTE: The operator will always add the labels it requires for operation to resources.  These are the following:
```
app.kubernetes.io/component
app.kubernetes.io/managed-by
app.kubernetes.io/name
app.kubernetes.io/part-of
redisfailovers.databases.spotahome.com/name
```


### ExtraVolumes and ExtraVolumeMounts

If the user choose to have extra volumes creates and mounted, he could use the `extraVolumes` and `extraVolumeMounts`, in `spec.redis` of the CRD. This allows users to mount the extra configurations, or secrets to be used. A typical use case for this might be
- Secrets that sidecars might use to backup of RDBs
- Extra users and their secrets and acls that could used the initContainers to create multiple users
- Extra Configurations that could merge on top the existing configurations
- To pass failover scripts for addition for additional operations

```
---
apiVersion: v1
kind: Secret
metadata:
  name: foo
  namespace: exm
type: Opaque
stringData:
  password: MWYyZDFlMmU2N2Rm
---
apiVersion: databases.spotahome.com/v1
kind: RedisFailover
metadata:
  name: foo
  namespace: exm
spec:
  sentinel:
    replicas: 3
    extraVolumes:
    - name: foo
      secret:
        secretName: foo
        optional: false
    extraVolumeMounts:
    - name: foo
      mountPath: "/etc/foo"
      readOnly: true
  redis:
    replicas: 3
    extraVolumes:
    - name: foo
      secret:
        secretName: foo
        optional: false
    extraVolumeMounts:
    - name: foo
      mountPath: "/etc/foo"
      readOnly: true
```



## Connection to the created Redis Failovers

In order to connect to the redis-failover and use it, a [Sentinel-ready](https://redis.io/topics/sentinel-clients) library has to be used. This will connect through the Sentinel service to the Redis node working as a master.
The connection parameters are the following:

```
url: rfs-<NAME>
port: 26379
master-name: mymaster
```

### Enabling redis auth

To enable auth create a secret with a password field:

```
echo -n "pass" > password
kubectl create secret generic redis-auth --from-file=password

## example config
apiVersion: databases.spotahome.com/v1
kind: RedisFailover
metadata:
  name: redisfailover
spec:
  sentinel:
    replicas: 3
  redis:
    replicas: 1
  auth:
    secretPath: redis-auth
```
You need to set secretPath as the secret name which is created before. The
secret's `password` field must not be empty: a `RedisFailover` naming a secret
with an empty password is refused, rather than started with no authentication at
all.

#### Changing the password of a running RedisFailover

Adding `auth.secretPath` to a running failover, changing the value in the secret
it names, and removing `auth.secretPath` again are all applied by the operator.
No manual step is needed.

Redis reads `requirepass` from its configuration only at startup, so a running
pod keeps the password it began with however many times the secret changes.
The operator notices that Redis is refusing the password the failover is
configured with and restarts the pods to apply it.

**The pods are restarted together, which means a short window with no Redis.**
That window is inherent: a pod that has restarted has the new `requirepass` and
`masterauth` while one that has not has the old, so replication between them
fails for as long as they disagree, and restarting them one at a time would
leave the failover split rather than shorten the interruption. Sentinel elects a
master once they are back, and the operator restores the role labels and the
sentinels' `auth-pass` on its next pass. On a small failover the whole change
takes a minute or two, of which a few tens of seconds have no master.

Plan a password change accordingly: clients see refused connections during the
window and need to reconnect, and any client still holding the previous password
stops working as soon as the pods restart. Roll the new password out to the
applications and to the secret close together.

`haproxy`, when configured, is restarted after Redis rather than alongside it.
It authenticates its health check, so every backend fails while the proxy and
Redis disagree about the password. The operator leaves the running proxy alone
until every Redis pod that is up and answering agrees with the password the
failover is configured with, which holds whether a password is being taken or
given up.

A Redis pod that is shutting down is not waited for. It is being replaced by one
built for the current password, and holding the proxy back for it would keep the
proxy away from the pods that are replacing it.

Two cases the operator will not act on, both reported in its logs:

- A secret whose `password` field is empty is refused outright, since a failover
  asking for authentication and running without any is worse than one that fails
  to reconcile.
- If Redis refuses the password while the pods already carry the current
  configuration, the secret itself is wrong and restarting cannot help, so the
  operator reports the refusal instead of restarting in a loop.

### Bootstrapping from pre-existing Redis Instance(s)
If you are wanting to migrate off of a pre-existing Redis instance, you can provide a `bootstrapNode` to your `RedisFailover` resource spec.

This `bootstrapNode` can be configured as follows:
|       Key      | Type         | Description                                                                                                                                                                               | Example File                                                                                 |
|:--------------:|--------------|-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|----------------------------------------------------------------------------------------------|
| host           | **required** | The IP of the target Redis address or the ClusterIP of a pre-existing Kubernetes Service targeting Redis pods                                                                             | [bootstrapping.yaml](/example/redisfailover/bootstrapping.yaml)                               |
| port           | _optional_   | The Port that the target Redis address is listening to. Defaults to `6379`.                                                                                                               | [bootstrapping-with-port.yaml](/example/redisfailover/bootstrapping-with-port.yaml)           |
| allowSentinels | _optional_   | Allow the Operator to also create the specified Sentinel resources and point them to the target Node/Port. By default, the Sentinel resources will **not** be created when bootstrapping. | [bootstrapping-with-sentinels.yaml](/example/redisfailover/bootstrapping-with-sentinels.yaml) |
| enabled        | _optional_  | Allow the Operator to toggle the bootstrapping status of a RedisFailover. By default, Bootstrap mode is enabled, prompting Redis nodes to attempt a connection with the source host. When set to `false`, the Operator disables bootstrapping mode on the Redisfailover. | [bootstrapping-disabled.yaml](/example/redisfailover/bootstrapping-disabled.yaml) |

#### What is Bootstrapping?
When a `bootstrapNode` is provided, the Operator will always set all of the defined Redis instances to replicate from the provided `bootstrapNode` host value.
This allows for defining a `RedisFailover` that replicates from an existing Redis instance to ease cutover from one instance to another.

**Note: Redis instance will always be configured with `replica-priority 0`. This means that these Redis instances can _never_ be promoted to a `master`.**

Depending on the configuration provided, the Operator will launch the `RedisFailover` in two bootstrapping states: without sentinels and with sentinels.

#### Default Bootstrapping Mode (Without Sentinels)
By default, if the `RedisFailover` resource defines a valid `bootstrapNode`, **only the redis instances will be created**.
This allows for ease of bootstrapping from an existing `RedisFailover` instance without the Sentinels intermingling with each other.

#### Bootstrapping With Sentinels
When `allowSentinels` is provided, the Operator will also create the defined Sentinel resources. These sentinels will be configured to point to the provided
`bootstrapNode` as their monitored master.

### Default versions

The image versions deployed by the operator can be found on the [defaults file](/api/redisfailover/v1/defaults.go).
## Cleanup

### Operator and CRD

If you want to delete the operator from your Kubernetes cluster, the operator deployment should be deleted.

Also, the CRD has to be deleted. Deleting CRD automatically wil delete all redis failover custom resources and their managed resources:

```
kubectl delete crd redisfailovers.databases.spotahome.com
```

### Single Redis Failover

Thanks to Kubernetes' `OwnerReference`, all the objects created from a redis-failover will be deleted after the custom resource is.

```
kubectl delete redisfailover <NAME>
```

## Docker Images

### Redis Operator

[![Redis Operator Image](https://img.shields.io/docker/v/powerhome/redis-operator?sort=semver&label=powerhome%2Fredis-operator)](https://hub.docker.com/r/powerhome/redis-operator)

### Powerhome fork

The `powerhome` fork publishes the operator image to two registries with identical
tags, digests, and platforms:

- GitHub Container Registry (default): `ghcr.io/powerhome/redis-operator`
- Docker Hub (deprecated): `powerhome/redis-operator`

ghcr is the default. The Helm chart, the kustomize manifests, and the plain deployment
examples all install from it, and it is where the chart itself is published, so a
cluster needs credentials for one registry rather than two. Both packages are public
and pull anonymously.

Docker Hub is deprecated. A later release stops the push there, and
`powerhome/redis-operator` gains no tags after it. Pull from ghcr.

ghcr is **not backfilled**: it carries only releases published *after* `v4.5.0`.
`v4.5.0` and every earlier tag (for example `v4.4.1`) exist **only on Docker Hub**, so
pull those from Docker Hub.

## Documentation

For the code documentation, you can lookup on the [GoDoc](https://pkg.go.dev/github.com/spotahome/redis-operator). The Go module path is still `github.com/spotahome/redis-operator`, so that is where this package is documented.

Also, you can check more deeply information on the [docs folder](/docs).
