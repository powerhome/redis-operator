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
- THEN the master takes writes again and keeps serving, and the operator names
  each replica that is behind, with how far behind it is

- GIVEN every replica taking its first copy of the dataset
- WHEN the operator would replace the master
- THEN nothing is paused, because Sentinel promotes no replica in that state

- GIVEN a master with no replica attached
- WHEN the operator would replace it
- THEN it is left serving, because no replica can hold its writes

- GIVEN every Sentinel refusing to promote a replica
- WHEN the operator would replace the master
- THEN the master takes writes again and keeps serving, and the operator says
  what each Sentinel answered

- GIVEN a Sentinel already promoting a replica of that master
- WHEN the operator asks it to promote one
- THEN the pod is not deleted and writes stay paused until the window expires,
  and no other Sentinel is asked

- GIVEN a Sentinel that never answers the request to promote a replica
- WHEN no other Sentinel accepts that request either
- THEN the pod is not deleted and writes stay paused until the window expires,
  because a Sentinel that did not answer may have accepted it

- GIVEN a Sentinel that promoted a replica
- WHEN the paused master still reports the master role
- THEN the operator makes it a replica of the promoted instance rather than
  waiting for Sentinel to demote it, and the roll carries on

- GIVEN a promotion the operator reads only after the pause has expired
- WHEN the master is taking writes again
- THEN it is left as it is, because making it a replica would discard the writes
  it answered in between

- GIVEN a master that keeps the master role after a Sentinel took the failover
- WHEN no Sentinel monitors another instance that holds the role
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
holding answers for them was told they were durable. - **Sentinel elects, and
the operator does not choose.** ADR-001 settles that. - **Sentinel promotes on
replication offset.** It selects among replicas it has not flagged down or
disconnected, by priority first and offset second. - **A Sentinel asked for a
failover carries it out alone.** `SENTINEL FAILOVER` needs no agreement from the
other Sentinels. The generated `shutdown.sh` preStop hook uses it, so the
project already depends on that. - **The departing pod asks for its own
promotion, slowly.** That preStop hook asks a Sentinel for the master's address,
through the Sentinel Service, so whichever Sentinel answers. Where that address
is the pod's own, it asks the same Sentinel to fail over and then sleeps 31
seconds. Measured on the local kind rig, the promotion that follows a pod
deletion landed 2 seconds after the delete in one roll and 10 seconds after it
in another, and the pod went on answering writes until it landed. - **A paused
master cannot take the demotion Sentinel sends it.** Sentinel puts its hello
`PUBLISH` on the same connection it issues commands on, and `CLIENT PAUSE ...
WRITE` holds a `PUBLISH`, so everything queued behind it waits with it. The
`REPLICAOF` that demotes the old master is in that queue. Measured against redis
8.12 with one Sentinel and the shipped 40 second window: `SENTINEL FAILOVER` was
accepted at once. Sentinel logged `+switch-master` within about a second, and
then `+convert-to-slave`. The old master went on answering `role:master` until
the pause expired at 40.4 seconds. Sent by hand to an unpaused master, the same
command had it reporting `role:slave` in 24 milliseconds. So a paused master
reports the role it is losing for as long as it is paused. The operator cannot
learn of the promotion by asking it. - **`CLIENT PAUSE` in `WRITE` mode holds
more than writes.** Measured on the rig while a master was paused: a read
answered, `INFO replication` answered `role:master`, which is what HAProxy's
health check reads, and `WAIT` returned the full count of replicas. `PUBLISH`
does not answer, because Redis holds the commands that may reach a replica as
well as the ones that write. Measured against redis 8.12, a `PUBLISH` sent into
a 3 second pause was answered after 3 seconds, while `PING` and `INFO` answered
in milliseconds. Redis lifts the pause when its window expires. - **`CLIENT
PAUSE` in `WRITE` mode needs Redis 6.2.** The mode argument arrived in 6.2,
along with `CLIENT UNPAUSE`. An older Redis answers `ERR syntax error`, so the
handover refuses and the master keeps its old pod template until someone raises
the image. This project supports Redis 7 and higher. - **`WAIT` answers for the
connection that calls it.** It waits for the replicas to reach the calling
connection's own write offset. A connection that has written nothing carries
offset zero, so `WAIT` is answered at once with the count of replicas attached,
whatever those replicas hold. Measured against redis 8.12 with a replica stopped
at offset 0 and its master at 5054: `WAIT 1 2000` answered 1, in 20
milliseconds. The operator writes nothing, so `WAIT` tells it nothing. - **A
paused master looks unreachable to its Sentinels.** Their `PING` queues behind
the held `PUBLISH` on the same connection. A pause longer than
`down-after-milliseconds` therefore has them declare the master down. Measured
against redis 8.12: `+sdown` for the paused instance. The spec default is 5000
milliseconds and the drain allowance is 2000, so the shipped settings leave
room. A `RedisFailover` that lowers it near the drain allowance can have the
Sentinels start a failover of their own while the operator is still draining.
The examples in `docs/README.md` show 2000. - **A replica refuses a write.** The
old master answers `-READONLY` from the moment Sentinel demotes it, so no client
can be told a write is durable after that. - **A client sees a paused write as a
slow write.** It is answered when the pause lifts, or it fails with the client's
own read timeout, which for a Rails application on `redis-client` is one second
by default.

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

**The drain compares replication offsets.** The master is paused, so its offset
stands still apart from the keepalives it sends its replicas. A replica whose
acknowledged offset reaches the master's therefore holds every write the master
answered, and it stays level. One `INFO replication` reply carries both numbers,
so they describe one moment, and the drain reads again every 50 milliseconds
until they agree.

`WAIT` reads as the command for this job and is not, for the reason the
constraint above records. The rig measured no loss while the operator called it.
On a healthy link the pause and Sentinel's own promotion latency are enough to
produce that, because replication drains while both run. Neither covers a
replica that stalls with its connection still up, which is the case the offset
comparison closes.

Measured on the rig with a client writing 200 kilobytes per write: when the roll
reached the master, its replicas were 47.6 and 32.0 megabytes behind it, a
second of replication apiece. They came level inside the two second allowance
and the promotion discarded nothing. The heavy client had one write refused out
of 97,263, and the client writing every 200 milliseconds had two timeouts across
one second. Where a gap outlasts that allowance the handover refuses, and the
roll stops at the master until the next pass.

Measured against redis 8.12, driving the operator's own handover at a master
with two replicas on loopback. Where both replicas were level, the drain
returned in 1 millisecond, on its first comparison. Where one was 2.4 megabytes
behind and released part way through, it returned in 616 milliseconds, once both
had acknowledged. Where one stayed frozen, reporting
`state=online,offset=2479044` against a master at 3305365, it refused after
2.011 seconds and named `127.0.0.1:7001 (826321 bytes behind)`. `WAIT 2 2000`
against that same pair answered 2, in 12 milliseconds. Where one reported
`state=wait_bgsave,offset=0` and the other was level, it returned in 1
millisecond.

**A master reports the offset its replica last acknowledged, not the offset it
last sent.** A replica sends `REPLCONF ACK` once a second. A replica with a
healthy link therefore reads behind its master by up to a second of writes. The
drain then waits for the next acknowledgement, not for replication. Measured on
the loopback pair: a replica 2.4 megabytes behind came level 616 milliseconds
after the pause. The data itself crossed loopback in less than that. What the
drain costs under load is an acknowledgement round. A write load a replica
cannot acknowledge inside the two second allowance holds the master back
instead.

**Every attached replica has to acknowledge, not just one.** One acknowledgement
is enough on Sentinel's own selection rules, since it takes the highest offset
among the replicas it can promote. That reasoning holds only while the offsets it
reads are the ones the operator measured, and Sentinel reads them on its own
schedule. Asking for all of them costs nothing when replication is healthy,
because the first comparison already finds them level.

**The offsets are read before the pause as well as after it.** The read before
decides whether to pause at all, and leaves a master unpaused where the handover
would then refuse. That covers a master with no replica attached, and one whose
replicas Sentinel could not promote. The read after the pause is the one that
decides whether the replicas hold the master's writes. The read before it says
only what was true while the master was still answering. A replica that attaches
in between is either still taking its first copy, which Sentinel rejects, or
caught up to the offset the pause froze.

**A replica taking its first copy of the dataset is not waited for.** It holds
none of the master's stream, so waiting would hold the master back for as long
as the copy takes. No wait can make it hold those writes. Such a replica
reports offset 0. A master that has answered nothing holds the same offset, so
the two read alike. The state Redis reports for the replica is what tells them
apart.

Sentinel will promote such a replica, which rules out resting the exemption on
Sentinel declining to. Measured against redis 8.12: a master holding one key,
one replica in `wait_bgsave` reported by Sentinel as `master-link-status err`,
and `SENTINEL FAILOVER` selected and promoted it. The promoted instance held an
empty dataset.

What keeps that from happening is Sentinel's own ranking, which takes the
highest replication offset among the replicas it considers. A replica taking a
first copy reports an offset near zero, so a replica that is level outranks it.
The operator depends on that ranking, not on a refusal. Where every replica is
taking a first copy the handover refuses before pausing anything, because the
ranking then has nothing to prefer.

**A refusal before the failover leaves the master serving and taking writes.**
Nothing has been asked of Sentinel yet, so no promotion is under way and the
master is the only instance that holds the role. The pod stays, so it has to go
on answering clients, and the pass that would have replaced it has given up
until the next one. This is CIR-008's direction of failure: a stalled upgrade
that says so every thirty seconds, rather than a replacement whose cost to a
client is unknown.

**A Sentinel's reply is what says whether the failover was accepted.** Sentinel
answers `SENTINEL FAILOVER` once it has accepted the failover. Measured against
redis 8.12: a second request, sent after the first had been answered, was
refused with `INPROG Failover already in progress`. By the time the reply is on
the wire, the failover is under way.

A reply refusing the failover therefore leaves nothing in motion. The next
Sentinel is still worth asking, because the refusal may be one only that
Sentinel makes. `INPROG` is the refusal that means the opposite. That Sentinel
is doing what the handover asked for, so the handover reports a promotion under
way and asks no one else.

A request that went unanswered says neither thing. A dial that failed, a read
that timed out and an answer lost on the way back read the same from here. The
last of those is a promotion already under way. Where no Sentinel accepts and
one was never heard from, the handover reports a promotion that may be under
way. Being wrong about that costs one pause window of refused writes, which
Redis lifts by itself. The other reading costs every write the master answers
until the demotion lands.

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

**The promotion is read from the Sentinels, not from the master.** The master is
paused, and a paused master cannot take the demotion. Asking it whether it still
holds the role therefore measures the pause, not the promotion. The operator
asks the Sentinels which instance they monitor in its place, and makes the
master a replica of that instance itself. ADR-001 keeps the choice of replica
with Sentinel, and this records the choice Sentinel made rather than making one.

Waiting for the master to report the role first, and reading the Sentinels only
once that wait failed, spends the whole step-down allowance. It spends it on an
answer that cannot arrive. For those seconds the paused master and the promoted
replica both answer `role:master`, which is what HAProxy's health check reads.
Its backend is `balance first`, so a client can be sent to the paused instance
and have its writes held there. The master still loses no acknowledged write,
since it is paused throughout. What it costs is the time and the stall.

**A master that does not answer has not stepped down.** The step-down wait asks
again until its deadline. One reset connection is not evidence that the
promotion failed, and giving up on it abandons a promotion that is still under
way.

**The pause bounds every step inside it.** The drain reports the moment Redis
lifts the pause, and the wait for a replica to hold the role stops there.
Arithmetic over the four timings would say the same thing while the defaults
hold, and nothing about a caller that sets its own.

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

**A promotion the master has not acted on is recorded rather than left
standing.** A paused master has not acted on any promotion, so this is every
handover rather than an exception. Measured on the rig: a Sentinel accepted the
failover, promoted a replica, and did not demote the master, which left two
instances holding the role. The operator's own refusal would leave it that way.
`GetNumberMasters` fails closed on more than one master, so a person would have
to repair it. Where the Sentinels monitor another instance and that instance
holds the master role, the operator makes the paused master its replica. That is
recording what Sentinel decided, which ADR-001 allows it, and the paused master
cannot have answered a write in the meantime. Where no Sentinel monitors
anything else, nothing was promoted, and the refusal stands with the writes
still paused.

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
