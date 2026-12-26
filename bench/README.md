# Benchmarks

- `targets.json`: what must be reached, for each ticket. Changed only by a decision that the owner approves.
- `results/<target>.json`: the accepted result for one target. Older ones stay in Git history.

A result:

```json
{
  "target": "B06",
  "commit": "full hash of the measured commit",
  "date": "2027-01-31",
  "machine": "CPU, cores, memory, system",
  "topology": "1 node, 1 Redis 8.2, load from a second machine",
  "command": "the exact command",
  "offered": 10000,
  "runs": [10012.4, 10030.1, 10008.9],
  "raw": "bench/results/raw/B06"
}
```

At least three runs. `repocheck` takes the **median** of `runs` and compares it with the target. For targets that count violations it takes the **worst** run: one violation is one too many. `raw` holds the unedited output and must exist.

Studies without a target are only in `results/raw/`: `sliding-counter-error`, `redis-failover` and `postgres-failover`.

`redis.sh` starts the Redis servers of B06 to B12 and B14 to B18, and `postgres-pair.sh` starts the PostgreSQL servers of B05.

The method is in [`docs/PROOF.md`](../docs/PROOF.md) §3.
