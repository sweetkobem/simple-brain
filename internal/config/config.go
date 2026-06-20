package config

import (
	"os"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server     ServerConfig     `yaml:"server"`
	Database   DatabaseConfig   `yaml:"database"`
	Crawler    CrawlerConfig    `yaml:"crawler"`
	Memory     MemoryConfig     `yaml:"memory"`
	Scheduler  SchedulerConfig  `yaml:"scheduler"`
	Search     SearchConfig     `yaml:"search"`
	Vector     VectorConfig     `yaml:"vector"`
	Session    SessionConfig    `yaml:"session"`
	Federation      FederationConfig      `yaml:"federation"`
	Episode         EpisodeConfig         `yaml:"episode"`
	Consolidation   ConsolidationConfig   `yaml:"consolidation"`
	Reconsolidation ReconsolidationConfig `yaml:"reconsolidation"`
	Confidence      ConfidenceConfig      `yaml:"confidence"`
	Engram          EngramConfig          `yaml:"engram"`
	TokenTracking   TokenTrackingConfig   `yaml:"token_tracking"`
	Smart           SmartConfig           `yaml:"smart"`
	Trust           TrustConfig           `yaml:"trust"`
	KG              KGConfig              `yaml:"kg"`
	Auditor         AuditorConfig         `yaml:"auditor"`
	Rerank          RerankConfig          `yaml:"rerank"`
	Cache           CacheConfig           `yaml:"cache"`            // P19
	Groundedness    GroundednessConfig    `yaml:"groundedness"`     // P21
	OfflineRerank   OfflineRerankConfig   `yaml:"offline_rerank"`   // P22
}

// CacheConfig controls the Phase 19 semantic recall cache. Pure-math (embeddings/SQL),
// invalidated on every memory mutation and after TTLSeconds.
type CacheConfig struct {
	Enabled         *bool   `yaml:"enabled"`          // default: true (pointer so unset → on)
	TTLSeconds      int     `yaml:"ttl_seconds"`      // default: 3600
	CosineThreshold float64 `yaml:"cosine_threshold"` // semantic hit threshold (default: 0.95)
}

// On reports whether the recall cache is enabled (defaults to true when unset).
func (c CacheConfig) On() bool { return c.Enabled == nil || *c.Enabled }

// GroundednessConfig controls the Phase 21 nightly groundedness sampler, which
// LLM-judges relevance of sampled recall queries and PROPOSES band thresholds.
type GroundednessConfig struct {
	Enabled    bool   `yaml:"enabled"`     // default: false (propose-only, costs LLM)
	Cron       string `yaml:"cron"`        // default: "0 0 4 * * *" (4am daily)
	Model      string `yaml:"model"`
	OllamaURL  string `yaml:"ollama_url"`
	SampleSize int    `yaml:"sample_size"` // queries judged per run (default: 30)
}

// OfflineRerankConfig controls the Phase 22 nightly job that reranks the most
// frequent queries offline and stores the order in the P19 cache.
type OfflineRerankConfig struct {
	Enabled   bool   `yaml:"enabled"`     // default: false
	Cron      string `yaml:"cron"`        // default: "0 15 4 * * *" (4:15am)
	TopQueries int   `yaml:"top_queries"` // most-frequent queries to precompute (default: 50)
}

// TrustConfig controls Phase 16 source-trust tier weighting. When disabled
// (default), the source_tier column is recorded but never affects ranking.
type TrustConfig struct {
	Enabled bool `yaml:"enabled"`
}

// KGConfig controls the Phase 12 knowledge graph: async triple extraction on
// remember() and one-hop expansion of relational recall queries.
type KGConfig struct {
	Enabled       bool   `yaml:"enabled"`
	Model         string `yaml:"model"`          // Ollama model for triple extraction
	OllamaURL     string `yaml:"ollama_url"`
	ExpandLimit   int    `yaml:"expand_limit"`   // max memories added by expansion (default 3)
	MinContentLen int    `yaml:"min_content_len"` // skip extraction below this length (default 100)
	MaxHops       int    `yaml:"max_hops"`        // P23: graph traversal depth (default 1; 2-3 enables multi-hop)
	ExpandBudget  int    `yaml:"expand_budget"`   // P23: max memory IDs visited across all hops (default 50)
}

// AuditorConfig controls the Phase 15 global consistency auditor (default off).
type AuditorConfig struct {
	Enabled   bool   `yaml:"enabled"`
	Cron      string `yaml:"cron"`      // default: "0 0 5 * * *" (5am daily)
	Model     string `yaml:"model"`
	OllamaURL string `yaml:"ollama_url"`
	MaxPairs  int    `yaml:"max_pairs"` // max candidate pairs checked per run (default 50)
}

// RerankConfig controls the Phase 13 cross-encoder reranking pass (default off).
type RerankConfig struct {
	Enabled   bool   `yaml:"enabled"`
	Model     string `yaml:"model"`
	OllamaURL string `yaml:"ollama_url"`
	TopN      int    `yaml:"top_n"` // candidate pool size to rerank before truncating (default 20)
}

// SmartConfig controls recall-level confidence state machine.
type SmartConfig struct {
	Enabled             bool    `yaml:"enabled"`
	StableThreshold     float64 `yaml:"stable_threshold"`    // top score above this = stable (default 0.15)
	UncertainThreshold  float64 `yaml:"uncertain_threshold"`  // top score below this = gap (default 0.08)
}

// EngramConfig controls automatic work-burst digest capture.
type EngramConfig struct {
	Enabled                bool   `yaml:"enabled"`
	MinRemembersToTrigger  int    `yaml:"min_remembers_to_trigger"` // default: 3
	BurstWindowMinutes     int    `yaml:"burst_window_minutes"`     // default: 15
	Project                string `yaml:"project"`                  // default tag for engram sessions
}

// TokenTrackingConfig controls per-session token usage estimation.
type TokenTrackingConfig struct {
	Enabled       bool  `yaml:"enabled"`
	WarnThreshold int64 `yaml:"warn_threshold"` // log warning when session tokens exceed this (default: 10000)
}

type FederationConfig struct {
	Peers     []string `yaml:"peers"`      // HTTP URLs of peer brain instances to query
	TimeoutMs int      `yaml:"timeout_ms"` // per-peer query timeout in ms (default 500)
}

type EpisodeConfig struct {
	Mode         string `yaml:"mode"`          // "regex" (default) | "llm" | "regex+llm" | "none"
	Model        string `yaml:"model"`         // Ollama model for LLM modes
	OllamaURL    string `yaml:"ollama_url"`    // defaults to vector.ollama_url
	ExtractFacts bool   `yaml:"extract_facts"` // auto-extract atomic facts on remember() (default false)
}

type ConsolidationConfig struct {
	Enabled             bool    `yaml:"enabled"`
	Cron                string  `yaml:"cron"`                 // default: "0 0 3 * * *" (3am daily)
	OllamaURL           string  `yaml:"ollama_url"`
	Model               string  `yaml:"model"`                // default: qwen3:8b
	SimilarityThreshold float64 `yaml:"similarity_threshold"` // default: 0.92
	MinClusterSize      int     `yaml:"min_cluster_size"`     // default: 3
	MinAgeDays          int     `yaml:"min_age_days"`         // default: 7
	GapScoreThreshold   float64 `yaml:"gap_score_threshold"`  // default: 0.05
	DedupThreshold      float64 `yaml:"dedup_threshold"`      // semantic dedup cosine threshold (default: 0.85)
}

// ConfidenceConfig controls SMART confidence state machine thresholds and schedule.
type ConfidenceConfig struct {
	Enabled              bool    `yaml:"enabled"`               // default: true
	SweepCron            string  `yaml:"sweep_cron"`            // default: "0 30 3 * * *" (3:30am after consolidation)
	TentativeMinHits     int     `yaml:"tentative_min_hits"`    // default: 1
	EstablishedMinHits   int     `yaml:"established_min_hits"`  // default: 3
	EstablishedMinDays   float64 `yaml:"established_min_days"`  // default: 3
	AuthoritativeMinHits int     `yaml:"authoritative_min_hits"` // default: 10
	AuthoritativeMinDays float64 `yaml:"authoritative_min_days"` // default: 14
}

type ReconsolidationConfig struct {
	Enabled             bool     `yaml:"enabled"`
	OllamaURL           string   `yaml:"ollama_url"`
	Model               string   `yaml:"model"`
	SimilarityThreshold float64  `yaml:"similarity_threshold"` // default: 0.85
	ApplyToTags         []string `yaml:"apply_to_tags"`        // empty = all tags
}

type VectorConfig struct {
	Enabled               bool   `yaml:"enabled"`
	OllamaURL             string `yaml:"ollama_url"`
	Model                 string `yaml:"model"`
	Dimensions            int    `yaml:"dimensions"`
	BackgroundReembed     bool   `yaml:"background_reembed"`      // auto-embed new memories in serve mode
	ReembedIntervalMinutes int   `yaml:"reembed_interval_minutes"` // how often to check (default 5)
}

type SessionConfig struct {
	TTLDays int `yaml:"ttl_days"`
}

type SearchConfig struct {
	RecencyWeight      float64  `yaml:"recency_weight"`
	PopularityWeight   float64  `yaml:"popularity_weight"`
	TagBoostFactor     float64  `yaml:"tag_boost_factor"`
	BoostedTags        []string `yaml:"boosted_tags"`
	DecayLambda        float64  `yaml:"decay_lambda"`         // base exponential decay rate (0 = disabled)
	DecayLambdaBoosted float64  `yaml:"decay_lambda_boosted"` // faster decay for decision/todo tags
	UsedBoostWeight    float64  `yaml:"used_boost_weight"`    // P24: weight on explicit used_count (0 = disabled)
}

type ServerConfig struct {
	Port int    `yaml:"port"`
	Name string `yaml:"name"`
}

type DatabaseConfig struct {
	Path string `yaml:"path"`
}

type CrawlerConfig struct {
	MaxDepth       int    `yaml:"max_depth"`
	MaxPages       int    `yaml:"max_pages"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
	ChunkSize      int    `yaml:"chunk_size"`
	ChunkOverlap   int    `yaml:"chunk_overlap"`
	UserAgent      string `yaml:"user_agent"`
}

type MemoryConfig struct {
	TopK           int `yaml:"top_k"`
	ResultMaxChars int `yaml:"result_max_chars"` // truncate each result's content (0 = no limit)
}

type SchedulerConfig struct {
	Jobs []JobConfig `yaml:"jobs"`
}

type JobConfig struct {
	Name    string   `yaml:"name"`
	Type    string   `yaml:"type"` // url | rss
	URL     string   `yaml:"url"`
	Cron    string   `yaml:"cron"`
	Enabled bool     `yaml:"enabled"`
	Depth   int      `yaml:"depth"`
	Tags    []string `yaml:"tags"`
}

// SearchLabel returns a human-readable description of the active search stack.
// Single source of truth so /health, /stats, brain_status, and the startup log
// never drift from what SearchHybrid actually runs.
func SearchLabel(vectorEnabled bool) string {
	label := "Hybrid BM25 + TF-IDF + Trigram + RRF"
	if vectorEnabled {
		label += " + Vector (Ollama)"
	}
	return label
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	cfg := &Config{}
	if err := yaml.Unmarshal([]byte(os.ExpandEnv(string(data))), cfg); err != nil {
		return nil, err
	}

	// defaults
	if cfg.Server.Port == 0 {
		cfg.Server.Port = 8080
	}
	if cfg.Server.Name == "" {
		cfg.Server.Name = "brain"
	}
	if cfg.Database.Path == "" {
		cfg.Database.Path = "./brain.db"
	}
	if cfg.Crawler.MaxDepth == 0 {
		cfg.Crawler.MaxDepth = 2
	}
	if cfg.Crawler.MaxPages == 0 {
		cfg.Crawler.MaxPages = 30
	}
	if cfg.Crawler.TimeoutSeconds == 0 {
		cfg.Crawler.TimeoutSeconds = 30
	}
	if cfg.Crawler.ChunkSize == 0 {
		cfg.Crawler.ChunkSize = 400
	}
	if cfg.Crawler.ChunkOverlap == 0 {
		cfg.Crawler.ChunkOverlap = 50
	}
	if cfg.Crawler.UserAgent == "" {
		cfg.Crawler.UserAgent = "AgentBrain/1.0"
	}
	if cfg.Memory.TopK == 0 {
		cfg.Memory.TopK = 5
	}
	// 0 means no limit — default is no truncation (preserves existing behavior)
	// You should set this to ~1500 for large knowledge files
	if cfg.Search.RecencyWeight == 0 {
		cfg.Search.RecencyWeight = 0.3
	}
	if cfg.Search.PopularityWeight == 0 {
		cfg.Search.PopularityWeight = 0.2
	}
	if cfg.Search.TagBoostFactor == 0 {
		cfg.Search.TagBoostFactor = 1.5
	}
	if cfg.Search.BoostedTags == nil {
		cfg.Search.BoostedTags = []string{"important", "decision", "architecture", "todo"}
	}
	if cfg.Vector.OllamaURL == "" {
		cfg.Vector.OllamaURL = "http://localhost:11434"
	}
	if cfg.Vector.Model == "" {
		cfg.Vector.Model = "nomic-embed-text"
	}
	if cfg.Vector.Dimensions == 0 {
		cfg.Vector.Dimensions = 768
	}
	if cfg.Session.TTLDays == 0 {
		cfg.Session.TTLDays = 7
	}
	if cfg.Vector.ReembedIntervalMinutes == 0 {
		cfg.Vector.ReembedIntervalMinutes = 5
	}
	if cfg.Search.DecayLambda == 0 {
		cfg.Search.DecayLambda = 0.003
	}
	if cfg.Search.DecayLambdaBoosted == 0 {
		cfg.Search.DecayLambdaBoosted = 0.008
	}
	if cfg.Federation.TimeoutMs == 0 {
		cfg.Federation.TimeoutMs = 500
	}
	if cfg.Episode.Mode == "" {
		cfg.Episode.Mode = "regex"
	}
	if cfg.Episode.Model == "" {
		cfg.Episode.Model = "qwen3:8b"
	}
	if cfg.Episode.OllamaURL == "" {
		cfg.Episode.OllamaURL = cfg.Vector.OllamaURL
	}
	if cfg.Consolidation.Cron == "" {
		cfg.Consolidation.Cron = "0 0 3 * * *"
	}
	if cfg.Consolidation.Model == "" {
		cfg.Consolidation.Model = "qwen3:8b"
	}
	if cfg.Consolidation.OllamaURL == "" {
		cfg.Consolidation.OllamaURL = cfg.Vector.OllamaURL
	}
	if cfg.Consolidation.SimilarityThreshold == 0 {
		cfg.Consolidation.SimilarityThreshold = 0.92
	}
	if cfg.Consolidation.MinClusterSize == 0 {
		cfg.Consolidation.MinClusterSize = 3
	}
	if cfg.Consolidation.MinAgeDays == 0 {
		cfg.Consolidation.MinAgeDays = 7
	}
	if cfg.Consolidation.GapScoreThreshold == 0 {
		cfg.Consolidation.GapScoreThreshold = 0.05
	}
	if cfg.Consolidation.DedupThreshold == 0 {
		cfg.Consolidation.DedupThreshold = 0.85
	}
	if cfg.Reconsolidation.OllamaURL == "" {
		cfg.Reconsolidation.OllamaURL = cfg.Vector.OllamaURL
	}
	if cfg.Reconsolidation.Model == "" {
		cfg.Reconsolidation.Model = "qwen3:8b"
	}
	if cfg.Reconsolidation.SimilarityThreshold == 0 {
		cfg.Reconsolidation.SimilarityThreshold = 0.85
	}
	if cfg.Confidence.SweepCron == "" {
		cfg.Confidence.SweepCron = "0 30 3 * * *"
	}
	if cfg.Confidence.TentativeMinHits == 0 {
		cfg.Confidence.TentativeMinHits = 1
	}
	if cfg.Confidence.EstablishedMinHits == 0 {
		cfg.Confidence.EstablishedMinHits = 3
	}
	if cfg.Confidence.EstablishedMinDays == 0 {
		cfg.Confidence.EstablishedMinDays = 3
	}
	if cfg.Confidence.AuthoritativeMinHits == 0 {
		cfg.Confidence.AuthoritativeMinHits = 10
	}
	if cfg.Confidence.AuthoritativeMinDays == 0 {
		cfg.Confidence.AuthoritativeMinDays = 14
	}
	if cfg.Engram.MinRemembersToTrigger == 0 {
		cfg.Engram.MinRemembersToTrigger = 3
	}
	if cfg.Engram.BurstWindowMinutes == 0 {
		cfg.Engram.BurstWindowMinutes = 15
	}
	if cfg.TokenTracking.WarnThreshold == 0 {
		cfg.TokenTracking.WarnThreshold = 10000
	}
	if cfg.Smart.StableThreshold == 0 {
		cfg.Smart.StableThreshold = 0.15
	}
	if cfg.Smart.UncertainThreshold == 0 {
		cfg.Smart.UncertainThreshold = 0.08
	}

	// Phase 12: knowledge graph
	if cfg.KG.OllamaURL == "" {
		cfg.KG.OllamaURL = cfg.Vector.OllamaURL
	}
	if cfg.KG.Model == "" {
		cfg.KG.Model = "qwen3:8b"
	}
	if cfg.KG.ExpandLimit == 0 {
		cfg.KG.ExpandLimit = 3
	}
	if cfg.KG.MinContentLen == 0 {
		cfg.KG.MinContentLen = 100
	}
	if cfg.KG.MaxHops == 0 {
		cfg.KG.MaxHops = 1
	}
	if cfg.KG.ExpandBudget == 0 {
		cfg.KG.ExpandBudget = 50
	}

	// Phase 15: consistency auditor
	if cfg.Auditor.Cron == "" {
		cfg.Auditor.Cron = "0 0 5 * * *"
	}
	if cfg.Auditor.Model == "" {
		cfg.Auditor.Model = "qwen3:8b"
	}
	if cfg.Auditor.OllamaURL == "" {
		cfg.Auditor.OllamaURL = cfg.Vector.OllamaURL
	}
	if cfg.Auditor.MaxPairs == 0 {
		cfg.Auditor.MaxPairs = 50
	}

	// Phase 13: cross-encoder reranking
	if cfg.Rerank.Model == "" {
		cfg.Rerank.Model = "qwen3:8b"
	}
	if cfg.Rerank.OllamaURL == "" {
		cfg.Rerank.OllamaURL = cfg.Vector.OllamaURL
	}
	if cfg.Rerank.TopN == 0 {
		cfg.Rerank.TopN = 20
	}

	// Phase 19: semantic recall cache (on by default — pure-math, no LLM)
	if cfg.Cache.TTLSeconds == 0 {
		cfg.Cache.TTLSeconds = 3600
	}
	if cfg.Cache.CosineThreshold == 0 {
		cfg.Cache.CosineThreshold = 0.95
	}

	// Phase 21: groundedness sampler (off by default — costs LLM; propose-only)
	if cfg.Groundedness.Cron == "" {
		cfg.Groundedness.Cron = "0 0 4 * * *"
	}
	if cfg.Groundedness.Model == "" {
		cfg.Groundedness.Model = "qwen3:8b"
	}
	if cfg.Groundedness.OllamaURL == "" {
		cfg.Groundedness.OllamaURL = cfg.Vector.OllamaURL
	}
	if cfg.Groundedness.SampleSize == 0 {
		cfg.Groundedness.SampleSize = 30
	}

	// Phase 22: offline rerank for frequent queries (off by default)
	if cfg.OfflineRerank.Cron == "" {
		cfg.OfflineRerank.Cron = "0 15 4 * * *"
	}
	if cfg.OfflineRerank.TopQueries == 0 {
		cfg.OfflineRerank.TopQueries = 50
	}

	// P24: small default weight on the explicit usefulness signal
	if cfg.Search.UsedBoostWeight == 0 {
		cfg.Search.UsedBoostWeight = 0.15
	}

	return cfg, nil
}
