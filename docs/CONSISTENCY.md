# Consistency and failure

What Seki guarantees, when, and what it does not. A guarantee missing here does not exist.

**An atomic script is not strong consistency.** Redis copies to replicas asynchronously. Its documentation says that acknowledged writes can be lost in a failover, and that `WAIT` does not change that ([replication](https://redis.io/docs/latest/operate/oss_and_stack/management/replication/), [`WAIT`](https://redis.io/docs/latest/commands/wait/)).

## 1. Profiles

Every policy names one. A combination that the backend cannot honour is **refused when the policy is saved,** never weakened in silence.

| Profile | Backend | Healthy | Primary fails over | Partition | Use for |
|---|---|---|---|---|---|
| `standard` | Redis: single, with failover, or cluster | Exact | May lose the last moments | Follows the policy's failure mode | Most limits |
| `strict` | PostgreSQL with a synchronous standby | Exact | Nothing acknowledged is lost, if only that standby is promoted | **Refuses.** Never decides alone | Hard quotas |
| `leased` | Either, plus budgets on nodes | Within the stated wider bound | As its backend | Uses what it holds, then follows the failure mode | Hot keys |
| `regional` | A budget for each region | Total holds; one region may refuse early | As its backend | Uses what the region holds | Several regions |

`leased` needs compensated accounting, and works with fixed windows and with limits that refill. A sliding window cannot be leased: a budget is spent later than it was counted. Only keys with 20 requests in a second on one node get budgets. The others are exact, and so is a request with an ID.

`strict` accepts only fail closed. Local fallback for a strict policy is a validation error.

**Assumptions of `strict`:** commits wait for the standby, and only that standby is promoted. Seki refuses to start, and each decision fails, if PostgreSQL is not set up to wait. Without these, the profile promises nothing.

- An old primary that lives on after a promotion has lost its standby. So it can acknowledge nothing, and callers get errors until it is stopped. Stop it before you promote: that is faster, and safe with more than one standby.
- If somebody cancels the wait for the standby, PostgreSQL reports success with a warning. Seki treats that as a failure, because the commit may be on one server only.
- Refusals wait for the standby too.
- Waiting costs time. On one development machine, 1,500 decisions a second had a P99 of 96 to 201 ms ([B05](../bench/results/B05.json), [raw](../bench/results/raw/B05.json)). Use this profile for quotas, not for every request.

## 2. How many too many

| Situation | Bound |
|---|---|
| Healthy, exact algorithm | 0 |
| Healthy, sliding window counter | 0. It may refuse up to 1/32 of a window too long ([`ALGORITHMS.md`](ALGORITHMS.md) §4) |
| Healthy, a refusal that a node remembers | 0. It may refuse up to 1 second too long after a refund (§5) |
| Redis failover | What was admitted in the lost moments, for each key. In 20 failovers under load, 16 lost nothing; the worst lost 321 decisions, at most 11 for one key ([raw](../bench/results/raw/redis-failover.json)). Another network or load gives other numbers |
| Redis lost everything | One fresh limit for each key |
| Local fallback | Sum of the shares given to the nodes and SDKs |
| Fail open | No bound |
| Quota leases, limits that refill | `b + r × (T + 1 second)` |
| Quota leases, windows | 0: a lease ends with its window |
| Places for work in progress | 0. After a failover of Redis, what it had forgotten |
| A change of the policy | The larger of old and new limit, until all nodes have it |

A partition can leave an old Redis primary accepting writes for a while. `min-replicas-to-write` narrows that and does not close it.

## 3. Several limits in one check

| `accounting` | Meaning | Where |
|---|---|---|
| `atomic` | One decision; a refusal counts nothing | Redis if all keys are in one hash slot; PostgreSQL always |
| `compensated` | Counted, then given back. Others may be refused briefly | Redis across slots |

A cluster runs a multi-key script only on keys in one slot. Keys therefore carry a **partition** in braces, usually the tenant: `seki:{shop:tenant-7}:user:…`. A global limit has a partition of its own, so "tenant and global" cannot be atomic on a cluster. Saving it as `atomic` fails with that reason.

**Cost of the partition:** a huge tenant sits on one Redis node. Leases (T8) are the answer to that.

## 4. Answers that never came

A check timed out. It may or may not have counted.

- **Without a request ID,** SDKs do not repeat a check. They apply the failure mode.
- **With a request ID,** one repetition within the same deadline is safe. The first decision is kept for 60 seconds in the same partition and returned again.
- The same ID with another cost, key or policy is an error (`REQUEST_ID_CONFLICT`), as long as it falls into the same partition. In another partition nobody remembers the ID, and it is a new request.
- Seki itself never sends a decision to a backend twice. The usual Redis client does so on a cluster after a timeout; ours is told not to, and a test holds that.
- After 60 seconds, or if Redis lost the record, a repetition may count twice. That refuses early; it does not admit too many.

## 5. Failures

| Failure | What happens | Answer says |
|---|---|---|
| A node dies | Load balancer and SDK use the others | Nothing special |
| Backend gone or too slow | Breaker opens; each policy's failure mode applies | `degraded: true` |
| No node reachable | The SDK applies the failure mode | `degraded: true` |
| Policy store gone | Nodes go on with the last valid snapshot, also after a restart. A policy may set a maximum age, after which its failure mode applies | `degraded: true` once too old |
| Overload | Bounded queue, then refusal to decide | `OVERLOADED` |
| Invalid policy | Refused; the active one stays | Validation errors |
| Region lost | Its budget stays unused until its lease ends, then moves | Other regions may refuse early |

| Failure mode | Does | Risk |
|---|---|---|
| `open` | Allows, and records it | Unlimited traffic |
| `closed` | Does not allow | Refuses good callers |
| `local` | Applies a set share in memory | Not a global limit, and never reported as one. It starts empty: beside what the backend had counted, each node may give out its share |

**A refusal is remembered** by the node that saw it, until the caller may come back, and for at most a second. Until then the node refuses the same limit without asking. It never allows from memory. Only a refund or a loss of state can make such a refusal needless, and then for at most that second.

**Never confused:** a caller who used up a quota gets `QUOTA_EXCEEDED`. A caller refused because Seki is broken gets `BACKEND_UNAVAILABLE`.

## 6. Leases and clocks

A holder of a lease (quota budget, region share or work in progress) may pause or lose its connection.

- Budgets are **counted when granted.** A crash wastes quota; it cannot create any.
- A budget lasts 1 second, or until its window ends. A node asks for what it needs in that time, at most half of the limit. What it has not used for 0.3 seconds goes back.
- When a hot key has nearly used up a limit that refills, a node lets tokens collect for up to 20 ms, and never longer than a quarter of the time that the limit takes to fill. It refuses meanwhile. The tokens are not lost: the next budget is larger.
- The holder starts its timer *before* asking, on its steady clock, and stops a margin early. The authority waits a margin longer. This assumes that clocks run at nearly the same speed (0.1% allowed), not that they agree on the time.
- Each budget has a name of its own, which the backend forgets when the budget ends. After that nobody can return it ([D-053](DECISIONS.md)). It is never renewed: a node asks for another one.
- A place for work in progress has a rising number (**fencing**), because other systems have to compare holders.
- After a restart, a node forgets its leases and asks again.
- A process that freezes and wakes after its lease can still finish the one request it had already allowed. The bound includes that.
- The steady clock of a virtual machine may stand still while the machine is paused. Such a node can spend a budget that is over. Do not pause machines that run nodes; stop the node first.
