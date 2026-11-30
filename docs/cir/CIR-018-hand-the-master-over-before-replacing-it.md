# CIR-018: Hand the master over before replacing it

## Intent

Stop a rolling replacement discarding writes the master already answered.

## Behavior

- GIVEN a `RedisFailover` of more than one Redis whose master runs an old pod
  template
- WHEN the operator reaches the master in its rolling update
- THEN the master stops taking writes, its replicas acknowledge every write it
  answered, a Sentinel promotes one of them, and the pod is deleted only once
  the old master reports itself a replica

- GIVEN a client holding an answer that says its write is durable
- WHEN that roll promotes a replica
- THEN the write is on the new master

- GIVEN a replica that does not acknowledge in time
- WHEN the operator would replace the master
- THEN the master takes writes again and keeps serving, and the operator says
  how many of how many replicas hold its writes

- GIVEN a master with no replica attached
- WHEN the operator would replace it
- THEN it is left serving, because no replica can hold its writes

- GIVEN every Sentinel refusing to promote a replica
- WHEN the operator would replace the master
- THEN the master takes writes again and keeps serving, and the operator says
  what each Sentinel answered

- GIVEN a master that keeps the master role after a Sentinel took the failover
- WHEN the Sentinels monitor another instance that holds the master role
- THEN the operator makes the paused master a replica of it, and the roll carries
  on

- GIVEN a master that keeps the master role after a Sentinel took the failover
- WHEN the Sentinels still monitor that master
- THEN the pod is not deleted, writes stay paused until the window expires, and
  the pass ends without pointing the Sentinels at the paused master

- GIVEN a master that does not say whether it still holds the master role
- WHEN a Sentinel has taken the failover
- THEN the operator asks again until the step-down wait ends, rather than
  concluding from one failed answer

- GIVEN a `RedisFailover` whose master the operator cannot name
- WHEN the operator would replace it
- THEN it is left serving

- GIVEN a `RedisFailover` running one Redis
- WHEN its only pod runs an old pod template
- THEN nothing is paused and nothing is promoted, and the pod is replaced as
  before

- GIVEN a `RedisFailover` replicating from `bootstrapNode.host`
- WHEN its pods are replaced
- THEN nothing is paused and nothing is promoted, because such a
  `RedisFailover` takes no writes of its own

- GIVEN a replica running an old pod template
- WHEN the operator replaces it
- THEN nothing is paused, because a write a replica has not taken is a write
  nobody answered

- GIVEN a client writing while the master is paused
- WHEN its own read timeout expires first
- THEN it sees a timeout rather than an answer, and the write did not happen.
  Measured on the rig: 10 writes of 1015 timed out, across 10 seconds

- GIVEN an operator that stops between the pause and the delete
- WHEN the pause window expires
- THEN the master takes writes again without the operator doing anything

## Constraints

- **Replication is asynchronous.** The master answers a write once it holds it,
  not once a replica holds it. The gap between `master_repl_offset` and a
  replica's `offset` is the set of writes a promotion discards, and the client
  holding answers for them was told they were durable.
- **Sentinel elects, and the operator does not choose.** ADR-001 settles that.
- **Sentinel promotes on replication offset.** It selects among replicas it has
  not flagged down or disconnected, by priority first and offset second.
- **A Sentinel asked for a failover carries it out alone.** `SENTINEL FAILOVER`
  needs no agreement from the other Sentinels. The generated `shutdown.sh`
  preStop hook uses it, so the project already depends on that.
- **The departing pod asks for its own promotion, slowly.** That preStop hook
  asks a Sentinel for the master's address, through the Sentinel Service, so
  whichever Sentinel answers. Where that address is the pod's own, it asks the
  same Sentinel to fail over and then sleeps 31 seconds. Measured on the local
  kind rig, the promotion that follows a pod deletion landed 2 seconds after the
  delete in one roll and 10 seconds after it in another, and the pod went on
  answering writes until it landed.
- **A Sentinel asked to fail over switches quickly and demotes the old master
  when it gets round to it.** Measured on the rig, `SENTINEL FAILOVER` sent by
  hand to a healthy `RedisFailover` had the old master reporting `role:slave`
  in 24 milliseconds. In two operator runs the old master still held the role 5 and 15
  seconds later, while the Sentinels already monitored the promoted replica.
  Sentinel reconfigures a known instance on its own refresh, so how long that
  takes is not something the caller can read off the command.
- **`CLIENT PAUSE` in `WRITE` mode leaves everything else working.** Measured on
  the rig while a master was paused: a read answered, `INFO replication` answered
  `role:master`, which is what HAProxy's health check reads, and `WAIT` returned
    the full count of replicas. Redis lifts the pause when its window expires.
- **`CLIENT PAUSE` in `WRITE` mode needs Redis 6.2.** The mode argument arrived
  in 6.2, along with `CLIENT UNPAUSE`. An older Redis answers `ERR syntax
  error`, so the handover refuses and the master keeps its old pod template
  until someone raises the image. This project supports Redis 7 and higher.
- **A replica refuses a write.** The old master answers `-READONLY` from the
  moment Sentinel demotes it, so no client can be told a write is durable after
  that.
- **A client sees a paused write as a slow write.** It is answered when the pause
  lifts, or it fails with the client's own read timeout, which for a Rails
  application on `redis-client` is one second by default.

## Decisions

**The master is handed over, rather than deleted and mourned.** Measured on the
rig, three Redis and three Sentinels behind HAProxy with two clients writing
`INCR` every 200 milliseconds: the old shape discarded 18 acknowledged writes
and returned no error for any of them, and this one discarded none across 1015
writes on the HAProxy path and 959 on the master Service path. The acknowledged
sequence runs straight through the promotion, 18556 then 18557, where before it
went backwards.

Deleting the pod and letting its preStop ask for the promotion was the shape
this replaced, and the measurement above is why it cannot stand: between the delete and the
promotion the pod is still the master and still answering writes, and every write
it answers in that time is discarded. Pausing writes over that window would mean
a pause long enough to cover a 31 second sleep. Asking for the promotion
directly makes the window milliseconds instead, and the confirmation that the old
master has stepped down is what the delete waits on.

**The pause is what makes the acknowledgement mean anything.** An offset
comparison answers the question at the moment it is asked, and writes keep
arriving between that answer and the promotion. With writes paused the master's
offset stops moving, so a replica that has caught up stays caught up.

**Sentinel still chooses which replica is promoted.** Redis has a command for
exactly this job, `FAILOVER TO <host> <port>`, which pauses writes, waits for the
replica to reach the master's offset and demotes the master. It also makes the
operator pick the replica, which ADR-001 reserves for Sentinel, and it leaves
Sentinel monitoring a master that reports `role:slave`, which Sentinel treats as
unreachable. `SENTINEL FAILOVER` asks for the same outcome and leaves the choice
where it belongs.

**The drain closes a gap of any size.** Measured on the rig with a client writing
200 kilobytes per write: when the roll reached the master, its replicas were 47.6
and 32.0 megabytes behind it, a second of replication apiece. The `WAIT` brought
them level inside its two second allowance and the promotion discarded nothing.
The heavy client had one write refused out of 97,263, and the client writing
every 200 milliseconds had two timeouts across one second.

**Every attached replica has to acknowledge, not just one.** One acknowledgement
is enough on Sentinel's own selection rules, since it takes the highest offset
among the replicas it can promote. That reasoning holds only while the offsets it
reads are the ones the operator measured, and Sentinel reads them on its own
schedule. Asking for all of them costs nothing when replication is healthy,
because `WAIT` returns as soon as they answer.

**The replica count is read before the pause.** The count decides how many
acknowledgements `WAIT` demands. Reading it first leaves a master unpaused where
the handover then refuses, which is the case of no replica attached. The count
covers the replicas attached to the master. Sentinel promotes from that same
set, because it rejects a replica whose link to the master has been down. A
replica that attaches between the count and the pause is either still syncing,
which Sentinel rejects, or caught up to the frozen offset.

**A refusal before the failover leaves the master serving and taking writes.**
Nothing has been asked of Sentinel yet, so no promotion is under way and the
master is the only instance that holds the role. The pod stays, so it has to go
on answering clients, and the pass that would have replaced it has given up
until the next one. This is CIR-008's direction of failure: a stalled upgrade
that says so every thirty seconds, rather than a replacement whose cost to a
client is unknown.

**A failure after a Sentinel took the failover leaves the master paused and ends
the pass.** Resuming writes there hands a client a master that Sentinel is part
way through demoting, and every write it answers is then discarded. Writes stay
paused instead. The pause carries its own window, so Redis lifts it without the
operator, and the master answers reads throughout. Ending the pass matters as
much as the pause. The monitor repair that follows a pass reads the master the
pass began with. It would point the Sentinels back at the paused master, and a
Sentinel that monitors an instance does not demote it. Left alone, the Sentinel
that ran the failover demotes the master on its next refresh, and nothing needs
repair.

**A master that does not answer has not stepped down.** The step-down wait asks
again until its deadline. One reset connection is not evidence that the
promotion failed, and giving up on it abandons a promotion that is still under
way.

**The pause bounds every step inside it.** The drain reports the moment Redis
lifts the pause, and both the step-down wait and the record of a promotion the
master ignored stop there. Arithmetic over the four timings would say the same
thing while the defaults hold, and nothing about a caller that sets its own.

**A master held back is a metric, not only a log line.** A refusal says so
every pass in the operator's log, which is not where a RedisFailover's owner
looks. The `MASTER_HELD_BACK_FROM_REPLACEMENT` indicator counts each pass as
held back or not, so a roll that stops at the master keeps raising the
unhealthy count. CIR-008's own gate counts against the same indicator,
because a reader needs one answer to the question rather than one per reason.

**A master the operator cannot name is not replaced at all.** `GetMasterIP`
answers with an address only where exactly one Redis reports the master role.
Where it cannot, the operator has either lost sight of the `RedisFailover` or
found two masters. Deleting a pod on that picture is the write loss this record exists to
stop, carried out on the one topology ADR-001 rule 1 says it must not act on.

**A promotion the master ignores is recorded rather than left standing.**
Measured on the rig: a Sentinel accepted the failover, promoted a replica, and
did not demote the master, which left two instances holding the role. The
operator's own refusal would leave it that way, and `GetNumberMasters` fails
closed on more than one master, so a person would have to repair it. Where the
Sentinels monitor another instance and that instance holds the master role, the
operator makes the paused master its replica. That is recording what Sentinel
decided, which ADR-001 allows it, and the paused master cannot have answered a
write in the meantime. Where no Sentinel monitors anything else, nothing was
promoted, and the refusal stands.

**Every Sentinel is asked about the promotion, not the first one that answers.**
A Sentinel that still names the paused master says nothing about what the others
hold. Measured on the rig, one Sentinel kept the old address while the other two
had already switched to the promoted replica, and stopping at that first answer
left the `RedisFailover` with two masters until a person repaired it. The reply that
decides the question is the one naming something else.

**The pause outlives the operator's part in it.** `CLIENT PAUSE` carries its own
window, and Redis lifts the pause when the window expires. An operator that stops
between the pause and the delete therefore costs the `RedisFailover` the rest
of the window and nothing after it, and nothing has to notice it stopped. The window
covers the acknowledgement wait and the step-down wait with room to spare.

**The deleted pod is a replica by the time it goes.** Its preStop hook asks a
Sentinel for the master's address and reads the promoted replica's. So it asks
for no failover and does not sleep its 31 seconds. Measured on the rig, the
replacement pod was running two seconds after the delete. The roll as a whole
takes about as long, because the operator replaces one pod per reconcile and
that pacing dominates.

A Sentinel that has not yet learned of the promotion still names the pod being
deleted. The hook reaches whichever Sentinel the Service sends it to. It can
therefore ask that one to fail over a master that is already a replica. Nothing
was measured taking that path. The `sleep 31` it would run outlives the 30 second
grace period, so the pod is killed before it ends.

## Date

2026-11-20
