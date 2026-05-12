# Brain — Local AI Memory for Claude Code
> Codename: **simple-brain**

Give Claude a persistent, searchable memory that grows smarter every day.
No Docker. No paid API keys. Just SQLite + optional local Ollama for vector search and LLM episode detection.

---

## What it does

Brain is a local RAG (Retrieval-Augmented Generation) system that connects to Claude Code via MCP.

```
RSS feeds & URLs → crawl daily → store in SQLite → recall on demand → smarter Claude
```

- **Remembers** anything you ask it to save
- **Recalls** relevant memories before answering questions
- **Learns** from articles, blogs, and docs automatically on a schedule
- **Hybrid search**: BM25 + TF-IDF + Trigram + RRF + optional Vector (Ollama)
- **Memory decay**: older memories fade naturally — stale decisions don't pollute recall
- **Auto-episode detection**: bugs, decisions, and discoveries are logged automatically
- **Full memory architecture**: working, short-term, long-term, episodic, semantic
- **100% local** — your data never leaves your machine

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
- Optionally pull `phi3:mini` for LLM-based episode detection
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

## MCP Tools Available in Claude

| Tool | Layer | Description |
|---|---|---|
| `brain_status` | Core | Show memory count and health |
| `recall(query)` | Working | Search memories (hybrid BM25 + TF-IDF + Trigram + Vector) |
| `remember(content)` | Long-term | Save new information |
| `ingest_url(url)` | Long-term | Crawl a URL or RSS feed right now |
| `forget(id)` | Long-term | Delete a memory by ID |
| `save_session(summary)` | Short-term | Save session context with TTL (expires after N days) |
| `recent_sessions(project)` | Short-term | Recall recent session summaries — use at session start |
| `log_episode(type, title)` | Episodic | Record a decision, bug, discovery, or meeting |
| `recall_episodes(project, type)` | Episodic | Search past events by project/type/date |
| `episode_timeline(project)` | Episodic | Chronological event timeline for a project |
| `list_jobs` | Scheduler | Show all scheduler jobs and next run times |
| `trigger_job(name)` | Scheduler | Manually run a job immediately |
| `history` | Scheduler | Show recent ingestion history |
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
ollama pull phi3:mini      # ~2.2 GB, one-time download
```

Then uncomment in `config.yaml`:

```yaml
episode:
  mode: "regex+llm"   # regex first, phi3:mini for edge cases (recommended)
  # mode: "regex"     # regex only — no extra model needed
  # mode: "llm"       # full LLM — best entity extraction, slowest
  # mode: "none"      # disable auto-detection entirely
  model: "phi3:mini"
  ollama_url: "http://localhost:11434"
```

**What LLM mode adds:**
- Catches edge cases regex misses ("we switched X to Y" → `[change]`)
- Extracts structured entities: `["daily_customer", "ReplacingMergeTree", "SCD Type 2"]`
- Falls back to regex silently if phi3:mini is unavailable

The LLM call runs async — it never blocks `remember()`.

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
| No brain | ~700 | hallucinated answers |
| Brain (top-5 recall) | ~3,250 | grounded, accurate |
| Full context (all memories) | ~350,000+ | context overflow |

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
    ├── api/            # HTTP API server
    ├── config/         # config loading
    ├── crawler/        # URL + RSS crawler
    ├── mcp/            # MCP server for Claude Code
    ├── scheduler/      # cron + background reembed + episode detection
    └── store/          # SQLite store + hybrid search + decay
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
Make sure `phi3:mini` is pulled and Ollama is running:
```bash
ollama list            # should show phi3:mini
ollama serve           # start if not running
```
Check the `episode:` section is uncommented in `config.yaml` with `mode: "regex+llm"`.

**Memories missing vector embeddings:**
If `background_reembed: true`, brain fills gaps automatically every 5 minutes. To bulk-backfill immediately:
```bash
./brain reembed
```

---

## Architecture

```
Claude Code (MCP client)
      ↕ stdio
brain mcp          ← MCP server
      ↕ HTTP
brain serve        ← API + scheduler + background reembed + episode detection
      ↕
  brain.db         ← SQLite (memories + FTS5 + TF-IDF + trigrams + embeddings + episodes)
```

---

Built with Go, SQLite FTS5, and zero external AI dependencies for core search.
Optional Ollama for vector search (`nomic-embed-text`) and LLM episode classification (`phi3:mini`).