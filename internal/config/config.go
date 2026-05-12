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
	Federation FederationConfig `yaml:"federation"`
	Episode    EpisodeConfig    `yaml:"episode"`
}

type FederationConfig struct {
	Peers     []string `yaml:"peers"`      // HTTP URLs of peer brain instances to query
	TimeoutMs int      `yaml:"timeout_ms"` // per-peer query timeout in ms (default 500)
}

type EpisodeConfig struct {
	Mode      string `yaml:"mode"`       // "regex" (default) | "llm" | "regex+llm" | "none"
	Model     string `yaml:"model"`      // Ollama model for LLM modes (default phi3:mini)
	OllamaURL string `yaml:"ollama_url"` // defaults to vector.ollama_url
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
		cfg.Episode.Model = "phi3:mini"
	}
	if cfg.Episode.OllamaURL == "" {
		cfg.Episode.OllamaURL = cfg.Vector.OllamaURL
	}

	return cfg, nil
}
