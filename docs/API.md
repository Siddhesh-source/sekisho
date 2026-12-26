# API contract

REST and gRPC offer the same operations. [`api/openapi.yaml`](../api/openapi.yaml) and [`api/proto/`](../api/proto) are the contract, and [the same cases](../api/contract) run against both. This page explains them. Until the first release they may change.

**So far:** §1 and §2. The rest is planned, and so is every field marked with a ticket.

## 1. Decide

`POST /v1/decisions` · gRPC `seki.v1.DecisionService/Decide`

```json
{
  "request_id": "01JG0Z7Q6N",
  "descriptors": {"tenant": "t-7", "user": "u-42", "endpoint": "login"},
  "cost": 1
}
```

```json
{
  "allowed": false,
  "limit": 100,
  "remaining": 0,
  "retry_after_ms": 2400,
  "policy_id": "login-limit",
  "reason": "QUOTA_EXCEEDED",
  "degraded": false,
  "limits": [
    {"policy_id": "tenant-minute", "allowed": true,  "limit": 10000, "remaining": 2500, "retry_after_ms": 0, "reset_after_ms": 45000},
    {"policy_id": "login-limit",   "allowed": false, "limit": 100,   "remaining": 0,    "retry_after_ms": 2400, "reset_after_ms": 60000}
  ]
}
```

`degraded` says that a backend was away for at least one limit; the limit in question has it too. `policy_version` is the version that decided, for all limits together. It is 0 if the policies come from a file. `namespace` is needed only if the credential is good for several. `cost` is 1 if it is not there; an explicit 0 is an error.

The top level describes the limit that decides: when refused, the one with the longest wait; when allowed, the one with the least left relative to its limit.

**A refusal is a successful answer** (`200`, gRPC `OK`). Then a `429` from a proxy, or a crash, can never pass for a decision.

| Reason | Allowed | Meaning |
|---|---|---|
| `WITHIN_QUOTA` | Yes | Counted |
| `EXEMPT`, `NO_POLICY` | Yes | Nothing counted |
| `QUOTA_EXCEEDED` | No | The caller used it up |
| `CARDINALITY_LIMIT` | No | This caller is new, and the namespace has started too many limits. Known callers go on. Nothing counted |
| `BACKEND_UNAVAILABLE` | By failure mode | `degraded` is true. The request may have counted |
| `POLICY_STALE` | By failure mode | `degraded` is true |

| Error | HTTP | gRPC | Meaning |
|---|---|---|---|
| `INVALID_REQUEST` | 400 | `INVALID_ARGUMENT` | Cost, descriptor, size or JSON. A cost above the limit too: waiting would not help |
| `UNAUTHENTICATED` | 401 | `UNAUTHENTICATED` | No credential, or a wrong one |
| `FORBIDDEN` | 403 | `PERMISSION_DENIED` | Not your namespace. One that does not exist looks the same |
| `REQUEST_ID_CONFLICT` | 409 | `ALREADY_EXISTS` | The ID was used for something else |
| `DEADLINE_EXCEEDED` | 504 | `DEADLINE_EXCEEDED` | The caller stopped waiting, or a batch ran out of time |
| `OVERLOADED` | 503 | `RESOURCE_EXHAUSTED` | Too many decisions under way, or waiting for a backend. Never a failure mode: a flood must not open a policy |
| `UNAVAILABLE` | 503 | `UNAVAILABLE` | The time of a batch ended while a backend was asked. The request may have counted |
| `INTERNAL` | 500 | `INTERNAL` | A bug |

An error means that there is **no decision**. A backend that is away is no error: the failure mode of each policy decides, and the answer is `degraded`.

**From memory:** a node remembers for up to a second who was refused. Such an answer lists only the limits that refuse.

**Two things at once:** if one limit is used up and another cannot be asked, the reason is `QUOTA_EXCEEDED` and `degraded` is true. `remaining` of a degraded limit is 0 if nobody knows it. In mode `local`, the numbers are those of one node.

REST errors are `application/problem+json` with `code` and `correlation_id`. gRPC errors carry a `google.rpc.ErrorInfo` with the code as `reason` and the domain `seki`. A gRPC message above 1 MiB is refused by gRPC itself, without that.

Every answer has a correlation ID, in the header `X-Correlation-Id`, except when a full node refuses before it reads the request. It is the trace ID if the request had a `traceparent`.

**Credentials:** `Authorization: Bearer <token>`, or a client certificate. If a token is sent, it has to be right.

## 2. Batch

`POST /v1/decisions:batch`, up to 100 items, of which 16 are decided at a time. **Each item is its own decision,** made in order for equal keys. One may be refused or fail without the others. Results come back in the order of the request. When the time of the batch is over, unfinished items get `DEADLINE_EXCEEDED`. An invalid item gets its own error. A request ID that appears twice counts once.

For several limits that must hold *together*, use one decision with several policies, not a batch.

## 3. Work in progress

| Call | Does |
|---|---|
| `POST /v1/leases` | Asks for a place with a `policy_id` and descriptors. Answers with an ID, a fencing number and an end. None free is an answer too: `acquired` is false |
| `POST /v1/leases/{id}:renew` | Moves the end. If it has passed: `404` with `LEASE_OVER` |
| `DELETE /v1/leases/{id}` | Gives it back. Repeating is harmless |

gRPC has the same in `LeaseService`. The limit is beside `policies`, and not a policy itself, because a rate cannot count work that goes on:

```json
"places": [{"id": "exports", "match": {"tenant": "*"}, "limit": 5, "time": "30s"}]
```

- **The time** is from 1 second to 24 hours. Renew after a third of it. Count it from before you asked, and stop the work when it is over.
- **The fencing number** is larger than that of every earlier holder. A system that keeps the largest one it has seen can turn away a holder that woke up late.
- **An answer was lost?** The place ends by itself.
- **Without Redis** there are no places: the call fails with `UNAVAILABLE`. Redis can forget places in a failover, and then too many may work for a while.
- The SDKs do not have these calls yet. Go programs can use the generated `LeaseService` client.

## 4. Policies

```json
{
  "id": "login-limit",
  "match": {"endpoint": "login", "user": "*"},
  "partition": "user",
  "algorithm": {"type": "sliding_window_log", "limit": 5, "window": "1m"},
  "profile": "standard",
  "accounting": "atomic",
  "on_failure": {"mode": "local", "share": 0.33}
}
```

Unknown fields are errors, so a misspelt limit is not ignored.

**New keys.** Beside `policies`, a namespace has a budget: `"new_keys": {"limit": 500000, "window": "1h"}`, which is also the default. Each node lets it start so many limits. It bounds the memory that made-up callers can fill.

**Maximum age.** `"max_age": "1h"` beside `policies` is how long a node goes on without a word from the control plane. After that the failure modes decide. Without it, a node goes on for as long as it takes.

### Managing them

Operators have an address, credentials and roles of their own. [`api/control.yaml`](../api/control.yaml) is the contract.

| Call | Does | Role |
|---|---|---|
| `POST /v1/policies:validate` | Lists every problem | Editor |
| `POST /v1/policies:simulate` | Answers requests in memory, from an empty state | Editor |
| `POST /v1/changes` with `save` | Stores a version. Nothing uses it yet | Editor |
| `POST /v1/changes` with `shadow`, `canary`, `activate`, `withdraw`, `rollback` | Changes what runs | Publisher |
| `GET /v1/changes` | The audit log | Auditor |
| `GET /v1/status` | What should run, and what each node runs | Any |
| `GET /v1/versions/{n}` | The policies of a version | Any |

```json
{"namespace": "shop", "replaces": 7, "action": "canary", "version": 3, "by": "user", "share": 100, "reason": "try the new login limit"}
```

- **`replaces` is the revision that you have seen.** Every change raises it. If somebody else was faster, the answer is `409` and nothing happens.
- **`share` is out of 10,000 values** of the descriptor `by`. A caller without that descriptor is not in the canary.
- **To delete a policy,** save a version without it. A namespace itself stays, and so does its history.

`sekictl` does the same from a terminal:

```console
$ sekictl simulate shop.json requests.json
$ sekictl plan shop.json
$ sekictl -reason "stricter login" -by user -share 1 apply shop.json
$ sekictl -namespace shop status
$ sekictl -namespace shop -reason "looks good" activate
$ sekictl -namespace shop -reason "too strict" -version 2 rollback
```

## 5. HTTP middleware

It answers `429` for a used-up quota only, and `503` if the failure mode is `closed`. If no policy matches and the namespace refuses that, it is a `403`. A misuse, such as a wrong token, is a `500` and is logged. Package [`sdk/go/limit`](../sdk/go/limit) has the same for gRPC.

- `Retry-After` in whole seconds, rounded up.
- `Cache-Control: no-store`: a `429` must not be cached ([RFC 6585](https://www.rfc-editor.org/rfc/rfc6585)).
- Optional `RateLimit` and `RateLimit-Policy`, after [revision 12 of the IETF draft](https://www.ietf.org/archive/id/draft-ietf-httpapi-ratelimit-headers-12.txt). It is not a standard. It renamed its parameters between revisions 10 and 12, so the setting is called `Draft12`, and it is off by default.
- `X-Forwarded-For` is read only from configured proxies, from right to left.

## 6. SDKs

Go, Java, Python and TypeScript, with the same behaviour and one shared set of contract tests:

- typed requests, reused connections, deadlines, cancellation;
- all three failure modes when no node can be reached, for the client or for one request;
- at most one repetition, and only with a request ID;
- after 5 calls in a row without an answer, the fallback decides at once. Each second, one call tries again;
- a decision is always returned; it says if it is `degraded`. Only a misuse of the API raises an error.

## 7. Envoy

Seki serves `ShouldRateLimit` of `envoy.service.ratelimit.v3` on its gRPC port. It is tested with Envoy 1.40.0. Envoy shows a client certificate, or sends a token as initial metadata.

| Field of the request | In Seki |
|---|---|
| `domain` | The namespace. It is required, and the credential has to be good for it |
| `descriptors` | At least 1 and at most 100. Each is a request of its own: two that match the same policy count twice |
| `descriptors.entries` | The set of descriptors. Their order does not matter. The same key twice is refused |
| `descriptors.hits_addend` | The cost. It goes before that of the request, and 0 is refused |
| `hits_addend` | The cost of descriptors without their own. 0 stands for 1 |
| `descriptors.limit` | Refused. Limits belong into a policy |
| `descriptors.is_negative_hits` | Refused if it is set |

If any descriptor is refused, the answer is `OVER_LIMIT`, with `Retry-After` and `Cache-Control: no-store` for the caller. The other descriptors have counted all the same.

| Field of the answer | In Seki |
|---|---|
| `overall_code`, `statuses.code`, `statuses.limit_remaining`, `statuses.duration_until_reset` | Set |
| `response_headers_to_add` | Set with `OVER_LIMIT` |
| `statuses.current_limit` | Empty: not every algorithm has a number for a unit of time. So Envoy adds no `X-RateLimit` headers |
| `request_headers_to_add`, `raw_body`, `dynamic_metadata`, `quota` | Empty |

Two things to know about Envoy:

- After an error it lets requests pass, unless `failure_mode_deny` is set. If the failure mode of a policy refuses, that is no error but `OVER_LIMIT`, and the caller sees a `429`.
- A weight (`hits_addend`) on a route counts only in `typed_per_filter_config`. In the older `rate_limits` of a route, Envoy ignores it without a word.

## 8. Limits of a request

| Thing | At most |
|---|---|
| Body | 64 KiB; a batch 1 MiB |
| Descriptors | 16 |
| Name, value | 64 and 256 bytes |
| Matching policies | 16 |
| Request ID | 64 bytes |

## 9. Compatibility

Within `v1`, fields may be added and never change meaning. Clients must ignore unknown fields and treat an unknown reason by its `allowed`. A breaking change is `v2`, and both run for at least six months.
