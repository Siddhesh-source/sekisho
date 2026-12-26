# System design

How the parts fit. Guarantees are in [`CONSISTENCY.md`](CONSISTENCY.md), algorithms in [`ALGORITHMS.md`](ALGORITHMS.md).

## 1. Overview

```mermaid
flowchart TB
  subgraph Callers
    S["Service with an SDK"]
    E["Envoy"]
  end
  subgraph Data["Data plane"]
    LB["Load balancer"]
    N1["Node 1"]
    N2["Node 2"]
  end
  subgraph Control["Control plane"]
    CTL["sekictl"]
    C["Policy API"]
    P[("PostgreSQL: policies, audit")]
  end
  R[("Redis: standard profile")]
  X[("PostgreSQL: strict profile")]
  S & E --> LB --> N1 & N2
  N1 & N2 --> R
  N1 & N2 --> X
  CTL --> C --> P
  P -.->|snapshots| N1 & N2
```

**Two roles, one program.** `seki` runs as data plane, control plane, or both. They scale and fail separately, but share code, so there is no second service to build. The strict backend and the policy store may be one PostgreSQL server or two.

**A decision never reads the policy store.** Nodes answer from a snapshot in memory.

## 2. One decision

```mermaid
sequenceDiagram
  participant S as Service
  participant N as Node
  participant B as Backend
  S->>N: descriptors, cost, optional request ID
  N->>N: token, size limits, matching policies
  alt all partitions in one place
    N->>B: one script or transaction
    B-->>N: decision for each limit
  else several partitions, compensated
    N->>B: count on each
    B-->>N: decisions
    N->>B: give back, if one refused
  end
  N-->>S: decision, version, reason, degraded
```

1. **Who is asking?** The namespace comes from the credential, never from the request.
2. **Which policies?** All that match the descriptors. For each, the most specific rule wins.
3. **Is it known to be refused?** A small cache remembers refusals until they end (§5).
4. **Decide,** all or nothing as the policy says.
5. **Answer** with every limit. The overall wait is the longest one; the overall remainder is the smallest.

## 3. Policies

A policy names descriptors, an algorithm with its numbers, a profile, an accounting and a failure mode.

| Question | Answer |
|---|---|
| Several policies match | All apply. One refusal refuses |
| Two rules of one policy match | A rule for a credential beats others, then more exact values, then more descriptors. A tie is a validation error |
| A descriptor is missing | The policy does not apply, unless it says `required`; then the request is invalid |
| No policy matches | Allowed, with reason `NO_POLICY`. A namespace can choose to refuse |
| Exemption | A named policy rule bound to a caller's credential, and audited. Never a header |
| Same key written in two ways | Values are length-prefixed, so `a:b`+`c` never equals `a`+`b:c`. Addresses are normalized; IPv6 counts by /64 unless set otherwise |

**Hash, don't store.** Keys hold a keyed hash of descriptor values. SDKs can hash before sending.

**Modes.** A *shadow* policy counts in keys of its own and never refuses. A *canary* policy applies to a stable share of keys: `hash(salt, key) mod 10000 < share`. The same caller stays in or out while the share only grows.

## 4. Storage

One interface, because there are two real backends. Each states what it can do, and a policy is checked against that.

| | Redis | PostgreSQL | Memory |
|---|---|---|---|
| Used for | `standard` | `strict`, regional budgets | Local fallback, tests |
| Atomic | One script, one slot | One transaction, rows locked in key order | One process |
| Survives failover | Mostly | Yes, with a synchronous standby | No |
| Speed | High | Much lower; measured in T3 | Highest |

- **Scripts** are called by their hash and sent again if Redis forgot them, which it may at any restart.
- **Redis must not evict:** `maxmemory-policy noeviction`. Eviction would hand out fresh limits.
- **New keys are limited** per namespace. Beyond the budget, a *new* caller is refused. Existing keys are never dropped to make room ([D-038](DECISIONS.md)).

## 5. Scale

| Problem | Answer | What it costs |
|---|---|---|
| Many keys | Redis Cluster | Atomic only within a partition |
| A hot key that is **refused** | Each node remembers the refusal until it ends, for at most a second | May refuse that second too long after a refund |
| A hot key that is **allowed** | Quota leases: a node takes a budget and spends it alone | Wider bound, wasted quota after a crash |
| Many checks at once | Batches, and pipelining between node and Redis | Items of a batch are separate decisions |

**Never** is a hard limit split into independent counters. Every split goes through a budget that was counted first.

## 6. Work in progress

A rate cannot express "at most 5 exports at once". A caller acquires a lease, renews it while working, and releases it. If it crashes, the lease ends by itself. A caller that pauses longer than its lease works on without a place; its fencing number lets the protected system notice.

## 7. Regions

```mermaid
flowchart LR
  subgraph A["Region A"]
    NA["Nodes"] --> RA[("Redis")]
  end
  subgraph B["Region B"]
    NB["Nodes"] --> RB[("Redis")]
  end
  NA & NB -->|"budget leases"| CO[("Coordinator: strict profile")]
```

| Choice | How | Trade |
|---|---|---|
| `regional` | Each region leases a share and decides nearby. Shares follow demand | Fast. A region can refuse while another has room |
| `strict` | Every decision goes to the coordinator | Exact and slow. Without it, refuse |

Copying counters between regions is not offered: during the delay, every region would admit the full limit.

## 8. Adaptive limits, priority and fairness

- **Adaptive:** a policy names a floor, a ceiling and a signal, such as latency reported by the protected service. The limit falls quickly when the signal is bad and rises slowly when it is good, with a pause between steps and a dead zone. An old signal means the safe default. **The ceiling is hard,** and a person can fix the value.
- **Priority:** classes with reserved capacity. A lower class may borrow what is unused, but not the reserve. Each class can have a minimum, so it cannot starve.
- **Fair share:** tenants under one cap get weighted max-min shares, recomputed in short rounds from recent demand. Unused shares are lent for one round.

All three only ever lower what a caller may use. None can lift the global cap.

## 9. Staying up

- Every call has a deadline. Every queue, pool, cache and goroutine group has a size.
- The breaker opens after 20 failures in a row with no answer for 100 ms. It tests with single calls after a random pause of at most 1 s, later at most 4 s.
- Namespaces take turns at a backend. One with many calls cannot keep another waiting.
- When full, a node answers `OVERLOADED` at once. A late answer is useless to a rate limiter.
- On shutdown: stop being ready, finish what runs, return leases, exit.
- **Losing Redis does not make a node unready.** Otherwise all nodes would leave the load balancer together.

## 10. Changing policies

```mermaid
stateDiagram-v2
  [*] --> Validated: apply
  Validated --> Shadow
  Validated --> Canary
  Validated --> Active
  Shadow --> Canary
  Shadow --> Active
  Canary --> Active
  Active --> Superseded: newer version
  Canary --> Superseded: withdrawn
  Superseded --> Active: rollback
```

A version never changes once saved. Nodes ask for new versions every 2 seconds and also get a notification; asking makes it reliable, notifying makes it quick. A node checks a snapshot completely, saves it to disk, then swaps one pointer. No request ever sees half a version. A rollback is a new, higher version number with old content, so numbers only rise.

**One table is the state and the audit log.** Each change is a row with the next revision of its namespace, and the newest row says what runs. So no change can miss from the log, and the primary key lets only one of two writers in ([D-045](DECISIONS.md)). The program can add rows. It has no right to edit them, and a trigger stops the owner too.

**A new version keeps the counters** of every policy whose key, algorithm and window stay the same. A canary counts together with the active version, so nobody gets both limits.

## 11. Technology

| Choice | Why |
|---|---|
| Go | Cheap concurrency, one small binary |
| Redis | Atomic scripts, expiry, memory speed |
| PostgreSQL | Transactions for strict limits, versions and audit |
| gRPC and REST | gRPC for speed and Envoy, REST for everyone |
| Prometheus, OpenTelemetry, Grafana | Common formats |
| Kubernetes, Helm | Required deployment. Not needed for a first run |
