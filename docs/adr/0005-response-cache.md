# ADR-0005: Exact-match response cache, team-scoped, deterministic requests only

- Status: accepted (semantic cache deferred, see below)
- Date: 2026-12-06

## Decision
- Cache in Valkey under `tb:cache:<sha256(team + canonical request JSON)>`, TTL 1 h.
- Only requests with **explicit `temperature: 0`**, `n = 1` and no streaming are cacheable.
- The cache key includes the team. **Teams never share cached answers.**
- A hit costs the team **0 tokens** of budget. The tokens it avoided are counted in
  `tollbooth_cache_saved_tokens_total{team,model}`. Phase 3 turns that into money using
  the cost per 1K tokens.
- Canonicalisation: requests are re-serialised with sorted keys, and the end-user `user`
  field is ignored. Field order and per-user ids therefore don't split the cache.

## Why
- **Only temperature 0.** A client that sets `temperature: 0.8` is asking for varied
  output. Replaying an earlier answer would silently break that contract.
- **Team scoping.** Prompts can contain one team's private data. A shared cache key would
  let team B receive an answer generated from team A's context. Per-team keys rule that
  out, at the cost of a lower hit rate.
- **Valkey eviction.** It runs with `maxmemory 96mb` and `volatile-lru`. Cache entries are
  the bulk of keys with a TTL, so they are evicted first under memory pressure.
- **Measured:** a cache hit took 46 ms end to end, against several hundred ms to seconds
  for generation on the CPU model.

## Not done: semantic caching
A semantic cache embeds prompts and serves an answer when a new prompt is "similar
enough". That raises the hit rate, but it can return an answer to a *different* question.
"Cancel my order" and "don't cancel my order" can sit very close together in embedding
space. It also needs an embedding model in the hot path (more RAM on a 16 GB laptop).
It would be opt-in per team with a conservative similarity threshold and an offline
evaluation of false hits. That work is deferred so the exact cache's savings can be
measured first.
