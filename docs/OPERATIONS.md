# Operations

The plan for running Seki. A runbook counts only after it has been practised (T10).

## 1. Ways to run it

| Profile | Nodes | Backends | For |
|---|---|---|---|
| `dev` | 1 | One Redis, one PostgreSQL, by Docker Compose | Trying it |
| `standard` | 3 or more | Redis with failover, PostgreSQL | One region |
| `cluster` | 3 or more | Redis Cluster, PostgreSQL | Many keys |
| `regional` | 3 or more in each region | Redis in each, one coordinator | Several regions |

Kubernetes and Helm cover all but `dev`. A simulated second region on one machine does **not** prove a regional deployment.

**On AWS, everything stays within the free tier** ([D-014](DECISIONS.md)): a hosted demo is the `dev` profile on one small server. The other profiles run locally, with Kubernetes in kind.

**Redis Cluster needs TLS between its nodes** (`tls-cluster yes`). Redis 8.12 refuses to start a cluster without it, unless its protection is turned off. Only our tests turn it off.

## 2. Service targets

| Target | Counts as good | Period |
|---|---|---|
| 99.99% available | A correct decision within 50 ms. **A degraded decision is not good,** even if it allowed the request | 30 days |
| 99% under 5 ms | Seen by the caller, same region | 30 days |
| Policies equal within 5 s | All ready nodes on the active version | Each change |

99.99% leaves 4 minutes 19 seconds in 30 days. Alarms look at how fast that is used up, over a short and a long window.

## 3. Signals

| Metric | Labels |
|---|---|
| `seki_decisions_total` | namespace, policy, outcome, reason, degraded |
| `seki_decision_seconds` | interface, outcome |
| `seki_running_decisions` | |
| `seki_backend_seconds`, `seki_backend_errors_total` | backend, operation |
| `seki_backend_away`, `seki_backend_waiting` | backend |
| `seki_new_keys_total` | namespace |
| `seki_hot_requests_total` | namespace, policy |
| `seki_lease_requests_total` | namespace, operation, outcome |
| `seki_policy_version`, `seki_policy_age_seconds` | namespace |
| `seki_leases`, `seki_lease_wasted_tokens_total` | kind |
| `seki_adaptive_limit`, `seki_region_budget` | policy, region |

The rows up to `seki_new_keys_total` exist. The others come with their tickets.

**Never a label:** user, address, key, request ID. The hottest keys are available as hashes from a protected call, in a list of fixed size.

Logs are JSON with a correlation ID. Traces keep a sample, all errors and all slow decisions.

## 4. Alarms and runbooks

| Alarm | Severity | Runbook, written in T10 |
|---|---|---|
| Error budget used too fast | Page | Which part is slow or failing |
| Degraded decisions | Page | Backend loss |
| More admitted than the bound | Page | Wrong enforcement |
| Policy versions differ for 1 minute | Ticket | Policy distribution |
| Memory of Redis above 75% | Ticket | Capacity and new keys |
| Refusals jump after a policy change | Page | Rollback |
| Lease or region budget stuck | Ticket | Leases and regions |

## 5. Backup and recovery

| Data | Backup | Loss at most | Back within |
|---|---|---|---|
| Policies, roles, audit | Continuous archive and daily copy, kept 30 days | 5 minutes | 30 minutes |
| Strict quotas | Synchronous standby, and the same archive | 0 in a failover | 30 minutes |
| Redis counters | None | All | Start empty |

**Old counters are not restored.** A copy from yesterday would grant quota already used. After restoring *strict* quotas from an archive, the affected windows stay closed until they end, or an operator releases them, and the audit log records it.

## 6. Upgrades

One node at a time. A new version reads the state and the policies of the version before. A changed state format gets a new key prefix, and the release notes state the one-time effect on limits. Database changes only add until the older version is gone.

## 7. Configuration

`seki -config seki.json`. Unknown fields are errors. Paths are relative to the file, and every secret is a file of its own. The smallest one is in [`examples/dev`](../examples/dev).

```json
{
  "listen": {"rest": ":8080", "grpc": ":8081", "admin": "127.0.0.1:9090"},
  "tls": {"certificate": "tls.crt", "key": "tls.key", "client_ca": "clients.crt", "require_client_cert": false},
  "redis": {"addresses": ["redis:6379"], "username": "seki", "password_file": "redis-password", "ca": "redis.crt", "pool": 64, "timeout": "20ms"},
  "postgres": {"dsn_file": "postgres-dsn", "pool": 32, "timeout": "250ms"},
  "key_secret_file": "key",
  "policies": ["shop.json", "vault.json"],
  "clients": "clients.json",
  "timeout": "1s",
  "max_in_flight": 256,
  "drain": "5s",
  "traces": {"endpoint": "collector:4317", "share": 0.01, "slow": "20ms"}
}
```

| Field | Note |
|---|---|
| `listen.admin` | `/healthz`, `/readyz` and `/metrics`, without credentials. Keep it private |
| `tls` | Or `"plaintext": true`, which has to be said |
| `redis` | `addresses` and `pool` are required. `master` for Sentinel, `"cluster": true` for a Redis Cluster |
| `postgres` | For strict policies. `pool` is required. `seki -config seki.json install` creates the schema and needs the rights for that; the node itself does not |
| `redis.timeout`, `postgres.timeout` | For one call. Then the failure mode decides. A call may first wait half as long for a free connection. At most half of `timeout`. The values above are the defaults |
| `key_secret_file` | At least 32 bytes, the same on all nodes. A new one means new keys: every limit starts afresh |
| `policies` | One file for each namespace, in the form of [API](API.md) §4. Read at the start. Or use `control` |
| `control` | Policies from the control plane, see below |
| `max_in_flight` | More are refused as `OVERLOADED`, before any work. The default is 64 for each core. A larger number does not decide more. It lets callers wait longer, until a busy node takes its own delay for that of its backend. A batch counts with the items it works on at once, at most 16 |
| `namespace_share` | The part of `max_in_flight` that one namespace can use. 1 if there is only one, else 0.5 |
| `drain` | How long a node says "not ready" before it closes. Longer than the load balancer needs to notice |
| `traces` | All errors, all slow decisions, all whose caller keeps its trace, and a share of the rest |

**Control plane.** Instead of `policies`, all nodes can follow one PostgreSQL:

```json
"control": {"dsn_file": "control-dsn", "snapshots": "/var/lib/seki", "name": "node-1", "listen": ":8443", "operators": "operators.json"}
```

- `seki -config seki.json install` creates the schema and two roles, and needs the rights for that. Give the login of a node `seki_follow`. Give `seki_change` only to nodes with `listen`.
- `snapshots` keeps the last good policies. **Keep this folder over a restart:** with it, a node starts while PostgreSQL is away. Without both, it does not start.
- `listen` and `operators` make a node serve the control API. One or two are enough. They need no traffic of callers, so both parts scale by themselves.
- `name` has to differ between nodes. It is the host name if not set.

```json
{"operators": [
  {"name": "ann", "roles": ["editor", "publisher"], "namespaces": ["shop"], "tokens": [{"sha256": "9f86d0..."}]}
]}
```

Roles are `viewer`, `editor`, `publisher` and `auditor`. The namespace `*` means all. To have two people for each change, give nobody both `editor` and `publisher`. The file is read again when it changes.

**Which node is behind?** `sekictl status` lists the nodes of the last minute, their revision, and why one has kept its old policies. `seki_policy_age_seconds` rises on a node that does not hear from the control plane or cannot use what it says.

**After a restore from a backup,** revisions may be lower than on the nodes. They keep what they have and say `the store has lost changes`. Save the policies that should run, and make changes until the revision is above that of the nodes.

**Clients.** `seki token` prints a credential and its hash. Only the hash goes into the file:

```json
{"clients": [
  {"name": "checkout", "namespaces": ["shop"],
   "tokens": [{"sha256": "9f86d0..."}, {"sha256": "2c26b4...", "expires": "2027-03-01T00:00:00Z"}],
   "certificates": ["spiffe://prod/checkout"]}
]}
```

`certificates` are URIs or DNS names in a client certificate that `client_ca` has signed.

**Rotation needs no restart.** A node reads the clients and the certificates again every second. A file that is wrong is reported and not used. To replace a credential: add the new one, move the client over, remove the old one. Replace files in one step (write, then rename), as Kubernetes does.

**Size.** Give a node a CPU limit, for example 4 cores. Go follows it by itself. A node that may use every thread of a large machine spends much of its time on waking them, and its slowest answers get slower ([D-033](DECISIONS.md)).

**Starting without a backend.** A node starts and is ready while Redis or PostgreSQL is away, and failure modes decide. It asks about once a second and uses the backend after its check. A backend that answers but is set up wrongly, for example with eviction or a wrong password, keeps the node from starting. If that shows only later, the node logs it and does not use the backend.

**Stopping.** After SIGTERM a node says that it is not ready, waits for `drain`, finishes what it accepted for at most 10 seconds, and exits. Give it `drain` plus 15 seconds.
