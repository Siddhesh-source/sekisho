# Decisions

Newest last. A decision is never rewritten; a later one replaces it. "Owner" means that the owner decided or approved it.

### D-001 · The specification is the scope
2026-12-25 · Owner
All of [`DISTRIBUTED_RATE_LIMITER_V1.md`](DISTRIBUTED_RATE_LIMITER_V1.md) is required for v1. The smaller, staged draft before it is withdrawn.
**Cost:** no public version until everything is proven.

### D-002 · A service, not a package
2026-12-25 · Owner
Several products share one limiter and change limits without a release.
**Cost:** a network hop. For one product alone, a package would be enough.

### D-003 · One program with two roles
2026-12-25 · Proposed
**Options:** separate services for data and control plane; one program.
**Choice:** one program, run in either role. Same isolation at run time, one build.

### D-004 · Time comes from the backend
2026-12-25 · Proposed
**Options:** node clocks; backend clock.
**Choice:** backend. A wrong node clock must not change anyone's limit.
**Cost:** a jump of that clock matters ([`ALGORITHMS.md`](ALGORITHMS.md) §1).

### D-005 · Redis Cluster instead of our own sharding
2026-12-25 · Proposed
**Options:** place keys ourselves over plain servers; Redis Cluster.
**Choice:** Cluster. The specification requires it, and it moves keys with their contents.
**Cost:** atomic only within one slot, so policies name a partition.

### D-006 · PostgreSQL is the second backend and the strict one
2026-12-25 · Proposed
**Options:** `WAIT` on Redis; a consensus store such as etcd; PostgreSQL.
**Choice:** PostgreSQL. Redis itself says that `WAIT` is not enough. We need PostgreSQL for policies anyway, and its transactions span any keys.
**Cost:** much slower, and it refuses when it cannot be sure.

### D-007 · Atomic or compensated, never pretended
2026-12-25 · Proposed
A policy says which accounting it needs. Atomic policies that a cluster cannot run are refused on saving.
**Cost:** users must learn about partitions.

### D-008 · Fallback in the node and in the SDK
2026-12-25 · Proposed
**Options:** only in the SDK; in both.
**Choice:** both, with one rule: the node covers a lost backend, the SDK covers lost nodes. Envoy has no SDK, so the node must be able to do it.
**Cost:** shares must add up over both.

### D-009 · Checks are repeated only with a request ID
2026-12-25 · Proposed
At most once, within the same deadline.
**Cost:** a stored answer for 60 seconds for each such request.

### D-010 · The leaky bucket polices
2026-12-25 · Proposed
Shaping would hold other people's requests in our memory. The specification allows either.

### D-011 · A refusal is a successful answer
2026-12-25 · Proposed
`200` with `allowed: false`. Only the middleware speaks `429`.

### D-012 · Targets and evidence are checked by a program
2026-12-25 · Proposed
**Options:** a review checklist; a program in CI.
**Choice:** `repocheck`. A ticket cannot be marked Done while one of its requirements lacks evidence or one of its targets lacks a passing result.
**Cost:** it proves that evidence exists and that numbers pass, not that the evidence is good. Review does that.

### D-013 · Documents and targets are approved
2026-12-25 · Owner
Approves D-003 to D-012 and every target in [`bench/targets.json`](../bench/targets.json).

### D-014 · Everything on AWS fits the free tier
2026-12-25 · Owner
**Rule:** nothing in this project may cause a charge on AWS. Work that needs more runs on the development machine.

| Consequence | Why |
|---|---|
| Kubernetes runs in kind, not EKS | The EKS control plane costs [$0.10 an hour](https://aws.amazon.com/eks/pricing/), about $73 a month |
| Hosted demo: one small server with containers | A free plan ends [after 6 months or when its credit is used](https://docs.aws.amazon.com/awsaccountbilling/latest/aboutv2/free-tier-plans.html), and the account is then suspended |
| Benchmarks and the soak run locally | A small shared server measures AWS's limits, not ours |
| Regions are simulated, until a check on the account shows that two are free | AWS lists several regions as an [advanced feature](https://aws.amazon.com/free/free-tier-faqs/); the free plan may not allow it |

**Cost:** v1 may ship with the words "several regions were tested in simulation only". The specification (§8.5) allows that test, but not a claim of real regional readiness.
**Before anything is created on AWS:** the owner confirms the account's plan, and a budget alarm exists.

### D-015 · Dependencies for tests with real backends
2026-12-25 · Approved with T1
| Module | For | Instead of |
|---|---|---|
| `testcontainers-go` | Real servers in tests. The specification names it | Calling the `docker` command and cleaning up ourselves |
| `go-redis` | Redis and its cluster. The official client | Our own protocol code |
| `pgx` | PostgreSQL. Widely used and maintained | `lib/pq`, which recommends pgx |

The proxy that slows and cuts connections is [Toxiproxy](https://github.com/Shopify/toxiproxy), run as a container and used over its HTTP interface, so it adds no module.

### D-016 · Our own load rig
2026-12-25 · Approved with T1
**Options:** k6; our own.
**Choice:** our own, about 200 lines. It checks every admission against the bound during the run, which k6 cannot do without an extension. k6 stays useful as a second opinion.
**Cost:** we must prove the rig itself: B01, and the test with a server that stops.

### D-017 · The first B01 result was discarded
2026-12-25
**What happened:** three runs at 33,000 requests a second reached the target, but the rig sent requests 21 to 54 ms late at P99. Trials on the same day had been under 1 ms late.
**Cause:** the machine was busy. A thread that only reads the clock lost the processor 212 times in 4 seconds, for up to 12 ms. With the machine calm it lost it 1 to 5 times, and the rig was on time again. The number of workers made no clear difference.
**Choice:** measure again on the calm machine and accept that result. Both results met the target, so nothing was gained by the choice.
**Still open:** the third accepted run was 8.6 ms late. This does not matter for B01, which is a rate. It would for B07, a P99 of 5 ms: that needs a quieter machine.

### D-018 · Buckets count in exact parts, not in millionths
2026-12-25
**Context:** the plan was millionths of a token, with the remainder of each rounding kept. The product of time, rate and a million passes 2^53 quickly, and a kept remainder is one more thing to get wrong.
**Choice:** a token has as many parts as the rate in lowest terms needs. Then nothing is rounded. The price: `burst × parts` must stay below 2^53, which refuses some large limits with odd numbers. The error says to use a shorter period.

### D-019 · What the comparison with the models found
2026-12-25
**Found:** the script of the leaky bucket added level and cost before it compared them. Near the largest allowed limits the sum passed 2^53, and the time to wait was slightly wrong, in 9 of 600,000 random steps (seeds 1798216076948782134, 1798216089693247613 and 1798216105375814937). No request too many was admitted. The script now compares the cost with the room that is left, and a test and a guard hold that border.
**Also:** the comparison let its clock run past the year 2110, where times themselves are too large. That was a fault of the comparison and is capped there.

### D-020 · A sliding window counter that cannot be gamed
2026-12-25 · Asked for by the owner
**Context:** the first version kept two counts and estimated the share of the older one. Measured with hostile traffic at 100 a minute, it admitted 198,001 requests where an exact log admits 101,000, and up to 198 in one minute. (That code and its raw output were never merged.)
**Options:** document the weakness; estimate with more and smaller windows, which makes it smaller; count every slot that touches the window in full.
**Choice:** 32 slots, each counted in full. The same traffic now gets 101,000 through, and never more than 100 in a minute.
**Price:** state of at most 33 counts instead of 2, and up to 1/32 of a window more patience. Even traffic at the limit got 1.3% less through than with an exact log.
**Changes the ticket:** T2 asked to reproduce the worst case of the estimate. It now asks that hostile traffic gains nothing, which is stricter.
**Found on the way:** the first version of the slots remembered only the newest slot, not the latest moment. After a clock went back within one slot, a dropped slot was missing, and 20 requests got into a window of 17. A random test in CI found it (seed 18012539239843498032). The state now holds the exact time, a fixed test covers the case, and the random test runs ten times as many cases.

### D-021 · One script for all limits of a request
2026-12-25
**Context:** four limits must count together or not at all, in one round trip, with a request ID.
**Options:** one script call for each limit in a transaction (cannot stop at a refusal); one script with all six algorithms.
**Choice:** one script. Each algorithm first judges without a change, then counts if all agree. The record of the request ID is written in the same step.
**Found on the way,** by comparing millions of random joint steps with the models: a marker in the sliding log could hide a real entry, and a bucket could be refilled by giving back to a state that was created after the clock had gone back. Both are fixed and have tests.

### D-022 · Decisions are never repeated by the Redis client
2026-12-25
**Context:** the cluster client of go-redis sends a command again after a timeout or a lost connection, also with `MaxRetries: -1`. A script that had already run would count twice.
**Choice:** every script is sent as a command that must not be repeated. Redirects to another node are still followed, as nothing has run then.

### D-023 · The strict backend is one function in PostgreSQL
2026-12-25
**Context:** a strict decision must lock, judge and commit. With one statement for each step, locks would be held over several round trips.
**Options:** transactions driven from Go; functions in PL/pgSQL.
**Choice:** functions, called with one statement. They are compared with the same models as the Redis scripts. Their names carry a version, so that old and new nodes can share a database.
**Cost:** a third version of each algorithm. Rows that expired are removed by `Clean`, which a node must call (T4).

### D-024 · A warning from PostgreSQL is a failure
2026-12-25
**Context:** when the wait for the standby is cancelled, the commit "succeeds" with a warning that has no code of its own. A test showed that a filter on codes let it through.
**Choice:** any warning during a decision means that the decision is not acknowledged.

### D-025 · Failovers are tested with both sorts of old primary
2026-12-25
**Context:** a primary can die, or only be out of reach and come back.
**Choice:** 20 failovers under load for each backend, half of each sort. What callers were told is compared with what the backend still counts. For Redis the loss is published; for PostgreSQL any loss fails the test.

### D-026 · The project is called Seki
2026-12-26
**Context:** the project was called Aegis, a name that many other programs use. The owner chose a new one.
**Choice:** rename everything before the first release: repository, module, program, Redis keys, PostgreSQL schema and metrics. Nobody runs it yet, so nothing has to be migrated. Commits and pull requests before this one keep the old name.
**The name:** a seki (関) was a checkpoint on the roads of old Japan, where travellers had to show their permits.

### D-027 · One service, two translations
2026-12-26
**Context:** REST and gRPC must not differ.
**Options:** a gateway that generates REST from gRPC; two handlers over one service; one of the two only.
**Choice:** one package decides who may ask and what an answer means. REST and gRPC only translate. A gateway would add a hop and write 64-bit numbers as text. One list of cases runs against both and later against the SDKs.

### D-028 · No decision is an error, for now
2026-12-26
**Context:** T4 serves decisions, and failure modes are T5.
**Choice:** when a backend is away, the answer is the error `UNAVAILABLE`, never a made-up decision. Fields and reasons that nothing can set yet (`degraded`, `policy_version`, `BACKEND_UNAVAILABLE`) are not in the contract. Adding them later is compatible.

### D-029 · Credentials are files
2026-12-26
**Options:** an identity provider with signed tokens; an own store; files.
**Choice:** random tokens, of which the file holds only hashes, or client certificates. Nodes read the files again every second. That needs no other service, works with the secrets of Kubernetes, and a removed credential stops working within about a second. Signed tokens would work until they expire.

### D-030 · Dependencies of the service
2026-12-26
| Module | For | Instead of |
|---|---|---|
| `google.golang.org/grpc`, `protobuf` | gRPC, needed for Envoy | Nothing comparable |
| `prometheus/client_golang` | Metrics | Writing the format by hand, without its checks |
| `go.opentelemetry.io/otel` with OTLP | Traces | One vendor's format |
| `golang.org/x/net` | A limit on connections | 40 lines of our own |
| `getkin/kin-openapi` | Only in tests: answers follow `openapi.yaml` | Trusting that they do |

All are maintained by their projects or foundations. `buf` generates code and is no dependency of the program.

### D-031 · Traces are written after the decision
2026-12-26
**Context:** keep all errors and all slow decisions, but only a share of the rest. Whether a decision is slow is known at its end.
**Choice:** note the times on the way, and create the spans afterwards if they are wanted. A decision that nobody will look at creates no span.

### D-032 · Scaling is measured on a Redis Cluster
2026-12-26
**Context:** B09 asks for a backend that is not saturated. In a first try with one Redis, three nodes used up its only core, and the ratio was 0.64 to 0.76. That measured Redis.
**Choice:** B09 uses a cluster with three primaries, for one node and for three. The program reads how busy each primary was and gives no result above 90%. The target stays 0.8.
**Cost:** it says how nodes scale, not that one Redis can feed three of them. The limit of one Redis is published with the result.

### D-033 · A node has a fixed number of cores
2026-12-26
**Context:** trials of B07 gave a P99 between 2 and 50 ms for the same code. The machine without load had no stalls. A node that could use all 16 threads burnt about four cores for 11,000 decisions a second, while a node held to one core made more than that. The rest went into threads that wake each other up.
**Choice:** the node of B06 and B07 has 4 cores, and so has the load rig. Operators are told to set a CPU limit, which Go follows by itself.
**Cost:** results are for a node of that size, and say so.

### D-034 · The latency target moves to T10, unchanged
2026-12-26
**Context:** B07 allows a P99 of 5 ms. The three runs gave 5.8, 1.4 and 13.8 ms, so the median [misses it](../bench/results/B07.json). In a separate recorded run on the same laptop, most slow answers came in the seconds in which its virus scanner was busy, and an editor used more than two cores for part of it. Nothing was recorded beside the accepted runs, so that is a likely cause and not a proven one.
**Options:** keep T4 open until a quiet machine is there; raise the target; move the target to a later ticket.
**Choice:** the owner moved B07 to T10. Its value and workload stay. The missed result stays published, and T10, and with it v1, cannot be finished without a passing one.
**Cost:** T5 to T9 are built on a node whose P99 is not proven. If the cause is in Seki, it is found late.
**Also open:** D-032 promised the limit of one Redis under three nodes. There is no accepted measurement of it yet.

### D-035 · A flood is not an outage
2026-12-26
**Context:** a policy may fail `open`. Whoever can make Seki believe that its backend is away then has no limit.
**Choice:** calls to a backend have a fixed number of places. A caller who gets none in time is told `OVERLOADED`, unless the backend gave nobody an answer in that time: then it hangs, and the failure mode applies. Only calls that were sent and failed open the breaker.
**Cost:** a backend that is slowed down until nothing comes back still counts as away, whoever slowed it. For limits that matter, choose `closed`.

### D-036 · The breaker counts failures in a row
2026-12-26
**Options:** a share of failures over a time; failures in a row.
**Choice:** 20 in a row. A backend that hangs is found after one timeout, while a window that still holds good answers would find it later. With one of three primaries lost, 20 in a row practically never happen, so the other two stay in use.
**Cost:** calls to a lost primary of a cluster wait for their timeout each time, unless the connection is refused.

### D-037 · Local counting uses the reference models
2026-12-26
**Context:** mode `local` needs the algorithms in memory. The models are already compared with the scripts in tests.
**Choice:** use them. At most 20,000 keys for each namespace; a new key beyond that is refused. A sliding log becomes a sliding counter, which needs little memory and never allows more. A share of less than one request is refused when the policy is saved, not rounded up.

### D-038 · New keys have a budget in each node
2026-12-26
**Context:** whoever can choose descriptor values can create state without end, and Redis must not evict.
**Options:** count keys in the backend; estimate known keys in the node; ask the backend in the same step whether a key is new.
**Choice:** the last one. The node says whether the request may create state, and the backend says how much it created, so there is no second round trip. The budget is that of a node: it holds without coordination, and all nodes together allow the sum.
**Not done:** a shared overflow limit for new callers, as planned before. A flood would use it up at once, so real new callers would be refused all the same, for one more round trip.
**Cost:** one more command in the script. The budget can be overdrawn by the requests under way, and pays that back.

### D-039 · A node starts without its backend
2026-12-26
**Options:** refuse to start until the backend is there; start, and let failure modes decide.
**Choice:** start, and be ready. Otherwise a node that restarts during an outage is lost as well, and with it every policy that fails `open` or `local`. The gate stays shut until the backend has passed its check, so one that evicts limits is never used. A backend that answers and is set up wrongly keeps the node from starting: waiting would not help.
**Cost:** a wrong address looks like an outage. The log and `seki_backend_away` say so.

### D-040 · A full node refuses before it does any work
2026-12-26
**Context:** at many times the load, the work of saying no takes the time of those who are let in.
**Choice:** gRPC and REST refuse before they read the request or its credential. Such an answer has no correlation ID, and metrics do not know its namespace. One namespace gets half of the places if there are several.
**Cost:** a caller without a credential also learns that the node is full.

### D-041 · 64 decisions at once for each core
2026-12-26
**Context:** a trial at 10 times the load had 256 for one core. Redis was well, but the node came too late to read its answers within the timeout, took that for an outage, and opened the breaker.
**Options:** a longer timeout; ignore timeouts while the node is busy; less work at once.
**Choice:** less work at once. The time in the node is the number of decisions under way divided by those it makes in a second, and that has to stay well below the timeout of the backend. A batch works on 16 items at a time, so that it fits into a small node. All connections are opened before the first request, because a burst that has to open them looks the same.
**Cost:** a short burst is refused earlier. A slower core needs a smaller number.

### D-042 · A short stall is no outage
2026-12-26
**Context:** the first official run of B10 stopped. Redis had returned, and within a second the breaker opened twice more. Changes D-036: 20 failures in a row are one event when all calls under way fail at the same moment, so one stall longer than the timeout was enough.
**Options:** more failures; a longer timeout; a time without any answer on top.
**Choice:** 20 failures in a row, and no answer for 100 ms since the first of them was sent. No caller waits longer for it, because every call keeps its own timeout.
**Cost:** during a real outage, calls are sent for up to 100 ms and not only for one timeout.
**Open:** the run also had 88 requests without a decision. Its log does not say why, and three repetitions did not show them. The rig now records the reasons.

### D-043 · Whoever waits behind a stall gets the failure mode
2026-12-26
**Context:** the second official run of B10 stopped as well. Seconds after Redis had returned, it stalled for a moment, and 29 of 220,000 callers were told `OVERLOADED`. Changes D-035: "nobody got an answer in that time" is not enough, because during a stall a few calls still get one.
**Choice:** the failure mode also applies to a caller without a place if a call has failed within the last one and a half timeouts, the longest time for which a failure can keep a caller waiting. While the backend answers everything it is sent, a flood still gets `OVERLOADED`.
**Cost:** whoever can make calls fail and flood a node at the same time reaches the failure mode sooner. The same holds for a cluster of which one primary is lost. For limits that matter, choose `closed`.

### D-044 · T6 starts before the benchmarks of T5 are accepted
2026-12-26
**Context:** three official runs of B10 stopped, because 88, 29 and 28 of 220,000 requests got no decision. The first two showed defects (D-042, D-043). Probes beside a later run showed the rest: all cores of the virtual machine stood still at the same moments, for up to 42 ms, and the timeout for Redis is 20 ms. What on the host causes that is not known.
**Choice:** the owner starts T6, and the runs are repeated later on a machine that does not freeze. Targets and workloads stay. T5 stays in progress.
**Cost:** T6 is built on a node whose behaviour in an outage is tested, but not measured. One trial recovered in 12 s, and the target is 10 s, so a miss is possible.

### D-045 · One table is the state and the audit log
2026-12-26
**Context:** every change has to be in a log that the program cannot edit, and of two people who change the same thing one has to lose.
**Options:** tables for versions, states and audit, kept equal by transactions; one table that only grows.
**Choice:** one table. A row is a change, and says what the namespace runs after it. The primary key is the namespace and its revision. The program may insert and select, no more.
**Cost:** history cannot be cleaned up without the owner of the database. A row is small, and a version is stored once.

### D-046 · One endpoint for all changes
2026-12-26
**Context:** `API.md` had an endpoint for each action, and changes named the version that they replace.
**Choice:** `POST /v1/changes` with an `action`. A change names the *revision* that it replaces, because a canary can also be moved by two people at once, and that does not change the active version.
**Cost:** the role depends on the body and not only on the path. A test tries every role on every action.

### D-047 · Policies may get old, unless they say otherwise
2026-12-26
**Context:** a node that is cut off from the control plane cannot know whether its policies are still the newest.
**Choice:** it goes on. A namespace that cannot accept this sets `max_age`, and then its failure modes decide. A restart does not make policies new: the time is kept with the snapshot.
**Cost:** without `max_age`, a node can enforce an old limit for a long time. `seki_policy_age_seconds` shows it.

### D-048 · B13 asks a busy node again
2026-12-26
**Context:** the first official run stopped in its second part. Redis did not answer in time for a moment, a node refused one question as `OVERLOADED`, and the program took any refusal for a failure. The target does not ask for that.
**Options:** wait for another machine; ask again.
**Choice:** ask again while the clock runs on, so that a stall makes the result worse. Requests without a decision are published, and more than 1% of them stop the run. A node that mixes versions or goes back still does. The target stays.
**Cost:** a rule became looser after a run had failed. The second official run was measured with it, on the branch `ticket/6-benchmark`; the program reaches `main` with the next ticket.

### D-049 · Three SDKs speak REST
2026-12-26
**Context:** gRPC brings several packages into a program in Java, Python and TypeScript, and they can clash with its own.
**Options:** gRPC everywhere; REST everywhere; gRPC in Go only.
**Choice:** gRPC in Go, where the protocol costs one module, and REST elsewhere. Python and TypeScript need no other package, Java needs Gson.
**Cost:** a load balancer has to spread the REST connections. The clients do not take turns between addresses.

### D-050 · A failure mode that refuses is `OVER_LIMIT` for Envoy
2026-12-26
**Context:** the protocol of Envoy knows no "refused, but not for the quota". After an error, Envoy lets the request pass unless it is told not to.
**Options:** an error; `OVER_LIMIT`.
**Choice:** `OVER_LIMIT`. A policy that fails closed stays closed, whatever Envoy is set to.
**Cost:** the caller sees a `429` where our own middleware sends a `503`.

### D-051 · The guide was not tried by newcomers
2026-12-26
**Context:** T7 wanted one person for each language who had never seen Seki. Nobody was there.
**Options:** keep the ticket open; let somebody who knows Seki do it.
**Choice (owner):** the second. The guide was followed word by word from a fresh clone: 54 seconds for all four languages, with the packages already downloaded. Then Seki replaced the limits of a booking engine. With three servers, 5 of 30 guesses came through instead of 15, and reads went on while Redis was stopped.
**Cost:** we do not know whether 15 minutes are enough for a newcomer, and claim nothing about it. The first real use found what the guide did not: the install command fetched an old version, a required setting was not named, and the Go SDK raises the versions of shared libraries.

### D-052 · The Go SDK is a module of its own
2026-12-26
**Context:** it was part of the module of the server. A booking engine that added it also got newer versions of pgx and the Prometheus client.
**Options:** one module; a second module with `replace`; a second module with a workspace.
**Choice:** a second module in `sdk/go`, with the generated code of the protocol. `go.work` builds both together here. The server names a commit of the SDK in `go.mod`, not a `replace`, because `go install` refuses that.
**Cost:** after a change of the protocol, the server has to name the new commit of the SDK.

### D-053 · A budget is a decision that can be given back in part
2026-12-26
**Context:** quota leases need an identity, an end and fencing, on Redis and on PostgreSQL.
**Options:** scripts and tables of their own with a rising number for each grant; the decision that exists, with its record.
**Choice:** the second. A grant is one decision with the cost of the whole budget. Its record has a random name and lives as long as the budget. Giving back the rest is the return that exists, with a smaller cost.
**Why:** nothing new counts, so all proofs of the algorithms still hold. A rising number protects a system that compares holders. Here only the backend looks, and it has forgotten the name.
**Cost:** what a node returns to a limit that refills is worth less with every moment, because the limit has refilled meanwhile. So a crash and a quiet node waste up to one second of what the node needed.

### D-054 · Places for work in progress live in Redis and fail closed
2026-12-26
**Context:** at most so many exports at once. Holders crash, pause and lose answers.
**Options:** another algorithm in a policy; a list and calls of their own. Redis, PostgreSQL, or both.
**Choice:** a list and calls of their own, in Redis. The ID of a place is signed and names its key, so nothing else has to be stored. The fencing number is the time of Redis or the last number plus one, whichever is larger.
**Why:** a decision has no end, and a place has. A signed ID works on every node and in one namespace only. A number from the time goes on rising after Redis has lost everything.
**Cost:** no `strict` places: a failover can forget holders. No failure mode either, because allowing by guess could let too many work.
