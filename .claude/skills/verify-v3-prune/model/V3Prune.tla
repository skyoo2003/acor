------------------------------ MODULE V3Prune ------------------------------
(***************************************************************************)
(* Prune, write and snapshot protocol of pkg/acor V3 dictionaries.         *)
(*                                                                         *)
(* One action = one Redis script or command, so one atomic step on one     *)
(* node. The comment above each action names the Go function it stands     *)
(* for. A process may stop between any two actions, for any time or        *)
(* forever: that is a crash, a GC pause or a slow network.                 *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS
  Ops,     \* write operations (Replace/AddMany/RemoveMany/Reshard), 1..n in the
           \* order they start; operation o prepares generation o. Generation 0
           \* is active at the start.
  Prunes,  \* calls to Prune, 1..n in the order they start. Every start adds one
           \* to the fence, so call p holds token p.
  Chunks,  \* chunk hashes. Equal content has an equal hash, so it is one key.
  Starts,  \* layouts of generation 0: TRUE = sharded, FALSE = legacy
  Readers, \* TRUE: one Snapshot call takes part
  Late,    \* TRUE: one prune script that go-redis gave up on and retried may
           \* still run on Redis later
  Break    \* "none", or the name of one guard to remove (see run.sh)

VARIABLES
  \* --- Redis, global node (prefix "{acor-v3-H}:") ---
  active,      \* key active
  store,       \* gen:<g> records, and chunk:<h> of the legacy layout
  maint,       \* key maintenance: prune token, 0 = absent
  fence,       \* key fence
  writers,     \* unexpired members of zset writers
  \* --- Redis, one shard node (prefix "{acor-v3-H-shard-N}:") ---
  sstore,      \* manifest:<id> and chunk:<h>
  smaint, swriters,
  sfence,      \* key fence, counted in half steps: token t is 2t, "t.5" is 2t + 1
  shardLast,   \* TRUE: shard maintenance was granted after the global key was
               \* last set or renewed, so it may outlive the global key
  late,        \* scripts that Redis may still run after go-redis gave up
  lateUsed,
  \* --- clients ---
  plan,        \* contents of each generation record
  wpc, base, seen, todo,          \* write operations
  reader, pinned,                 \* one Snapshot
  ppc, scan, refs, dead            \* prunes

global  == <<active, store, maint, fence, writers>>
shard   == <<sstore, smaint, sfence, swriters>>
lateV   == <<late, lateUsed>>
writeV  == <<plan, wpc, base, seen, todo>>
readV   == <<reader, pinned>>
pruneV  == <<ppc, scan, refs, dead>>
vars    == <<global, shard, shardLast, lateV, writeV, readV, pruneV>>

Gens     == {0} \cup Ops
GenRec(g) == <<"gen", g>>
Man(m)    == <<"manifest", m>>
Chunk(c)  == <<"chunk", c>>
On(b)     == Break # b

\* What a generation record points to. man names the shard manifest. An empty
\* dictionary is left out: it has no chunk to lose.
Plans == [sharded: BOOLEAN, man: Gens, chunks: SUBSET Chunks \ {{}}]

ShardRefs(p)  == IF p.sharded THEN {Man(p.man)} \cup {Chunk(c) : c \in p.chunks} ELSE {}
GlobalRefs(p) == IF p.sharded THEN {} ELSE {Chunk(c) : c \in p.chunks}

(***************************************************************************)
(* THE PROPERTY. A dictionary version that is active, or that a live       *)
(* snapshot lease pins, still has every record it needs.                   *)
(***************************************************************************)
Complete(g) == /\ GenRec(g) \in store
               /\ GlobalRefs(plan[g]) \subseteq store
               /\ ShardRefs(plan[g]) \subseteq sstore

ActiveComplete == Complete(active)
PinnedComplete == reader = "leased" => Complete(pinned)

-----------------------------------------------------------------------------
Init ==
  \E sh \in Starts :
    LET p0 == [sharded |-> sh, man |-> 0, chunks |-> {CHOOSE c \in Chunks : TRUE}] IN
    /\ plan = [g \in Gens |-> p0]
    /\ active = 0
    /\ store = {GenRec(0)} \cup GlobalRefs(p0)
    /\ sstore = ShardRefs(p0)
    /\ maint = 0 /\ fence = 0 /\ writers = {}
    /\ smaint = 0 /\ sfence = 0 /\ swriters = {} /\ shardLast = FALSE
    /\ late = {} /\ lateUsed = FALSE
    /\ wpc = [o \in Ops |-> "idle"] /\ base = [o \in Ops |-> 0]
    /\ seen = [o \in Ops |-> 0] /\ todo = [o \in Ops |-> {}]
    /\ reader = "idle" /\ pinned = 0
    /\ ppc = [p \in Prunes |-> "idle"]
    /\ scan = [p \in Prunes |-> {}]
    /\ refs = [p \in Prunes |-> {}] /\ dead = [p \in Prunes |-> {}]

-----------------------------------------------------------------------------
(* TIME. Leases and maintenance keys can run out at any moment. An expired *)
(* lease never comes back: v3Lease.renew refuses it. Renewal in time is    *)
(* the case where the Expire action does not happen yet. v3Lease.close and *)
(* the release of shard maintenance have the same effect as expiry, so     *)
(* they have no action of their own.                                       *)

WriterLeaseExpires(o) ==
  /\ o \in writers
  /\ writers' = writers \ {o}
  /\ UNCHANGED <<active, store, maint, fence, shard, shardLast, lateV, writeV, readV, pruneV>>

\* The shard compares the mirrored deadline with its own clock, so it may
\* expire before or after the global one. No clock agreement is assumed.
ShardLeaseExpires(o) ==
  /\ o \in swriters
  /\ swriters' = swriters \ {o}
  /\ UNCHANGED <<global, sstore, smaint, sfence, shardLast, lateV, writeV, readV, pruneV>>

SnapshotLeaseExpires ==
  /\ reader = "leased"
  /\ reader' = "done" /\ pinned' = 0
  /\ UNCHANGED <<global, shard, shardLast, lateV, writeV, pruneV>>

\* Both keys get v3MaintenanceTTL, so the one set last runs out last.
GlobalMaintenanceExpires ==
  /\ maint # 0
  /\ smaint # 0 => shardLast
  /\ maint' = 0
  /\ UNCHANGED <<active, store, fence, writers, shard, shardLast, lateV, writeV, readV, pruneV>>

ShardMaintenanceExpires ==
  /\ smaint # 0
  /\ smaint' = 0
  /\ UNCHANGED <<global, sstore, sfence, swriters, shardLast, lateV, writeV, readV, pruneV>>

-----------------------------------------------------------------------------
(* SNAPSHOT. acquire(writer=false).                                       *)
SnapshotAcquire ==
  /\ Readers /\ reader = "idle" /\ maint = 0
  /\ reader' = "leased" /\ pinned' = active
  /\ UNCHANGED <<global, shard, shardLast, lateV, writeV, pruneV>>

-----------------------------------------------------------------------------
(* WRITES. change / Reshard -> prepareCommit -> stageAll -> commit.        *)

\* What an operation may turn generation b into.
Next1(o, b) ==
  {p \in Plans :
     \/ /\ p.man = o /\ p.sharded                     \* this shard rewritten, or Reshard
        /\ (plan[b].sharded => p.chunks # plan[b].chunks)
     \/ p.sharded /\ p = plan[b]                      \* only another shard changed: ID reused
     \/ /\ ~p.sharded /\ p.man = o
        /\ (~plan[b].sharded => p.chunks # plan[b].chunks)}

\* change stages only buckets that changed; the rest are reused without a write.
\* A layout change (reshardBuckets) stages everything again.
ToStage(o, b, p) ==
  IF p = plan[b] THEN {}
  ELSE LET same == IF p.sharded = plan[b].sharded THEN plan[b].chunks ELSE {} IN
       {Chunk(c) : c \in p.chunks \ same} \cup (IF p.sharded THEN {Man(o)} ELSE {})

\* acquire(writer=true). The choice of the new contents is local work.
WriterAcquire(o) ==
  /\ wpc[o] = "idle" /\ maint = 0
  /\ \A q \in Ops : q < o => wpc[q] # "idle"
  /\ writers' = writers \cup {o}
  /\ base' = [base EXCEPT ![o] = active]
  /\ \E p \in Next1(o, active) :
       /\ plan' = [plan EXCEPT ![o] = p]
       /\ todo' = [todo EXCEPT ![o] = ToStage(o, active, p)]
  /\ wpc' = [wpc EXCEPT ![o] = "stage"]
  /\ UNCHANGED <<active, store, maint, fence, shard, shardLast, lateV, seen, readV, pruneV>>

\* mirrorWriter, script "deadline" on the global node.
MirrorRead(o) ==
  /\ wpc[o] = "stage" /\ plan[o].sharded /\ todo[o] # {} /\ o \notin swriters
  /\ maint = 0 /\ o \in writers
  /\ seen' = [seen EXCEPT ![o] = fence]
  /\ wpc' = [wpc EXCEPT ![o] = "mirror"]
  /\ UNCHANGED <<global, shard, shardLast, lateV, plan, base, todo, readV, pruneV>>

\* mirrorWriter, script "mirror" on the shard node. The ".5" puts a writer above
\* every Prune that is over and below the next one.
WriterFence(o) == IF On("writer-outranks-old-prunes") THEN 2 * seen[o] + 1 ELSE 2 * seen[o]
MirrorWrite(o) ==
  /\ wpc[o] = "mirror"
  /\ smaint = 0 /\ sfence <= WriterFence(o)
  /\ sfence' = WriterFence(o)
  /\ swriters' = swriters \cup {o}
  /\ wpc' = [wpc EXCEPT ![o] = "stage"]
  /\ seen' = [seen EXCEPT ![o] = 0]
  /\ UNCHANGED <<global, sstore, smaint, shardLast, lateV, plan, base, todo, readV, pruneV>>

\* v3StageScript for one chunk or shard manifest.
Stage(o) ==
  /\ wpc[o] = "stage"
  /\ \E x \in todo[o] :
       /\ x[1] = "manifest" => todo[o] = {x}   \* v3NextManifest appends it last
       /\ todo' = [todo EXCEPT ![o] = @ \ {x}]
       /\ IF plan[o].sharded
          THEN /\ smaint = 0 /\ o \in swriters
               /\ sstore' = sstore \cup {x} /\ UNCHANGED store
          ELSE /\ maint = 0 /\ o \in writers
               /\ store' = store \cup {x} /\ UNCHANGED sstore
  /\ UNCHANGED <<active, maint, fence, writers, smaint, sfence, swriters, shardLast, lateV,
                 plan, wpc, base, seen, readV, pruneV>>

\* v3StageScript for the generation record, after everything it points to.
StageGeneration(o) ==
  /\ wpc[o] = "stage" /\ todo[o] = {}
  /\ maint = 0 /\ o \in writers
  /\ store' = store \cup {GenRec(o)}
  /\ wpc' = [wpc EXCEPT ![o] = "commit"]
  /\ UNCHANGED <<active, maint, fence, writers, shard, shardLast, lateV,
                 plan, base, seen, todo, readV, pruneV>>

\* v3CommitScript.
Commit(o) ==
  /\ wpc[o] = "commit"
  /\ On("commit-maintenance") => maint = 0
  /\ On("commit-lease") => o \in writers
  /\ active = base[o]
  /\ GenRec(o) \in store
  /\ active' = o
  /\ wpc' = [wpc EXCEPT ![o] = "done"] /\ base' = [base EXCEPT ![o] = 0]
  /\ UNCHANGED <<store, maint, fence, writers, shard, shardLast, lateV,
                 plan, seen, todo, readV, pruneV>>

-----------------------------------------------------------------------------
(* PRUNE. The 24 h retention rule is left out: it only keeps more.         *)

Goto(p, l) == ppc' = [ppc EXCEPT ![p] = l]
Clear(p)   == /\ scan' = [scan EXCEPT ![p] = {}]
              /\ refs' = [refs EXCEPT ![p] = {}]
              /\ dead' = [dead EXCEPT ![p] = {}]
\* Prune returns (done or refused) and runs its deferred releases.
Stop(p)    == Goto(p, "release") /\ Clear(p)

\* go-redis timed out, sent the script again, and Redis still has the first copy.
MayLinger(s) == \/ UNCHANGED lateV
                \/ Late /\ ~lateUsed /\ late' = {s} /\ lateUsed' = TRUE

\* Prune, script "acquire".
PruneAcquire(p) ==
  /\ ppc[p] = "idle" /\ fence = p - 1
  /\ maint = 0
  /\ On("prune-waits-for-writers") => writers = {}
  /\ fence' = p /\ maint' = p /\ shardLast' = FALSE
  /\ Goto(p, "active")
  /\ UNCHANGED <<active, store, writers, shard, lateV, writeV, readV, scan, refs, dead>>

\* pruneKeep: GET active, then ZRANGE leases, then ZRANGE generations.
ReadActive(p) ==
  /\ ppc[p] = "active"
  /\ scan' = [scan EXCEPT ![p] = {active}]
  /\ Goto(p, "leases")
  /\ UNCHANGED <<global, shard, shardLast, lateV, writeV, readV, refs, dead>>
ReadLeases(p) ==
  /\ ppc[p] = "leases"
  /\ scan' = [scan EXCEPT ![p] = @ \cup
       (IF reader = "leased" /\ On("keep-leased") THEN {pinned} ELSE {})]
  /\ Goto(p, "gens")
  /\ UNCHANGED <<global, shard, shardLast, lateV, writeV, readV, refs, dead>>
ReadGenerations(p) ==
  /\ ppc[p] = "gens"
  /\ dead' = [dead EXCEPT ![p] = {x \in store : x[1] = "gen" /\ x[2] \notin scan[p]}]
  /\ Goto(p, "refFence")
  /\ UNCHANGED <<global, shard, shardLast, lateV, writeV, readV, scan, refs>>

\* fence (v3FenceScript): renews the global key only while we still own it.
Fence(p, from, ok) ==
  /\ ppc[p] = from
  /\ IF maint = p
     THEN shardLast' = FALSE /\ Goto(p, ok) /\ UNCHANGED <<scan, refs, dead>>
     ELSE UNCHANGED shardLast /\ Stop(p)
  /\ UNCHANGED <<global, shard, lateV, writeV, readV>>

\* pruneReferences: fence, then read one kept generation. Its records never
\* change, so reading the generation and its shard manifests is one step here.
ReadReferences(p) ==
  /\ ppc[p] = "refRead"
  /\ \E g \in scan[p] :
       IF GenRec(g) \in store /\ (plan[g].sharded => Man(plan[g].man) \in sstore)
       THEN /\ refs' = [refs EXCEPT ![p] = @ \cup
                 {<<"global", x>> : x \in GlobalRefs(plan[g])} \cup
                 {<<"shard", x>> : x \in ShardRefs(plan[g])}]
            /\ scan' = [scan EXCEPT ![p] = @ \ {g}]
            /\ Goto(p, IF scan[p] = {g} THEN "listChunks" ELSE "refFence")
            /\ UNCHANGED dead
       ELSE Stop(p)
  /\ UNCHANGED <<global, shard, shardLast, lateV, writeV, readV>>

\* pruneCandidates on the global chunk registry.
ListChunks(p) ==
  /\ ppc[p] = "listChunks"
  /\ dead' = [dead EXCEPT ![p] = @ \cup
       {x \in store : x[1] = "chunk" /\ <<"global", x>> \notin refs[p]}]
  /\ Goto(p, "delFence")
  /\ UNCHANGED <<global, shard, shardLast, lateV, writeV, readV, scan, refs>>

\* One id per pruneDeleteAt batch. A real batch is several of these with
\* nothing in between, which TLC also explores. Chunks go first.
Pick(p, x) == x[1] # "chunk" => \A y \in dead[p] : y[1] # "chunk"

\* pruneDelete: after fence, the delete script on the global node.
DeleteGlobal(p) ==
  /\ ppc[p] = "del"
  /\ \E x \in dead[p] :
       /\ Pick(p, x)
       /\ IF maint = p \/ ~On("delete-token")
          THEN /\ store' = store \ {x}
               /\ dead' = [dead EXCEPT ![p] = @ \ {x}]
               /\ MayLinger([op |-> "delGlobal", tok |-> p, x |-> x])
               /\ Goto(p, "delFence")
               /\ UNCHANGED <<scan, refs>>
          ELSE Stop(p) /\ UNCHANGED <<store, lateV>>
  /\ UNCHANGED <<active, maint, fence, writers, shard, shardLast, writeV, readV>>

\* pruneShardFence, script "local".
CanGrant(t) == sfence <= 2 * t /\ smaint \in {0, t} /\ swriters = {}
ShardGrant(p, from, ok) ==
  /\ ppc[p] = from
  /\ IF CanGrant(p)
     THEN /\ sfence' = 2 * p /\ smaint' = p /\ shardLast' = TRUE
          /\ MayLinger([op |-> "grant", tok |-> p, x |-> <<"none", 0>>])
          /\ Goto(p, ok) /\ UNCHANGED <<scan, refs, dead>>
     ELSE Stop(p) /\ UNCHANGED <<sfence, smaint, shardLast, lateV>>
  /\ UNCHANGED <<global, sstore, swriters, writeV, readV>>

\* pruneShard: pruneCandidates on chunks, then on manifests.
ListShardChunks(p) ==
  /\ ppc[p] = "slistChunks"
  /\ dead' = [dead EXCEPT ![p] = {x \in sstore : x[1] = "chunk" /\ <<"shard", x>> \notin refs[p]}]
  /\ Goto(p, "slistManifests")
  /\ UNCHANGED <<global, shard, shardLast, lateV, writeV, readV, scan, refs>>
ListShardManifests(p) ==
  /\ ppc[p] = "slistManifests"
  /\ LET d == dead[p] \cup {x \in sstore : x[1] = "manifest" /\ <<"shard", x>> \notin refs[p]} IN
     IF d = {} THEN Stop(p)
     ELSE /\ dead' = [dead EXCEPT ![p] = d]
          /\ refs' = [refs EXCEPT ![p] = {}]     \* not read again
          /\ Goto(p, "sdelGrant") /\ UNCHANGED scan
  /\ UNCHANGED <<global, shard, shardLast, lateV, writeV, readV>>

\* pruneDeleteAt on the shard node, after pruneShardFence.
DeleteShard(p) ==
  /\ ppc[p] = "sdel"
  /\ \E x \in dead[p] :
       /\ Pick(p, x)
       /\ IF smaint = p \/ ~On("delete-token")
          THEN /\ sstore' = sstore \ {x}
               /\ MayLinger([op |-> "delShard", tok |-> p, x |-> x])
               /\ IF dead[p] = {x} THEN Stop(p)
                  ELSE /\ dead' = [dead EXCEPT ![p] = @ \ {x}]
                       /\ Goto(p, "sdelGrant") /\ UNCHANGED <<scan, refs>>
          ELSE Stop(p) /\ UNCHANGED <<sstore, lateV>>
  /\ UNCHANGED <<global, smaint, sfence, swriters, shardLast, writeV, readV>>

\* Prune's deferred release script. The shard release runs before it but its
\* error is ignored, so the shard key may still be there.
ReleaseGlobal(p) ==
  /\ ppc[p] = "release"
  /\ maint' = IF maint = p THEN 0 ELSE maint
  /\ Goto(p, "done")
  /\ UNCHANGED <<active, store, fence, writers, shard, shardLast, lateV, writeV, readV, scan, refs, dead>>

\* The abandoned first copy of a retried script reaches Redis.
LateScriptRuns ==
  \E s \in late :
    /\ late' = {}
    /\ \/ /\ s.op = "delGlobal" /\ maint = s.tok
          /\ store' = store \ {s.x} /\ UNCHANGED <<sstore, smaint, sfence, shardLast>>
       \/ /\ s.op = "delShard" /\ smaint = s.tok
          /\ sstore' = sstore \ {s.x} /\ UNCHANGED <<store, smaint, sfence, shardLast>>
       \/ /\ s.op = "grant" /\ CanGrant(s.tok)
          /\ smaint' = s.tok /\ sfence' = 2 * s.tok /\ shardLast' = TRUE
          /\ UNCHANGED <<store, sstore>>
    /\ UNCHANGED <<active, maint, fence, writers, swriters, lateUsed, writeV, readV, pruneV>>

-----------------------------------------------------------------------------
\* The two halves of pruneShardFence: shard grant, then global renewal.
ShardFence(p, first, second, ok) == ShardGrant(p, first, second) \/ Fence(p, second, ok)

PruneStep(p) ==
  \/ PruneAcquire(p) \/ ReadActive(p) \/ ReadLeases(p) \/ ReadGenerations(p)
  \/ Fence(p, "refFence", "refRead") \/ ReadReferences(p) \/ ListChunks(p)
  \* With nothing left to delete, this fence is the one at the top of pruneShards.
  \/ Fence(p, "delFence", IF dead[p] = {} THEN "shardGrant" ELSE "del")
  \/ DeleteGlobal(p)
  \/ ShardFence(p, "shardGrant", "shardFence", "slistChunks")
  \/ ListShardChunks(p) \/ ListShardManifests(p)
  \/ ShardFence(p, "sdelGrant", "sdelFence", "sdel") \/ DeleteShard(p)
  \/ ReleaseGlobal(p)

WriteStep(o) ==
  \/ WriterAcquire(o) \/ MirrorRead(o) \/ MirrorWrite(o) \/ Stage(o)
  \/ StageGeneration(o) \/ Commit(o)

Next ==
  \/ \E o \in Ops : WriteStep(o) \/ WriterLeaseExpires(o) \/ ShardLeaseExpires(o)
  \/ SnapshotAcquire \/ SnapshotLeaseExpires
  \/ \E p \in Prunes : PruneStep(p)
  \/ GlobalMaintenanceExpires \/ ShardMaintenanceExpires
  \/ LateScriptRuns

Spec == Init /\ [][Next]_vars
=============================================================================
