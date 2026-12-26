# Phases

v1 in ten tickets, in order. The [specification](docs/DISTRIBUTED_RATE_LIMITER_V1.md) says what; this file says when it is finished. Each ticket is a GitHub issue.

**All ten make v1.** A finished ticket is a checkpoint, not a release.

## Definition of done

For every ticket, beside its own criteria:

1. Every criterion has a test, and that test fails when the behaviour is broken.
2. Every row of the ticket in [`TRACEABILITY.md`](docs/TRACEABILITY.md) is Proven, with a link to its evidence.
3. Every benchmark of the ticket has a result that meets its target ([`bench/targets.json`](bench/targets.json)).
4. No earlier target has become more than 10% worse.
5. Documents describe what was built, and new decisions are recorded.
6. CI was green on every pull request of the ticket.

`repocheck` refuses `Status: Done` when 2 or 3 is not met. **A missed target keeps the ticket open.** The ways out are a better implementation, or a decision in [`DECISIONS.md`](docs/DECISIONS.md) in which the owner, with the evidence, sets a new target or moves it to a later ticket.

## Needed from the owner

| For | What |
|---|---|
| T1 | Nothing more. Documents and targets were approved on 2026-12-25 (D-013) |
| T4 onwards | A quiet, declared machine for accepted benchmark results |
| T7 | Accounts for Maven Central, PyPI and npm |
| T9 | A look at the AWS account: does the free plan allow two regions? If not, regions stay simulated and v1 says so (D-014) |
| T10 | Somebody independent for the security review |

## T1: Foundations

Status: **Done** · Needs: none · Issue: [#1](https://github.com/Siddhesh-source/seki/issues/1)

The tools that later tickets are judged by. They come first, so that no one tunes a test to fit the code.

**Work**

- Repository, rules, CI, traceability and the first node: starts, reports health, stops cleanly.
- Bound checker: reads admissions with times, finds any stretch above a bound.
- Load rig with a constant arrival rate, a report format and the bound checker built in.
- Containers for Redis, Redis Cluster and PostgreSQL in tests, on a laptop and in CI.
- Chaos tools: slow down, cut off, freeze, shift the clock.
- `cmd/guards`: removes a named safety rule and expects a named test to fail.

**Acceptance criteria**

- [x] The bound checker finds a planted excess of one request, and passes a run that is exactly at the bound ([test](internal/bound/bound_test.go)).
- [x] The rig shows the delay of a server that stops for one second. A rig that waits for answers would hide it ([test](internal/load/load_test.go)).
- [x] CI fails when Docker is missing. It does not skip ([test](internal/testenv/testenv_test.go)).
- [x] A ticket marked Done without evidence fails CI. Shown by a [test](cmd/repocheck/repocheck_test.go).
- [x] The threat model and contracts have been read and approved by the owner (D-013).

**Benchmarks**

| ID | Measure | Target | Workload |
|---|---|---|---|
| B01 | `load_rig_rps` | ≥ 30,000 decisions/s | Rig against an empty server, constant arrival rate, achieved = offered |

**Success:** Every later ticket can prove its claims with tools that were shown to catch mistakes.

## T2: Algorithms on Redis

Status: **Done** · Needs: T1 · Issue: [#2](https://github.com/Siddhesh-source/seki/issues/2)

Six algorithms, each exact or honest about its error.

**Work**

- A Go model for each algorithm.
- One bounded Redis script for each, called by hash and sent again after `NOSCRIPT`.
- Limits of numbers, clock rollback, expiry, weights and retry times.
- Behaviour when the numbers of a policy change.

**Acceptance criteria**

- [x] Script and model agree on 1,000,000 random steps for each algorithm, with weights, rollbacks and changed numbers.
- [x] 1,000 concurrent requests on a fresh limit of 100 admit exactly 100, 100 times in a row.
- [x] The error of the sliding window counter is measured for even, bursty and hostile traffic, and hostile traffic gets no more than the limit into any window (D-020).
- [x] State is gone after its expiry, and never before it equals an empty state.
- [x] Largest and smallest allowed numbers are tested. One step beyond them is refused.
- [x] Each safety rule in a script has a guard.
- [x] Scenarios A01, A13 pass ([`PROOF.md`](docs/PROOF.md) §2).

**Benchmarks**

| ID | Measure | Target | Workload |
|---|---|---|---|
| B02 | `model_mismatches` | ≤ 0 count | 1,000,000 random steps for each algorithm, script against model |
| B03 | `bytes_per_active_key` | ≤ 200 bytes | GCRA, 1,000,000 active keys, Redis memory with key and expiry |

**Success:** Someone can read `ALGORITHMS.md`, pick an algorithm, and find its bound confirmed by a test.

## T3: Policies, backends and correctness

Status: **Done** · Needs: T2 · Issue: [#3](https://github.com/Siddhesh-source/seki/issues/3)

Many limits, one decision, and a clear word on what survives a failure.

**Work**

- Descriptors, precedence, composite keys, exemptions, canonical addresses.
- Several limits in one decision, atomic or compensated.
- Storage contract with capabilities. PostgreSQL as strict backend with a synchronous standby.
- Redis alone, with failover, and as a cluster.
- Request IDs.

**Acceptance criteria**

- [x] Four limits together: a refusal by one leaves the other three unchanged.
- [x] Random orders of counting, waiting and giving back never exceed a bound. The simple, wrong refund fails the same test.
- [x] Every impossible combination in `CONSISTENCY.md` is refused on saving, with its reason.
- [x] A timeout after counting, repeated with the same ID, counts once. The same ID with another cost is an error.
- [x] Redis failover under load, 20 times: lost quota is measured and published.
- [x] PostgreSQL failover under load, 20 times: no acknowledged decision is lost, and none is made without the primary.
- [x] Fuzzing finds no two different descriptor sets with one key.
- [x] Scenarios A03, A04, A06 pass ([`PROOF.md`](docs/PROOF.md) §2).

**Benchmarks**

| ID | Measure | Target | Workload |
|---|---|---|---|
| B04 | `round_trips_per_decision` | ≤ 1 count | Four limits in one partition, warm script cache |
| B05 | `strict_throughput` | ≥ 1,000 decisions/s | PostgreSQL with synchronous standby, 10,000 keys, even traffic |

**Success:** Every row of the tables in `CONSISTENCY.md` §1 to §4 has a test. Rows for leases, regions and local fallback get theirs with T5, T8 and T9.

## T4: Decision service

Status: **Done** · Needs: T3 · Issue: [#4](https://github.com/Siddhesh-source/seki/issues/4)

The first version that another service can call.

**Work**

- REST and gRPC from one core, with OpenAPI and protobuf as contracts.
- Batches.
- TLS, mTLS, credentials with rotation, namespaces.
- Metrics, traces, JSON logs, health checks, shutdown.

**Acceptance criteria**

- [x] One set of contract cases passes over REST and gRPC, for every reason and error.
- [x] Three nodes share one limit, and a fourth added under load changes nothing.
- [x] A credential of one namespace cannot read, use or guess anything of another. Tested for every operation.
- [x] A credential is replaced under load without one failed request.
- [x] Restarting a node under load loses no request that it accepted.
- [x] A test searches logs, metrics and traces for descriptor values and secrets, and finds none.
- [x] Fuzzing of both interfaces causes no crash.
- [x] Scenarios A02 pass ([`PROOF.md`](docs/PROOF.md) §2).

**Benchmarks**

| ID | Measure | Target | Workload |
|---|---|---|---|
| B06 | `node_throughput` | ≥ 10,000 decisions/s | One node, one Redis, 10 minutes, 100,000 keys, Zipf 1.1 |
| B08 | `over_admission_exact` | ≤ 0 count | Bound checker over every run of B06 and B09 |
| B09 | `scaling_efficiency` | ≥ 0.8 ratio | Three nodes against one, backend not saturated |

**Missed and moved:** the P99 of B07 was [5.8 ms](bench/results/B07.json), and its target is 5 ms. The owner moved B07 to T10, with the same target ([D-034](docs/DECISIONS.md)).

**Success:** 10,000 decisions a second on one node, and not one admission too many.

## T5: Resilience

Status: **In progress** · Needs: T4 · Issue: [#5](https://github.com/Siddhesh-source/seki/issues/5)

Seki breaks, and its callers do not.

**Work**

- Failure modes for each policy.
- Deadlines, breaker, bounded pools and queues, shedding.
- Share of a node for each namespace.
- Budget of new keys, and memory limits.

**Acceptance criteria**

- [ ] Redis is stopped, frozen, slowed and cut off under load. Every answer comes in time, follows the failure mode and says `degraded`.
- [ ] A strict policy never decides alone.
- [ ] Nodes do not return to Redis at the same moment after an outage.
- [ ] At 10 times the load, memory and goroutines stay bounded, and service returns to normal by itself.
- [ ] 5,000,000 new keys from one namespace: memory stays bounded, existing limits hold, other namespaces notice nothing.
- [ ] A used-up quota and a broken backend never share a reason.
- [ ] Scenarios A05, A09, A10 pass ([`PROOF.md`](docs/PROOF.md) §2).

**Benchmarks**

| ID | Measure | Target | Workload |
|---|---|---|---|
| B10 | `backend_loss_worst_ms` | ≤ 50 ms | Slowest answer while Redis hangs, at half of B06 |
| B11 | `overload_goodput` | ≥ 0.9 ratio | Decisions within deadline at 10 times the rated load, against rated load |
| B12 | `recovery_seconds` | ≤ 10 s | Redis returns; time until no decision is degraded |

**Open:** B10 to B12 and the run with 5,000,000 new keys have no accepted result. Three official runs stopped, because the machine froze under them ([D-044](docs/DECISIONS.md)). T5 is not Done before they pass. [#51](https://github.com/Siddhesh-source/seki/issues/51) keeps the list.

**Success:** The owner can stop any single part during load and predict from the documents what callers see.

## T6: Control plane

Status: **Done** · Needs: T5 · Issue: [#6](https://github.com/Siddhesh-source/seki/issues/6)

Limits change safely, and mistakes can be undone.

**Work**

- Versions in PostgreSQL, roles, audit.
- Snapshots: checked, saved, swapped at once.
- Shadow, canary, rollback, simulation.
- `sekictl`.

**Acceptance criteria**

- [x] 100 changes under load: no request sees a mixed version.
- [x] Two people change the same version; one gets a conflict.
- [x] PostgreSQL is away: decisions go on, also after a node restarts.
- [x] A corrupt or invalid snapshot never replaces a good one.
- [x] Shadow refuses nothing and does not touch enforced counters.
- [x] A canary keeps the same callers while it grows. Its share is within one point over 100,000 keys.
- [x] Every role is tested against every operation. Every change is in the audit log, which the program cannot edit.
- [x] Scenarios A07, A16 pass ([`PROOF.md`](docs/PROOF.md) §2).

**Benchmarks**

| ID | Measure | Target | Workload |
|---|---|---|---|
| B13 | `policy_convergence_p99` | ≤ 5 s | 100 changes under load, last of five nodes |

**Result:** in three runs, 99 of 100 changes were on all five nodes within [0.035, 0.054 and 0.035 s](bench/results/B13.json), and the slowest change took 0.078 s. Of 468,000 requests, 47 got no decision.

**Success:** A bad limit reaches 1% of callers, is noticed, and is rolled back in seconds.

## T7: SDKs, middleware and Envoy

Status: **Done** · Needs: T6 · Issue: [#7](https://github.com/Siddhesh-source/seki/issues/7)

Four languages and a gateway, one behaviour.

**Work**

- SDKs for Go, Java, Python, TypeScript.
- Go middleware for HTTP and gRPC.
- Envoy's rate limit protocol.
- Examples against a running service.

**Acceptance criteria**

- [x] The same contract cases pass in all four languages against a real node.
- [x] Each SDK is installed from its built package in an empty project.
- [x] Each SDK survives the loss of all nodes with each failure mode.
- [x] A real Envoy enforces a limit through Seki, with weights and nested descriptors.
- [x] A forged `X-Forwarded-For` changes nothing.
- [x] `429` carries `Retry-After` and is never cacheable.
- [x] Unsupported fields of Envoy are listed, and refused or ignored as documented.
- [x] Scenarios A18 pass ([`PROOF.md`](docs/PROOF.md) §2).

**Benchmarks**

| ID | Measure | Target | Workload |
|---|---|---|---|
| B14 | `sdk_overhead_p99` | ≤ 1 ms | Go SDK against raw gRPC, same run |
| B15 | `batch_speedup` | ≥ 5 ratio | 100 decisions in one batch against 100 calls in a row |

**Success:** A developer who has never seen Seki protects an endpoint in 15 minutes with the guide. Tried with one person for each language.

**How it was tried:** not by newcomers, as planned, but by somebody who knows Seki, who followed the guide word by word from a fresh clone and then put Seki into a [booking engine](https://github.com/Siddhesh-source/tatkal-booking-engine) (D-051).

## T8: Hot keys, leases and work in progress

Status: **Done** · Needs: T7 · Issue: [#8](https://github.com/Siddhesh-source/seki/issues/8)

Less traffic to the backend, with a bound that is still known.

**Work**

- Detection of hot keys, refusal cache, hybrid limits.
- Quota leases: fencing, renewal, return, recovery.
- Leases for work in progress.

**Acceptance criteria**

- [x] Nodes are killed, frozen and cut off while they hold budgets. The stated bound holds.
- [x] A node that wakes after its lease can neither spend, renew nor return it.
- [x] Budgets follow demand: a quiet node does not keep what a busy one needs.
- [x] Holders crash; their places return after the lease, and there are never too many.
- [x] The refusal cache never admits, and its longest needless refusal is measured.
- [x] Exact, cached and leased modes are compared in speed, backend load, accuracy and waste.
- [x] Scenarios A08 pass ([`PROOF.md`](docs/PROOF.md) §2).

**Benchmarks**

| ID | Measure | Target | Workload |
|---|---|---|---|
| B16 | `refused_hot_key_backend_savings` | ≥ 0.95 ratio | One refused key sends 90% of traffic; backend calls avoided for it |
| B17 | `leased_backend_calls` | ≤ 0.05 calls/decision | One allowed hot key with leases |
| B18 | `lease_bound_violations` | ≤ 0 count | Bound checker while nodes are killed and frozen |

**Result:** a refused hot key reached Redis for [0.1% of its requests](bench/results/B16.json), and an allowed one took [0.0024 calls for each decision](bench/results/B17.json). In [three runs](bench/results/B18.json) nodes were killed, frozen or cut off 117 times, and no key got more than its bound. Up to a quarter of the requests in these runs got no answer, because they went to a broken node.

A remembered refusal was needless for at most 1.00 s. The modes, on three nodes with one key that gets twice what its limit allows ([raw](bench/results/raw/B16.json)):

| Mode | Calls for each decision | P50 | P99 | Given out of what the limit allows |
|---|---|---|---|---|
| Exact | 1.00 | 0.58 ms | 0.91 ms | 99.97% |
| Cached | 1.00 | 0.55 ms | 1.12 ms | 99.99% |
| Leased | 0.12 | 0.46 ms | 1.82 ms | 99.81% |

No budget was wasted in this comparison. The memory of refusals does not help here, because a token comes back every millisecond; it helps when the wait is long, as in B16. With budgets the slowest requests take longer: they wait while their node gets the next budget.

**Success:** One hot key no longer decides how much the whole service can handle.

## T9: Regions, adaptive limits and fairness

Status: **Planned** · Needs: T8 · Issue: [#9](https://github.com/Siddhesh-source/seki/issues/9)

Limits across regions and among tenants that compete.

**Work**

- Regional budgets and the strict profile across regions.
- Adaptive limits.
- Priorities and weighted fair shares.

**Acceptance criteria**

- [ ] Two regions are separated and joined again 50 times. The total stays within its bound, and no budget is used twice.
- [ ] A region is lost; its budget moves after the lease, within the stated time.
- [ ] The coordinator fails over without granting twice.
- [ ] Load swings around the threshold: the limit settles, changes at most once per pause, and never passes its ceiling.
- [ ] Old or forged signals lead to the safe default.
- [ ] The reserve of a high class survives a flood of the low one, and the low one gets its minimum.
- [ ] A simulated second region is called simulated in every report.
- [ ] Scenarios A12, A14, A15 pass ([`PROOF.md`](docs/PROOF.md) §2).

**Benchmarks**

| ID | Measure | Target | Workload |
|---|---|---|---|
| B19 | `regional_p99` | ≤ 5 ms | Two regions with 100 ms between them, regional profile |
| B20 | `strict_region_over_admission` | ≤ 0 count | Strict profile while regions are cut off and rejoin |
| B21 | `fairness_index` | ≥ 0.95 ratio | Jain's index over weighted shares, one tenant at 10 times its share |
| B22 | `adaptive_goodput_gain` | ≥ 1.1 ratio | Against the best fixed limit, downstream capacity falling by half and back |

**Success:** The cost of each choice, in delay, quota used and excess, is a table of measured numbers.

## T10: Deployment, operations and release

Status: **Planned** · Needs: T9 · Issue: [#10](https://github.com/Siddhesh-source/seki/issues/10)

v1.0.0, or a list of what is missing.

**Work**

- Images, Kubernetes, Helm, Compose.
- Signed releases with SBOM and provenance.
- Dashboards, alarms, runbooks.
- Backup and restore.
- Guides and samples.
- Soak, final report, audit.

**Acceptance criteria**

- [ ] Install, upgrade, roll back, scale and lose a machine on Kubernetes, all under load.
- [ ] A 24-hour soak passes with the release candidate itself.
- [ ] Every alarm is triggered on purpose and arrives.
- [ ] Policies are restored on an empty system. Strict quotas come back closed, not refilled.
- [ ] Signature, SBOM and provenance are checked from another machine.
- [ ] Every row in `TRACEABILITY.md` is Proven, and every target has a passing result.
- [ ] An independent person has reviewed security, or the release says plainly that nobody has.
- [ ] Scenarios A11, A17, A19 pass ([`PROOF.md`](docs/PROOF.md) §2).

**Benchmarks**

| ID | Measure | Target | Workload |
|---|---|---|---|
| B07 | `decision_p99` | ≤ 5 ms | Same run as B06, at the rate of B06 |
| B23 | `availability` | ≥ 0.9999 ratio | Correct decisions within 50 ms over the 24-hour soak |
| B24 | `soak_memory_growth` | ≤ 0.05 ratio | Memory of a node, hour 24 against hour 1 |
| B25 | `policy_restore_minutes` | ≤ 30 min | From lost policy store to serving restored policies |

**Success:** Every box in the release gate (specification §17) is ticked with evidence.
