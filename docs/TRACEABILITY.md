# Traceability

Every requirement of the [specification](DISTRIBUTED_RATE_LIMITER_V1.md), the ticket that builds it, and its evidence. CI reads this file.

- **Planned:** not finished.
- **Proven:** built, tested and merged. The evidence cell links to the test or report in this repository.

Nothing is "almost done". A ticket is Done only when all its rows are Proven.

## Requirements

| ID | Requirement | Spec § | Ticket | Status | Evidence |
|---|---|---|---|---|---|
| R-ARC-1 | Architecture, decisions, threat model and traceability published | 1, 2 | T1 | Proven | [Design](DESIGN.md), [decisions](DECISIONS.md), [threat model](THREAT_MODEL.md), this file |
| R-ARC-2 | Data plane and control plane run and scale separately | 2, 7 | T6 | Proven | [Control API](../internal/node/control_test.go), [without the store](../internal/node/policies_test.go) |
| R-ARC-3 | Storage contract; unsupported combinations of policy and backend refused | 2, 5 | T3 | Proven | [Contract](../internal/storage/storage.go), [refusals](../internal/policy/policy_test.go) |
| R-ALG-1 | Fixed window | 3 | T2 | Proven | [Script](../internal/algorithm/lua/fixed_window.lua), [models](../internal/algorithm/model_test.go), [on Redis](../internal/algorithm/redis_test.go), [B02](../bench/results/B02.json) |
| R-ALG-2 | Token bucket | 3 | T2 | Proven | [Script](../internal/algorithm/lua/token_bucket.lua), [models](../internal/algorithm/model_test.go), [on Redis](../internal/algorithm/redis_test.go), [B02](../bench/results/B02.json) |
| R-ALG-3 | Sliding window counter, error stated and measured | 3 | T2 | Proven | [Script](../internal/algorithm/lua/sliding_counter.lua), [models](../internal/algorithm/model_test.go), [on Redis](../internal/algorithm/redis_test.go), [B02](../bench/results/B02.json), [error](../bench/results/raw/sliding-counter-error.json) |
| R-ALG-4 | Sliding window log, bounded | 3 | T2 | Proven | [Script](../internal/algorithm/lua/sliding_log.lua), [models](../internal/algorithm/model_test.go), [on Redis](../internal/algorithm/redis_test.go), [B02](../bench/results/B02.json) |
| R-ALG-5 | Leaky bucket as policing | 3 | T2 | Proven | [Script](../internal/algorithm/lua/leaky_bucket.lua), [models](../internal/algorithm/model_test.go), [on Redis](../internal/algorithm/redis_test.go), [B02](../bench/results/B02.json) |
| R-ALG-6 | GCRA | 3 | T2 | Proven | [Script](../internal/algorithm/lua/gcra.lua), [models](../internal/algorithm/model_test.go), [on Redis](../internal/algorithm/redis_test.go), [B02](../bench/results/B02.json), [B03](../bench/results/B03.json) |
| R-ALG-7 | Models, overflow limits, clock rollback, expiry, change of numbers | 3 | T2 | Proven | [Contract](ALGORITHMS.md), [models](../internal/algorithm/model_test.go), [on Redis](../internal/algorithm/redis_test.go), [B02](../bench/results/B02.json) |
| R-POL-1 | Limits by user, address, tenant, API key, endpoint, global, any descriptor | 4 | T3 | Proven | [Matching](../internal/policy/policy_test.go) |
| R-POL-2 | Composite keys, hierarchy, several windows, weights, bursts | 4 | T3 | Proven | [Matching](../internal/policy/policy_test.go), [several limits](../internal/decision/decision_test.go) |
| R-POL-3 | Precedence, conflicts, missing descriptors, unknown policies, maximums | 4 | T3 | Proven | [Matching and conflicts](../internal/policy/policy_test.go), [reasons](../internal/decision/decision_test.go) |
| R-POL-4 | Authorized exemptions | 4 | T3 | Proven | [Credentials](../internal/policy/policy_test.go) |
| R-POL-5 | Canonical keys, IPv4 and IPv6 | 4 | T3 | Proven | [Addresses, and fuzzing of keys](../internal/policy/policy_test.go) |
| R-POL-6 | Validation and simulation before activation | 4, 7 | T6 | Proven | [Simulation](../internal/decision/simulate_test.go), [validation](../internal/control/api_test.go) |
| R-COR-1 | Atomic check and count, shared by all nodes | 5 | T2 | Proven | [1,000 requests at once](../internal/algorithm/redis_test.go) |
| R-COR-2 | All-or-nothing, or compensated; impossible combinations refused | 4, 5 | T3 | Proven | [Several limits](../internal/decision/decision_test.go), [refusals](../internal/policy/policy_test.go), [giving back](../internal/algorithm/model_test.go), [B04](../bench/results/B04.json) |
| R-COR-3 | Safe repetition with request IDs | 5 | T3 | Proven | `TestLostAnswers` in [this test](../internal/decision/decision_test.go), [on a cluster](../internal/algorithm/redis_test.go) |
| R-COR-4 | Consistency profiles, strict profile on an authoritative backend | 5 | T3 | Proven | [Strict backend](../internal/storage/postgres_test.go), [failover](../internal/storage/failover_test.go), [B05](../bench/results/B05.json) |
| R-COR-5 | Redis alone, with failover, and as a cluster | 2, 5 | T3 | Proven | [Alone and as a cluster](../internal/decision/decision_test.go), [with Sentinel](../internal/storage/failover_test.go) |
| R-COR-6 | Overshoot stated and measured for failover and lost state | 5 | T3 | Proven | [Redis failover](../bench/results/raw/redis-failover.json), [PostgreSQL failover](../bench/results/raw/postgres-failover.json), `TestLostState` in [this test](../internal/decision/decision_test.go) |
| R-RES-1 | Fail open, fail closed and local fallback for each policy | 6 | T5 | Planned | |
| R-RES-2 | Deadlines, cancellation, breaker, bounded pools and repetitions | 6 | T5 | Planned | |
| R-RES-3 | Load shedding with bounded queues | 6 | T5 | Planned | |
| R-RES-4 | Budget of new keys and memory | 6, 10 | T5 | Planned | |
| R-RES-5 | Last valid policies, also after a restart | 6, 7 | T6 | Proven | [Restart without the store](../internal/node/policies_test.go), [damage](../internal/control/follow_test.go) |
| R-RES-6 | Graceful shutdown and draining | 6, 14 | T4 | Proven | `TestRestartUnderLoad` and `TestStopWaitsForRequests` in [this test](../internal/node/node_test.go) |
| R-CTL-1 | Policy versions, optimistic concurrency, no restart, atomic swap | 7 | T6 | Proven | [Conflict](../internal/control/store_test.go), [100 changes under load](../internal/service/release_test.go) |
| R-CTL-2 | Rollback, propagation status, detection of stale nodes | 7 | T6 | Proven | [Rollback](../internal/node/policies_test.go), [nodes that are behind](../internal/control/follow_test.go) |
| R-CTL-3 | Shadow and canary | 4, 7 | T6 | Proven | [Shadow and canary](../internal/decision/release_test.go), [share](../internal/policy/policy_test.go) |
| R-CTL-4 | Roles and audit | 7, 10 | T6 | Proven | [Every role, every operation](../internal/control/api_test.go), [history stays](../internal/control/store_test.go) |
| R-CTL-5 | Command line tool | 7 | T6 | Proven | [Commands](../cmd/sekictl/main_test.go) |
| R-ADV-1 | Hot keys found and eased; hybrid limits | 8.1 | T8 | Proven | [Finding them](../internal/resilience/demand_test.go), [refusals](../internal/resilience/refusals_test.go), [B16](../bench/results/B16.json), [B17](../bench/results/B17.json) |
| R-ADV-2 | Batches | 8.2 | T4 | Proven | [Order and time of a batch](../internal/service/service_test.go), [contract](../internal/node/contract_test.go) |
| R-ADV-3 | Limits on work in progress | 8.3 | T8 | Proven | [Never too many](../internal/lease/places_test.go), [over REST and gRPC](../internal/node/places_test.go) |
| R-ADV-4 | Quota leases with fencing and recovery | 8.4 | T8 | Proven | [Budgets](../internal/lease/budgets_test.go), [stop and restart](../internal/node/budgets_test.go), [B18](../bench/results/B18.json) |
| R-ADV-5 | Several regions, strict and by budget | 8.5 | T9 | Planned | |
| R-ADV-6 | Adaptive limits | 8.6 | T9 | Planned | |
| R-ADV-7 | Priorities and fair shares | 8.7 | T9 | Planned | |
| R-API-1 | REST with OpenAPI | 9 | T4 | Proven | [Contract](../internal/node/contract_test.go), [OpenAPI](../api/openapi.yaml) |
| R-API-2 | gRPC with versioned protobuf | 9 | T4 | Proven | [Contract](../internal/node/contract_test.go), [protobuf](../api/proto/seki/v1/decision.proto) |
| R-API-3 | Envoy rate limit service | 9 | T7 | Proven | [Fields](../internal/node/envoy_test.go), [a real Envoy](../internal/node/realenvoy_test.go) |
| R-API-4 | Go middleware for HTTP and gRPC | 9 | T7 | Proven | [Middleware](../sdk/go/limit/limit_test.go) |
| R-SDK-1 | Go SDK | 9 | T7 | Proven | [SDK](../sdk/go/seki_test.go), [Installed, contract, loss, repetitions](../internal/node/sdks_test.go) |
| R-SDK-2 | Java SDK | 9 | T7 | Proven | [Installed, contract, loss, repetitions](../internal/node/sdks_test.go) |
| R-SDK-3 | Python SDK | 9 | T7 | Proven | [Installed, contract, loss, repetitions](../internal/node/sdks_test.go) |
| R-SDK-4 | TypeScript SDK | 9 | T7 | Proven | [Installed, contract, loss, repetitions](../internal/node/sdks_test.go) |
| R-SEC-1 | TLS, mTLS, client credentials and their rotation | 10 | T4 | Proven | `TestWhoGetsIn` and `TestRotationUnderLoad` in [this test](../internal/node/node_test.go) |
| R-SEC-2 | Separation of tenants on every operation | 10 | T4 | Proven | `TestNamespacesAreSeparate` in [this test](../internal/node/node_test.go) |
| R-SEC-3 | Bounded input | 10 | T4 | Proven | [Bad input](../internal/node/contract_test.go), [fuzzing](../internal/service/service_test.go) |
| R-SEC-4 | Trusted proxies | 10 | T7 | Proven | [Forged addresses](../sdk/go/limit/limit_test.go) |
| R-SEC-5 | Scans, SBOM, signatures, way to report a weakness | 10, 14 | T10 | Planned | |
| R-OBS-1 | Metrics, traces, JSON logs, health checks | 12 | T4 | Proven | `TestNothingLeaks` and `TestHealth` in [this test](../internal/node/node_test.go) |
| R-OBS-2 | Dashboards, service targets, tested alarms | 12 | T10 | Planned | |
| R-PRF-1 | Load rig, reproducible reports, regression gate | 11 | T1 | Proven | [Rig](../internal/load/load_test.go), [B01](../bench/results/B01.json), [gate](../cmd/repocheck/repocheck_test.go) |
| R-PRF-2 | Final performance report, profiles before and after | 11 | T10 | Planned | |
| R-DEP-1 | Images: multi-stage, non-root, amd64 and arm64, reproducible | 14 | T10 | Planned | |
| R-DEP-2 | Kubernetes and Helm, autoscaling, disruption, network rules | 14 | T10 | Planned | |
| R-DEP-3 | Compose and local Kubernetes quickstarts | 14 | T10 | Planned | |
| R-DEP-4 | CI gates and signed releases with provenance | 14 | T10 | Planned | |
| R-DEP-5 | Backup, restore, disaster recovery | 14 | T10 | Planned | |
| R-DOC-1 | Guides, references, samples, runbooks | 15 | T10 | Planned | |

## Acceptance scenarios

Described in [`PROOF.md`](PROOF.md) §2.

| ID | Requirement | Spec § | Ticket | Status | Evidence |
|---|---|---|---|---|---|
| A01 | Scenario A01 | 13 | T2 | Proven | `ConcurrentRequests` in [this test](../internal/algorithm/redis_test.go) |
| A02 | Scenario A02 | 13 | T4 | Proven | `TestNodesShareOneLimit` in [this test](../internal/node/node_test.go), [B08](../bench/results/B08.json) |
| A03 | Scenario A03 | 13 | T3 | Proven | `TestLostAnswers` in [this test](../internal/decision/decision_test.go) |
| A04 | Scenario A04 | 13 | T3 | Proven | `TestSeveralLimits` in [this test](../internal/decision/decision_test.go), [refusals](../internal/policy/policy_test.go) |
| A05 | Scenario A05 | 13 | T5 | Planned | |
| A06 | Scenario A06 | 13 | T3 | Proven | `TestRedisFailover` in [this test](../internal/storage/failover_test.go), [lost quota](../bench/results/raw/redis-failover.json) |
| A07 | Scenario A07 | 13 | T6 | Proven | [No mixed version](../internal/service/release_test.go), [five nodes under load](../bench/results/B13.json) |
| A08 | Scenario A08 | 13 | T8 | Proven | [Killed, frozen and cut off](../bench/results/B18.json) |
| A09 | Scenario A09 | 13 | T5 | Planned | |
| A10 | Scenario A10 | 13 | T5 | Planned | |
| A11 | Scenario A11 | 13 | T10 | Planned | |
| A12 | Scenario A12 | 13 | T9 | Planned | |
| A13 | Scenario A13 | 13 | T2 | Proven | `TestShiftedClock` in [this test](../internal/algorithm/redis_test.go) |
| A14 | Scenario A14 | 13 | T9 | Planned | |
| A15 | Scenario A15 | 13 | T9 | Planned | |
| A16 | Scenario A16 | 13 | T6 | Proven | [From shadow to rollback](../internal/node/policies_test.go), [stable share](../internal/decision/release_test.go) |
| A17 | Scenario A17 | 13 | T10 | Planned | |
| A18 | Scenario A18 | 13 | T7 | Proven | [Installed, contract, loss, repetitions](../internal/node/sdks_test.go), [a real Envoy](../internal/node/realenvoy_test.go) |
| A19 | Scenario A19 | 13 | T10 | Planned | |
