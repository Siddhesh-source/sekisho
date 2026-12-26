# Changelog

Follows [Keep a Changelog](https://keepachangelog.com) and [Semantic Versioning](https://semver.org).

## Unreleased

### Added
- Budgets for hot keys (the `leased` profile), a memory of refusals, and limits on work in progress over REST and gRPC.
- A control plane: versions of policies, shadow, canary, rollback, simulation, roles, an audit log, and `sekictl`.
- `policy_version` in every decision, and `max_age` for policies.
- Specification, design, guarantees, threat model and ten tickets for v1.
- Checks for commit messages, documents, requirements and benchmark results.
- Policies with precedence, exemptions and canonical addresses, and decisions over several limits at once.
- A strict backend on PostgreSQL with a synchronous standby, and Redis with Sentinel or as a cluster.
- Request IDs, and a safe way to give quota back.
- Six algorithms as Redis scripts, each compared with a plain model.
- Tools for proof: a bound checker, a load rig, breakable Redis and PostgreSQL servers for tests, and guards that check the tests.
- A node that starts, reports its health and stops cleanly. It makes no decisions yet.
