# ADR-005: Status reports current state as conditions

## Status

Accepted

## Context

`status.conditions` on a `RedisFailover` is a history. `AddCondition` appends an
entry when its type differs from the last one, and it keeps ten. Every entry has
status `True`. The types are `Pending`, `Ready` and `MasterUnknown`. The `STATUS`
printer column shows the message of the last entry.

`Ready` means that all pods are Running. On a new spec generation, `Handle`
clears the history and writes `Pending`. It appends `Ready` at the end of the
same pass, because the old pods are still Running. So `Ready` arrives before the
operator has replaced any pod.

The operator replaces Redis pods only when every replica is in sync
(`UpdateRedisesPods`). When a replica is not in sync, it returns without a log
line, a metric or a status entry. Sentinel replacements and Redis replacements
that wait on the Sentinels log a `Waiting to replace` warning on each pass, and
show nothing in status.

A version bump made this fault visible. A `RedisFailover` in bootstrap mode ran
Redis 8.10.3, and its bootstrap node moved to 8.12.1, which writes RDB format
v17. The replicas could not read v17, so they never got in sync. The new spec
then asked for 8.12.1, and the operator held the roll on every pass. Status said
`Ready`, krane reported the deploy as healthy, and the log said nothing. People
replaced the pods by hand.

krane reads this resource through `krane.shopify.io/instance-rollout-conditions:
"true"`. Its default rule
([`rollout_conditions.rb`](https://github.com/Shopify/krane/blob/v3.9.2/lib/krane/rollout_conditions.rb))
ends a deploy when the first condition of type `Ready` has status `"True"`, and
fails it when the first condition of type `Failed` has status `"True"`. It checks
neither until `status.observedGeneration` equals `metadata.generation`. It looks
for success before failure
([`resource_watcher.rb`](https://github.com/Shopify/krane/blob/v3.9.2/lib/krane/resource_watcher.rb)).

The Kubernetes
[API conventions](https://github.com/kubernetes/community/blob/master/contributors/devel/sig-architecture/api-conventions.md)
deprecate `phase` in favour of conditions. They ask for condition names that
describe the observed state, as an adjective or a past-tense verb.

## Decision

**Status gives the current answer to each question, one condition for each.**
Each condition has `type`, `status`, `reason`, `message` and
`lastTransitionTime`, the fields of `metav1.Condition`. `status` can be `False`.
Each condition is healthy when `True`, so a `False` condition is worth reading.

| Condition | `True` reasons | `False` reasons |
|---|---|---|
| `Ready` | `Running` | `Reconciling`, once v5.3.0 is no rollback target |
| `RedisUpdated` | `Complete` | `InProgress`, `Syncing`, `Stalled`, `WaitingForSentinels` |
| `SentinelUpdated` | `Complete`, `Disabled` | `InProgress`, `NoAgreedMaster`, `CannotSpareOne` |
| `MasterKnown` | `Found`, `ExternalMaster` | `NodeNotInspected` |

`MasterKnown` takes the place of the `MasterUnknown` entry. A later release adds
`ReplicationHealthy` and `ReplicaCountsSupported`. `ReplicaCountsSupported`
takes the place of `status.warnings`.

**`Ready` keeps its meaning: all pods are Running.** krane deploys end when they
do now, and a held update does not extend or fail a deploy.

**Nothing writes a `Failed` condition.** `Ready` is `True` for the whole of a
held update, and krane looks for success first. So `Failed` could fail only a
deploy in the short time before the pods are Running, and that can be the
deploy that brings the fix.

**Redis updates and Sentinel updates each get a condition.** The operator
replaces both in the same pass, and neither waits for the other. Both can be
held at once, for different causes. One condition has one reason, so it would
hide one of the two.

**A component that the configuration turns off reports `True` with reason
`Disabled`.** Bootstrap mode runs no Sentinels unless `allowSentinels` is set.
The condition is always written, so an empty value means only that the operator
has not reported yet.

**The operator reports a stalled sync with no state of its own.** Redis 8.2 and later report `master_current_sync_attempts`,
the number of sync attempts since the link was last up. The operator reads it
from the `INFO replication` reply it already gets. With the link down, 3 or more
attempts is `Stalled`. A transfer that stops moving reaches that count too:
Redis cancels it after `repl-timeout` and connects again. Otherwise the hold is
`Syncing`. A healthy full sync that starts after failed attempts is also
`Stalled` until it finishes. While a transfer runs, `INFO` shows nothing that
tells it from a transfer that fails when the replica loads the RDB. On older
Redis versions the counter does not exist, and the operator reports `Syncing`
with a message that says it cannot tell.

**`kubectl get` reads the conditions.** The printer columns use JSONPath filters
on the conditions, for example
`.status.conditions[?(@.type=="RedisUpdated")].reason`. There is no summary
field and no `phase`.

**HAProxy gets no condition.** Kubernetes replaces HAProxy pods through their
Deployment, so the operator holds nothing to report. The Deployment has its own
conditions.

**The operator logs each change of a condition once.** It logs at Warn when a
condition goes `False` and at Info when it goes `True`, with the reason and the
message. The status and the metrics hold the state, so a line on each pass adds
nothing.

**Two gauges report updates**, with the labels `namespace`, `resource` and
`component`. One is 1 while the component is held, and one is 1 while it is
stalled. They have no `reason` label, so old series do not collect.

**The CRD keeps every condition field optional.** The operator uses its own
condition type, with the fields of `metav1.Condition` and none of them required.
At start, the operator reads its CRD. If the conditions schema declares no
`reason`, the operator logs one error that names the stale CRD. It continues to
write conditions, and it compares only `type`, `status` and `message` to decide
that a condition changed.

## Consequences

**A held update is visible.** In the case above, `RedisUpdated` would have gone
`False` with reason `Stalled` and named both pods.
`lastTransitionTime` shows when the hold began, and a stalled gauge can page.

**Deploys still do not wait for an update.** A stalled update reaches people
through status, the log and an alert, not through a failed deploy. A team that
wants the deploy to wait cannot get that from this resource.

**A stall shows only on Redis 8.2 and later.** On older versions, status shows
`Syncing` and cannot show `Stalled`. An alert that joins the held gauge with the
exporter metric `redis_master_link_up` can cover those versions.

**The CRD must be applied before the operator.** Helm installs the CRD once and
never upgrades it. Against the old CRD, the API server drops `reason` and
`lastTransitionTime` without an error, on write and on read. A condition whose
reason changes under the same status would then look changed on each pass. The
startup check names the stale CRD. The operator then compares only the fields
that the old CRD keeps, so it does not write status or log on each pass. `Ready` and
`observedGeneration` still reach krane.

**A rollback keeps working.** Because no condition field is required, the
previous release can write its history entries under the new CRD. The cost is
that the API server does not check the condition fields. Only the operator
writes status.

**While v5.3.0 is a rollback target, a spec change removes `Ready`.** v5.3.0
appends `Ready` only when the last entry has another type, and it clears the
list only on a new generation. After a rollback, a `Ready False` entry would
stay until the next spec change, even with every pod Running, and krane would
wait on it. With `Ready` removed, v5.3.0 appends `Ready True` once the pods run.
krane waits while `Ready` is missing, as it waits on `False`. The `READY`
column is empty during that time. `Ready False` with reason `Reconciling`
returns in the same release as the switch to `metav1.Condition`. A rollback
from that release lands on this one, which reads the status of `Ready`, not the
type of the last entry.

**The condition type is temporary.** Its fields match `metav1.Condition`, so a
later release can switch to that type and to the apimachinery functions
`meta.SetStatusCondition` and `meta.FindStatusCondition` with no change to
stored objects. The switch waits until no supported rollback target writes
conditions without a `reason`.

**The shape of `status.conditions` and the `kubectl get` columns change.** A
reader of the history, of the `STATUS` column or of `MasterUnknown` must move to
the new conditions. The `Waiting to replace` lines log once for each change, at
Warn, and each pass at Debug.

## Date

2026-12-09
