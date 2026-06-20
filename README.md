# 🧠 Brain — Local AI Memory for Claude Code
> Codename: **simple-brain** · one Go binary · SQLite · zero cloud · zero API keys

**Give Claude a persistent memory that gets sharper every day — and learns to trust itself.**

`5-signal hybrid search` · `23 MCP tools` · `28 upgrades across 5 phases` · `100% local`

> **Design philosophy — a memory worth trusting is defined as much by what it refuses to store and refuses to forget as by what it returns.**
>
> Brain doesn't just save and search. It decays stale facts, consolidates duplicates, calibrates its own confidence, flags contradictions, and protects what you've verified — all without a single synchronous LLM call on the read path.

---

## What it does

Brain is a local RAG memory that connects to Claude Code over MCP — it remembers what you tell it, learns from feeds and docs on a schedule, and recalls the right context before Claude answers.

```
remember ─┐                          ┌─→ confidence band (stable/uncertain/gap)
RSS/URLs ─┼─→ SQLite ─→ hybrid ─→ ───┼─→ contradiction flag
sessions ─┘     store    search      └─→ ranked memories → smarter Claude
                            ▲
                  cache · KG · trust · decay · maturity
```

## Key Features

| | Capability | What it gives you |
|---|---|---|
| 🔍 | **Hybrid search** | BM25 + TF-IDF + Trigram + Vector, fused with RRF — keyword and semantic in one rank |
| ⚖️ | **Recall confidence** | Every recall returns `stable` / `uncertain` / `gap`, so Claude knows when to hedge or say "I don't know" |
| 🧬 | **SMART maturity** | Facts graduate `new → tentative → established → authoritative` by use + age, and rank accordingly |
| 🕸️ | **Knowledge graph** | Entity/relation links enable multi-hop recall — answers no single memory contains |
| ⏳ | **Decay + bitemporal** | Stale facts fade; `?as_of=` answers "what was true *then*," not just now |
| 🧹 | **Self-maintaining** | Nightly consolidation, on-write reconsolidation, semantic dedup, gap re-ingestion |
| 🛡️ | **Trust + sanctity** | Source-trust tiers weight ranking; verified memories are never silently dropped |
| ⚡ | **Cost-optimal** | Semantic recall cache + nightly offline rerank — precision and speed with zero read-path LLM |
| 🗂️ | **Self-describing** | `brain_index` maps what the brain knows; `skill` memories store reusable how-to procedures |
| 🔒 | **100% local** | SQLite + optional local Ollama — your data never leaves the machine |

> Deep detail per feature lives in [Configuration](#configuration) and the phase sections: [Phase 2](#sleep-phase-consolidation-phase-2), [Phase 3](#phase-3--advanced-memory), [Phase 4](#phase-4--grounded-cheap-smarter), [Phase 5](#phase-5--skills--self-describing-memory).

---

## Requirements

- macOS or Linux
- Go 1.22+ *(auto-installed if missing)*
- Claude Code CLI (`claude`)

---

## Installation

```bash
git clone <this-repo>
cd brain
chmod +x install.sh
./install.sh
```

The installer will:
- Install Go if not present (via Homebrew on macOS, official tarball on Linux)
- Build the `brain` binary
- Optionally install Ollama + pull `nomic-embed-text` for vector/semantic search
- Optionally pull `qwen3:8b` for LLM episode detection, fact extraction, and consolidation
- Create `.mcp.json` in your project root to connect Claude Code
- Create `.claude/CLAUDE.md` with brain usage rules for Claude
- Reindex existing memories if upgrading from a previous version

---

## Quick Start

**Terminal 1 — Start the brain server:**
```bash
./brain serve
```

**Terminal 2 — Start Claude Code:**
```bash
claude
```

Claude now has your brain. Try:
```
> Show brain status
> Ingest this URL: https://go.dev/blog/
> What do you know about Go concurrency?
> Remember: we use PostgreSQL 15 in production
```

---

## Web UI

Brain ships with a built-in web interface. No extra setup — it's embedded in the binary.

```bash
./brain serve
# open browser → http://localhost:8080/ui
```

| Tab | What it does | What you can see |
|---|---|---|
| **Search** | Google-style search bar — queries `/recall` | Ranked results with relevance score, source link, tags, recall count, and date |
| **Browse** | Paginated table of every memory (`/memories`) | Content preview, source, tags, confidence state badge, and creation date — filter the current page by content or tag, or delete a memory |
| **Episodes** | Chronological timeline of auto-detected events (`/episodes/timeline`) | Bugs, decisions, discoveries, and changes with their entities, project, and time |
| **Graph** | Interactive knowledge-graph view (`/graph`) | Entities as nodes (**size = mentions**, **color = kind**) and typed relations as edges — drag to rearrange, hover to highlight a node's links and edge labels, click a node to search its memories. A legend maps each color to its entity kind |
| **Jobs** | Scheduler dashboard (`/jobs`, `/history`) | Each job's type, next run time, and live status, plus a recent run history — trigger any job manually with one click |
| **Add** | Write path (`/ingest`, `/remember`) | Forms to crawl a URL (with depth + tags) or save a memory directly from the browser |

**Header bar (always visible):** a live status dot (online/offline), total memory count, a `+N today` counter, and a **token budget pill** — `🎫 used / budget` with a progress bar that turns amber at 75 % and red at 100 % of `warn_threshold`, plus the estimated session cost. Hover it for the recall/store/extract breakdown.

**Switching between multiple brain instances:**

If you run multiple brain instances (e.g. one per project), use the instance selector in the top-right corner of the UI to switch between them without changing any URL.

Or just open each instance's UI directly:
```
http://localhost:8080/ui   ← instance 1
http://localhost:8081/ui   ← instance 2
```

---

## MCP Tools Available in Claude

| Tool | Layer | Description |
|---|---|---|
| `brain_status` | Core | Show memory count and health |
| `recall(query)` | Working | Search memories (hybrid BM25 + TF-IDF + Trigram + Vector) |
| `remember(content)` | Long-term | Save new information |
| `ingest_url(url)` | Long-term | Crawl a URL or RSS feed right now |
| `forget(id)` | Long-term | Delete a memory by ID |
| `mark_used(ids)` | Phase 4 | Mark recalled memories as actually used in your answer (boosts their ranking) |
| `brain_index` | Phase 5 | Self-describing map of what the brain knows (topics, skills, rules) — call at session start |
| `list_skills` | Phase 5 | List stored skills/SOPs (save one with `remember(..., tags=["skill"])`) |
| `update_memory(id, content)` | Long-term | Correct or update an existing memory (reconsolidation) |
| `save_session(summary)` | Short-term | Save session context with TTL (expires after N days) |
| `recent_sessions(project)` | Short-term | Recall recent session summaries — use at session start |
| `log_episode(type, title)` | Episodic | Record a decision, bug, discovery, or meeting |
| `recall_episodes(project, type)` | Episodic | Search past events by project/type/date |
| `episode_timeline(project)` | Episodic | Chronological event timeline for a project |
| `list_jobs` | Scheduler | Show all scheduler jobs and next run times |
| `trigger_job(name)` | Scheduler | Manually run a job immediately |
| `history` | Scheduler | Show recent ingestion history |
| `trigger_consolidation` | Phase 2 | Run sleep-phase consolidation immediately |
| `list_gaps` | Phase 2 | Show low-confidence recall queries (knowledge gaps) |
| `list_reconsolidations` | Phase 2 | Show recent automatic memory updates (with rollback option) |
| `list_synonyms` | Search | Show all search synonyms |
| `add_synonym(term, alias)` | Search | Add a synonym so searching `term` also finds `alias` content |
| `remove_synonym(term, alias)` | Search | Remove a synonym pair |

---

## Commands

```bash
./brain serve      # Start API server + scheduler (keep running in background)
./brain mcp        # Start MCP server (used by Claude Code automatically)
./brain reindex    # Rebuild TF-IDF + Trigram indexes (run after upgrading)
./brain reembed    # Bulk-generate vector embeddings for all memories (one-time)
./brain rechunk    # Re-split oversized memories by markdown section headers
./brain benchmark  # Run recall quality benchmark (requires brain serve running)
./brain tune       # Search retrieval boost weights against the benchmark, propose a config diff
```

---

## Configuration

Edit `config.yaml` to customize everything:

### Core

```yaml
server:
  port: 8080

database:
  path: "./brain.db"    # single SQLite file — back this up!

crawler:
  max_pages: 30         # max pages per crawl job
  chunk_size: 400       # words per memory chunk
  chunk_overlap: 50     # overlap between chunks

memory:
  top_k: 5              # results returned per recall
  result_max_chars: 0   # truncate each result (0 = no limit; ~1500 for large docs)

session:
  ttl_days: 7           # short-term session summaries expire after N days
```

### Vector / Semantic Search (optional)

Requires Ollama + `nomic-embed-text` (~275 MB). Run once — brain embeds automatically after that.

```bash
brew install --cask ollama   # or https://ollama.com
ollama pull nomic-embed-text
```

```yaml
vector:
  enabled: true
  ollama_url: "http://localhost:11434"
  model: "nomic-embed-text"
  dimensions: 768
  background_reembed: true      # auto-embed new memories while brain is running
  reembed_interval_minutes: 5   # how often to check for un-embedded memories
```

`background_reembed` runs once at startup, then every N minutes. If Ollama is down, it skips and retries next tick — no crash, no noise.

### Memory Decay

Older memories score lower automatically. Prevents stale decisions and todos from surfacing above fresh content.

```yaml
search:
  recency_weight: 0.3
  popularity_weight: 0.2
  tag_boost_factor: 1.5
  boosted_tags: ["important", "decision", "architecture", "todo"]
  decay_lambda: 0.003         # base decay — half-life ~230 days (facts/docs)
  decay_lambda_boosted: 0.008 # faster decay for decision/todo tags — half-life ~87 days
```

Decay formula: `score × exp(−λ × age_days)`. Boosted tags (decisions, todos) use the higher lambda — they're time-sensitive and should fade faster than reference material.

### Auto-Episode Detection

Brain automatically detects significant events from `remember()` calls and logs them as episodes — no manual `log_episode()` needed.

**Default mode: regex** (no extra model required)

Detects patterns like:
- "Fixed bug where..." → `[bug]`
- "Decided to use X over Y because..." → `[decision]`
- "Discovered that..." → `[discovery]`
- "Learned that..." → `[lesson]`
- "Migrated from X to Y..." → `[change]`

**Upgrade to LLM mode** (better accuracy + entity extraction):

```bash
# Requires Ollama already installed (see Vector section above)
ollama pull qwen3:8b      # ~5.2 GB, one-time download
```

Then uncomment in `config.yaml`:

```yaml
episode:
  mode: "regex+llm"   # regex first, qwen3:8b for edge cases (recommended)
  # mode: "regex"     # regex only — no extra model needed
  # mode: "llm"       # full LLM — best entity extraction, slowest
  # mode: "none"      # disable auto-detection entirely
  model: "qwen3:8b"
  ollama_url: "http://localhost:11434"
```

**What LLM mode adds:**
- Catches edge cases regex misses ("we switched X to Y" → `[change]`)
- Extracts structured entities: `["daily_customer", "ReplacingMergeTree", "SCD Type 2"]`
- Falls back to regex silently if qwen3:8b is unavailable

The LLM call runs async — it never blocks `remember()`.

### Sleep-Phase Consolidation (Phase 2)

Runs nightly to cluster semantically similar memories and summarize each cluster into a single richer meta-memory. Reduces redundancy and memory bloat over time.

**Requires:** `vector.enabled: true` + Ollama running.

```bash
ollama pull qwen3:8b   # if not already pulled
```

```yaml
consolidation:
  enabled: true
  cron: "0 0 3 * * *"          # nightly at 3am
  ollama_url: "http://localhost:11434"
  model: "qwen3:8b"
  similarity_threshold: 0.92   # cosine sim cutoff (0.85 = loose, 0.95 = tight)
  min_cluster_size: 3          # min memories per cluster
  min_age_days: 7              # only consolidate memories older than N days
  gap_score_threshold: 0.05    # log a gap when top recall score falls below this
```

Trigger manually at any time:
```
> trigger_consolidation
> list_gaps           # see what topics have low recall confidence
```

### Reconsolidation on Retrieval (Phase 2)

When `remember()` is called, brain checks if the new content contradicts or meaningfully extends an existing memory. If yes, the old memory is updated with a merged version and the original is archived for rollback.

**Requires:** `vector.enabled: true` + Ollama running.

```yaml
reconsolidation:
  enabled: true
  ollama_url: "http://localhost:11434"
  model: "qwen3:8b"
  similarity_threshold: 0.85   # cosine sim to trigger contradiction check
  apply_to_tags: []            # empty = check all; or ["fact","decision","doc"]
```

Review and roll back auto-updates:
```
> list_reconsolidations   # see recent auto-updates
> update_memory id: "abc123" content: "corrected content"
```

### SMART Confidence State Machine (Phase 2)

Each memory moves through confidence states based on usage frequency and age:

```
new (0.25) → tentative (0.50) → established (0.75) → authoritative (1.00)
```

Memories contradicted by reconsolidation are marked `deprecated` and excluded from recall.

Score multipliers applied during hybrid search:
- `authoritative` ×1.30
- `established` ×1.10
- `tentative` ×1.00
- `new` ×0.85
- `deprecated` ×0.00 (excluded)

```yaml
confidence:
  enabled: true
  sweep_cron: "0 30 3 * * *"   # nightly at 3:30am (after consolidation at 3am)
  tentative_min_hits: 1        # recalls to leave new
  established_min_hits: 3      # recalls to leave tentative (+ age ≥ 3 days)
  established_min_days: 3
  authoritative_min_hits: 10   # recalls to leave established (+ age ≥ 14 days)
  authoritative_min_days: 14
```

### SMARt Recall Confidence

Every `recall()` result now includes a `confidence_state` — Claude knows how much to trust the results:

| State | Score | Meaning | Claude behavior |
|---|---|---|---|
| `stable` | > 0.15 | Strong match | Answer directly from memories |
| `uncertain` | 0.08–0.15 | Partial match | Add caveat — results may be incomplete |
| `gap` | ≤ 0.08 | Weak match | Suggest `ingest_url()` on a relevant source |
| `unknown` | no results | Nothing found | Don't fabricate — ask user for source |

```yaml
smart:
  enabled: true
  stable_threshold: 0.15    # above this = stable
  uncertain_threshold: 0.08 # below this = gap
```

### Recall Quality Benchmark

Measure recall accuracy, token efficiency, and gap detection across 20 fixed test cases:

```bash
./brain benchmark              # run all 20 cases, print summary
./brain benchmark --verbose    # show per-case results
./brain benchmark --baseline   # save current results as baseline
./brain benchmark --compare    # compare current vs saved baseline
```

Output:
```
Brain Benchmark — 20 test cases
────────────────────────────────────────────────────────
  Recall@1:       72.2%
  Recall@3:       88.9%
  Recall@5:       88.9%
  Gap detection:  50.0%
  Avg tokens:     2,258   per query
  Avg latency:     746ms

By category:
  research:   3/3  (100%)
  factual:    8/9  ( 89%)
  bug:        3/3  (100%)
  decision:   2/3  ( 67%)
```

Test cases live in `internal/bench/testcases.json` — edit to match your brain's actual content.

### Semantic Deduplication

Before storing a new memory's embedding, brain checks cosine similarity against all existing memories. If similarity ≥ threshold, the vectors are merged using EMA (0.8×old + 0.2×new, L2-normalized) and the duplicate is dropped. Requires `vector.enabled: true`.

Enabled automatically when `consolidation.dedup_threshold` is set (default: 0.85):

```yaml
consolidation:
  dedup_threshold: 0.85   # merge memories this similar (0 = disable)
```

### Auto Fact Extraction

When you call `remember()` with content ≥ 100 chars, brain fires an async qwen3:8b call to extract 3–5 atomic facts and saves them as separate memories tagged `extracted`. This gives brain structured facts alongside raw chunks — improving recall precision.

**Requires:** Ollama + qwen3:8b + `episode.mode` not set to `none`.

```yaml
episode:
  mode: "regex+llm"
  model: "qwen3:8b"
  ollama_url: "http://localhost:11434"
  extract_facts: true     # enable atomic fact extraction on remember()
```

Example — after `remember("Migrated ETL from Airflow to Prefect. Main reason: better dynamic workflow support. Prefect agents on Kubernetes via Helm 2.14.")`:
```
Stored: raw chunk (original)
Stored: "ETL pipeline migrated from Airflow to Prefect"   [extracted]
Stored: "Prefect chosen for better dynamic workflow support"  [extracted]
Stored: "Prefect agents deployed on Kubernetes via Helm chart 2.14"  [extracted]
```

### Gap-Driven Re-ingestion

Every Sunday at 4am, brain queries recent knowledge gaps (low-score recall queries) and automatically triggers scheduler jobs whose tags match the gap keywords — proactively filling weak spots without manual intervention.

No configuration needed — runs automatically when scheduler jobs are configured. To trigger manually:
```bash
# Trigger via MCP
> list_gaps          # see current knowledge gaps
> trigger_job <name> # manually trigger a specific job
```

### Engrams (Auto Work-Burst Digest)

After N `remember()` calls within a burst window (default: 3 calls in 15 minutes), brain automatically saves a structured digest to the sessions table — no LLM call, instant, deterministic.

```
User calls remember() 3 times in 15 minutes →

Engram [10:42]:
• Fixed ClickHouse Enum NULL trap in daily_customer table.
• Decided to use ReplacingMergeTree for SCD Type 2 history.
• Prefect migration complete, agents on Kubernetes Helm 2.14.
```

Next session, `recent_sessions()` surfaces the engram automatically — Claude picks up exactly where you left off without you having to remember to call `save_session()`.

```yaml
engram:
  enabled: true
  min_remembers_to_trigger: 3   # N remembers to trigger
  burst_window_minutes: 15       # within this window = one burst
  project: ""                    # optional project tag
```

### Token Budget Tracking

Brain estimates how many tokens it injects into Claude per session across three categories: recall results, stored memories, and extracted facts. Visible in `brain_status`, in the web UI header as a live budget pill (green → amber at 75% → red at 100% of `warn_threshold`), and logged when the threshold is exceeded. The `warn_threshold` is also returned as `budget` in `/stats` → `tokens`, which is what the UI pill reads.

```
🧠 Brain Status
  Memories:     4,078
  ...

  Session tokens (est.)
    Recall:      3,240
    Store:         480
    Extracted:     320
    Total:       4,040  ($0.0121)
    Session age: 47 min
```

```yaml
token_tracking:
  enabled: true
  warn_threshold: 10000   # log warning when session tokens exceed this
```

### Cross-Brain Federation

Query multiple brain instances in a single `recall()` — results are merged via RRF before Claude sees them. Zero extra tokens.

```yaml
federation:
  peers:
    - "http://localhost:8081"   # another brain instance
    - "http://localhost:8082"   # yet another
  timeout_ms: 500               # per-peer timeout; slow/down peers are skipped
```

Each brain stays fully independent. Federation is read-only at query time — no shared state, no file locking.

---

## Phase 3 — Advanced Memory

Six enhancements that make recall relational, time-aware, trust-weighted, self-checking, and self-tuning. **All are opt-in via config** — defaults keep recall behaviour unchanged until you enable them. Features that call the LLM are off by default.

### Knowledge Graph (P12)

Extracts `(entity, relation, entity)` triples from each `remember()` and stores them alongside memories. Relational queries (containing cues like *affect, depend, related, because, between*) get a one-hop expansion: the brain follows the graph from the seed results to connected memories — answering multi-hop questions no single memory contains.

```yaml
kg:
  enabled: false           # async triple extraction + relational expansion
  model: "qwen3:8b"        # local Ollama model for extraction
  expand_limit: 3          # max memories added by one-hop expansion
  min_content_len: 100     # skip extraction below this length
```

Triples live in `kg_entities` / `kg_relations` tables — they are **not** injected into recall context, so they add zero recall tokens. Extraction is async (fire-and-forget) and runs on a long-timeout client, since a local model can take a while per call.

Explore the graph visually in the web UI's **🕸 Graph** tab, backed by `GET /graph` (top entities by mention count plus the relations among them).

### Source-Trust Weighting (P16)

Every memory carries a `source_tier` used as a final ranking multiplier, so verified knowledge outranks scraped guesses:

| Tier | Multiplier | Assigned to |
|---|---|---|
| `owner-confirmed` | ×1.30 | facts saved via `remember()` |
| `primary` | ×1.15 | official docs, papers, source code |
| `derived` | ×1.00 | consolidation / extraction output (neutral) |
| `auto-web` | ×0.80 | web-scraped content |
| `unverified` | ×0.60 | flagged by the consistency auditor |

```yaml
trust:
  enabled: false   # when off, source_tier is recorded but never affects ranking
```

### Bitemporal Validity (P14)

Each memory has `valid_from` / `valid_until`. Recall returns currently-valid memories by default; pass `?as_of=YYYY-MM-DD` (or an RFC3339 timestamp) to ask *"what was true then"* — superseded facts that were valid at that instant resurface. Reconsolidation closes a memory's validity interval when it's superseded, recording when knowledge stopped being true. No config — always on, neutral by default.

```bash
curl "http://localhost:8080/recall?q=pipeline+engine&as_of=2026-04-01"
```

### Consistency Auditor (P15)

A nightly worker samples memory pairs that share a knowledge-graph entity and asks the LLM whether they contradict. Conflicts are **flagged for review, never auto-resolved** — read them via `GET /conflicts`.

```yaml
auditor:
  enabled: false          # LLM cost — off by default
  cron: "0 0 5 * * *"     # nightly at 5am
  model: "qwen3:8b"
  max_pairs: 50           # candidate pairs checked per run
```

### Cross-Encoder Reranking (P13)

After hybrid search, an optional LLM pass re-scores the top-N candidate pool by relevance to the query, then truncates to `top_k` — improving Recall@1. On any error it falls back to the original RRF order.

```yaml
rerank:
  enabled: false   # adds one LLM call per recall — off by default
  model: "qwen3:8b"
  top_n: 20        # candidate pool size to rerank before truncating
```

> Reranking calls the LLM on every recall. With a slow local model this makes recall non-interactive — enable only with a fast model or for batch use.

### Self-Tuning Weights (P17)

`./brain tune` treats the benchmark as a fitness function and searches the boost-weight space (recency, popularity, tag boost, decay) by coordinate descent, then **proposes** a config diff with the measured Recall@K delta. It never writes config and has no side effects (text-only search, no embeddings, no hit increments).

```bash
./brain tune   # prints current vs tuned Recall@K and a proposed search: block
```

---

## Phase 4 — Grounded, Cheap, Smarter

Six more enhancements focused on three goals: make recall **smarter**, keep it from **hallucinating**, and stay **cost-optimal**. The guiding rule: **no synchronous LLM call at read time** — every Phase 4 feature is either pure-math (embeddings/SQL/graph) or runs as a nightly/offline job. Cheap features are on by default; LLM-heavy ones are opt-in.

### Semantic Recall Cache (P19)

Caches each recall result keyed by the query embedding. A repeat or near-duplicate query (cosine ≥ `cosine_threshold`, with an exact normalized-query fallback) is served from cache — no search, no rerank. The cache is invalidated automatically on **any** memory mutation (a store version bump) and after `ttl_seconds`, and is cleared on startup, so it never serves stale results.

```yaml
cache:
  enabled: true            # on by default — pure-math, no LLM
  ttl_seconds: 3600
  cosine_threshold: 0.95   # semantic-hit similarity threshold
```

### Read-Time Contradiction Flag (P20)

If a recall result set contains two memories the consistency auditor (P15) already flagged as conflicting, recall appends an inline ⚠️ warning so Claude verifies before relying on a contradicted fact. Reuses the existing `conflicts` table — one indexed lookup, no LLM. Always on.

### Explicit Usefulness Signal (P24)

`times_hit` records what was *retrieved*; `used_count` records what was *actually used in an answer*. Call the `mark_used` MCP tool with the IDs you relied on, and those memories get a ranking boost (distinct from popularity). Explicit signal only — never inferred.

```yaml
search:
  used_boost_weight: 0.15  # boost on used_count (0 = off)
```

### Bounded Multi-Hop Knowledge Graph (P23)

Extends the P12 one-hop expansion to 2–3 hops for relational queries, budgeted so cost stays bounded (depth cap + per-hop fan-out + total memory budget). Pure graph walk — no LLM. `max_hops: 1` keeps the original one-hop behaviour.

```yaml
kg:
  max_hops: 2          # 1 = single-hop (default); 2-3 enables multi-hop reasoning
  expand_budget: 50    # max memory IDs visited across all hops
```

### Offline Rerank for Frequent Queries (P22)

The cross-encoder reranker (P13) is too slow to run interactively on a local model. This job runs it **nightly** over the most frequent queries (from the query-frequency log) and stores the improved order in the P19 cache — so those queries get reranked precision for free at read time, with zero interactive latency.

```yaml
offline_rerank:
  enabled: false       # nightly LLM cost — opt-in
  cron: "0 15 4 * * *" # 4:15am, after nightly ingestion settles
  top_queries: 50      # most-frequent queries to precompute
```

> The reranked order lives in the recall cache, so it's invalidated by writes like any cache entry — most useful when daytime writes are infrequent (ingestion is batched at night).

### Groundedness Sampler & Band Calibration (P21)

A nightly worker samples frequent queries, asks the LLM whether each query's top recalled memory is actually relevant, and **proposes** recall-band thresholds (`stable` / `uncertain` / `gap`) based on measured relevance per band. Propose-only — it logs a suggested config diff and never writes config (same discipline as `brain tune`).

```yaml
groundedness:
  enabled: false       # nightly LLM cost — opt-in
  cron: "0 0 4 * * *"  # 4am
  model: "qwen3:8b"
  sample_size: 30      # queries judged per run
```

> The brain never sees Claude's final answer, so P21 judges *relevance of the top result to the query*, not answer-faithfulness. Read the proposal in the logs (`📊 Groundedness PROPOSAL …`) and apply thresholds manually if they make sense.

---

## Phase 5 — Skills & Self-Describing Memory

Make the brain *self-describing*, give it *procedural* memory, and make it disciplined about what it admits and keeps. All pure-structure / write-time — no synchronous LLM at read time.

### Self-Describing Index (P25)

`brain_index` returns an ultra-compact map of what the brain knows — top topics (by tag frequency), available skills, and red-line rules — for under 1k tokens. Call it at session start to *discover* what's knowable before you `recall()`. Keyword → pointer only, no how-to detail; computed on demand from active memories, always fresh.

### Skill / SOP Layer (P26)

Memories tagged `skill` are first-class procedures: save a hard-won "how to X" (trigger keywords + preconditions + pitfalls, not a full tutorial) with `remember(..., tags=["skill"])`, list them with `list_skills`, and they surface in the index. The brain *stores and recalls* skills; execution stays with Claude. Skills are protected from dedup (below).

### Write-Time Axiom Guards (P27)

The "No Volatile State" axiom, enforced cheaply at the write path (regex, no LLM): short content that is predominantly ephemeral — timestamps, PIDs, session IDs, `/tmp` paths — is flagged with a `volatile-flagged` tag and logged, so junk is distinguishable and prunable. (`remember()` is already owner-confirmed trust, so the "verified-only" half is satisfied.) Currently flag-and-log, not hard-reject — tune patterns before enforcing.

### Sanctity of Verified Data (P28)

The brain has no score-based GC; its one silent-loss path is semantic dedup, which drops a new memory in favour of an older near-duplicate. The guard: **dedup never drops a higher-trust or skill memory.** A deliberate owner-confirmed `remember()` is no longer discarded in favour of a lower-trust (e.g. auto-web) duplicate — what you confirmed survives.

---

## Memory Architecture

Brain implements 5 memory layers:

```
┌─────────────────────────────────────────────────────────┐
│                    MEMORY LAYERS                        │
│                                                         │
│  Working Memory    → current conversation (Claude's     │
│  (in-context)        context window)                    │
│                                                         │
│  Short-term        → recent sessions with TTL           │
│  (sessions table)    save_session / recent_sessions     │
│                                                         │
│  Long-term         → all facts, docs, articles          │
│  (memories table)    remember / recall / ingest_url     │
│                                                         │
│  Episodic          → event timeline (decisions, bugs,   │
│  (episodes table)    discoveries) — auto-detected       │
│                      log_episode / recall_episodes      │
│                                                         │
│  Semantic          → vector embeddings for concept-     │
│  (embeddings table)  level similarity (optional Ollama) │
└─────────────────────────────────────────────────────────┘
```

### Short-term Memory (Sessions)

Sessions store conversation summaries with a TTL (default 7 days):

```
# At session end
> save_session summary: "Worked on daily_customer aggregating layer.
  Decided to use ReplacingMergeTree. Fixed Enum NULL trap."
  project: "my-project"
  topics: ["clickhouse", "daily_customer", "scd"]

# At next session start
> recent_sessions project: "my-project"
```

### Episodic Memory (Event Timeline)

Episodes are logged automatically when you `remember()` significant content. You can also log manually:

```
# Manual log
> log_episode event_type: "decision"
  title: "Use ReplacingMergeTree for daily_customer"
  description: "Chose over AggregatingMergeTree because SCD Type 2 history is needed"
  project: "my-project"
  entities: ["daily_customer", "ReplacingMergeTree"]

# Recall past decisions
> recall_episodes project: "my-project" event_type: "decision"

# View full project timeline (last 30 days)
> episode_timeline project: "my-project" days: 30
```

Event types: `decision` | `bug` | `discovery` | `meeting` | `architecture` | `lesson` | `change`

---

## How Search Works

```
query
  ├── BM25 (FTS5)      → keyword relevance, porter stemming
  ├── TF-IDF           → rare/important term weighting
  ├── Trigram          → fuzzy / partial word matching
  └── Vector (Ollama)  → semantic similarity (optional)
            ↓
         RRF merge     → Reciprocal Rank Fusion across all 4 methods
            ↓
      Recency boost    → newer memories score higher
      Popularity boost → frequently recalled memories score higher
      Tag boost        → priority tags (decision, important) = 1.5× score
      Confidence mult  → authoritative ×1.30 … new ×0.85 … deprecated ×0
      Decay            → older memories fade: score × exp(−λ × age_days)
      Source diversity → max 2 chunks per URL
            ↓
         Top 5 results → ~3,000–8,000 tokens into context
```

If federation peers are configured, their ranked results are merged with local results via a second RRF pass before Top 5 is selected.

**Expected Recall@5**: ~80% (BM25+TF-IDF+Trigram) → ~90% with vector enabled.

---

## Token Efficiency

Brain uses ~3,250 tokens per recall vs loading everything into context:

| Approach | Tokens/message | Quality |
|---|---|---|
| No brain | ~700 | ❌ hallucinated answers |
| Brain (top-5 recall) | ~3,250 | ✅ grounded, accurate |
| Full context (all memories) | ~350,000+ | ❌ context overflow |

Adding vector search costs only ~120 extra tokens (compute stays inside the brain binary).

---

## Adding Sources

**RSS feed:**
```yaml
scheduler:
  jobs:
    - name: "hacker_news"
      type: "rss"
      url: "https://news.ycombinator.com/rss"
      cron: "0 7 * * *"
      enabled: true
      tags: ["news", "tech"]
```

**Website crawl:**
```yaml
    - name: "go_docs"
      type: "url"
      url: "https://go.dev/doc/"
      cron: "0 6 * * 1"    # every Monday at 6am
      enabled: true
      depth: 2
      tags: ["golang", "docs"]
```

**Cron format:**
```
"0 * * * *"      every hour
"0 6 * * *"      daily at 6am
"*/30 * * * *"   every 30 minutes
"0 8 * * 1"      every Monday at 8am
```

---

## Synonyms

Brain ships with ~170 built-in synonyms covering AI/ML, data engineering, databases, cloud, security, and more. They live in SQLite — editable at runtime.

```
> add_synonym term: "k8s" alias: "kubernetes"
> add_synonym term: "myapp" alias: "internal service name"
> remove_synonym term: "k8s" alias: "kubernetes"
> list_synonyms
```

---

## File Structure

```
brain/
├── install.sh          # installer (run this first)
├── config.yaml         # all configuration
├── main.go             # entry point
├── brain.db            # SQLite database (auto-created) — BACK THIS UP
├── brain               # compiled binary (auto-created)
└── internal/
    ├── api/            # HTTP API server + brain-ui.html (embedded)
    ├── bench/          # recall quality benchmark (testcases.json + runner)
    ├── confidence/     # SMART confidence state machine (per-memory states)
    ├── config/         # config loading
    ├── consolidation/  # sleep-phase consolidation worker
    ├── crawler/        # URL + RSS crawler
    ├── mcp/            # MCP server for Claude Code
    ├── scheduler/      # cron + reembed + episode detection + fact extraction + gap reingestion
    └── store/          # SQLite store + hybrid search + decay + semantic dedup
```

---

## Backup

Brain stores everything in one file:
```bash
cp brain.db brain.db.backup
```

---

## Upgrading

After pulling new code:
```bash
./install.sh        # rebuilds binary + reindexes
```

Or manually:
```bash
go build -ldflags="-s -w" -o brain .
./brain reindex     # rebuild TF-IDF + Trigram indexes
./brain reembed     # generate embeddings for any memories missing them (requires Ollama)
```

---

## Troubleshooting

**Brain server not running:**
```
> Show brain status → "Brain server not running. Start with: ./brain serve"
```
Solution: run `./brain serve` in a terminal and keep it open.

**MCP not connecting:**
Check `.mcp.json` exists in your project root with the correct binary path:
```bash
cat ../.mcp.json
```

**0 chunks ingested from a site:**
The site likely renders content via JavaScript (Next.js/React). Switch to `type: "url"` with `depth: 1` instead of `type: "rss"`.

**Recall misses relevant content:**
Run `./brain reindex` to rebuild TF-IDF + Trigram indexes. Check ingestion history with the `history` tool.

**Episode LLM not detecting events:**
Make sure `qwen3:8b` is pulled and Ollama is running:
```bash
ollama list            # should show qwen3:8b
ollama serve           # start if not running
```
Check the `episode:` section is uncommented in `config.yaml` with `mode: "regex+llm"`.

**Memories missing vector embeddings:**
If `background_reembed: true`, brain fills gaps automatically every 5 minutes. To bulk-backfill immediately:
```bash
./brain reembed
```

**Benchmark fails with "brain server not running":**
Brain serve must be running before the benchmark can query it:
```bash
./brain serve &    # start in background
./brain benchmark
```

**All recalls return `uncertain` or `gap` (low scores):**
Your brain may have few memories on the queried topics. Run the scheduler jobs to ingest more content, then try again. Also check `uncertain_threshold` — if set too low, all results appear as `uncertain`.

**Consolidation not running:**
Consolidation requires both `vector.enabled: true` and Ollama running. Check:
```bash
ollama list            # should show qwen3:8b and nomic-embed-text
```
Then trigger manually: `> trigger_consolidation`

**Fact extraction not firing:**
Check `episode.extract_facts: true` is set and `episode.mode` is not `none`. Extraction only fires for content ≥ 100 chars. Check Ollama is running with qwen3:8b:
```bash
ollama list            # should show qwen3:8b
```

**Too many near-duplicate memories:**
Lower `consolidation.dedup_threshold` (e.g. `0.80`) for more aggressive dedup. Raise it (e.g. `0.92`) to only merge near-identical content. Set to `0` to disable entirely.

---

## Architecture

```
Claude Code (MCP client)
      ↕ stdio
brain mcp          ← MCP server
      ↕ HTTP
brain serve        ← API + scheduler + background reembed + episode detection
                     + sleep-phase consolidation + confidence sweep (nightly)
      ↕
  brain.db         ← SQLite (memories + FTS5 + TF-IDF + trigrams + embeddings + episodes)
```

---

Built with Go, SQLite FTS5, and zero external AI dependencies for core search.
Optional Ollama for vector search (`nomic-embed-text`), LLM episode classification, consolidation, and reconsolidation (`qwen3:8b`).
