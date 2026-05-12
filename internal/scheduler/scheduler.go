package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"

	"brain/internal/config"
	"brain/internal/crawler"
	"brain/internal/store"
)

// episodePatterns maps regex patterns to episode types for auto-detection.
// Applied inside Remember() to auto-log episodes without manual intervention.
var episodePatterns = []struct {
	re        *regexp.Regexp
	eventType string
}{
	{regexp.MustCompile(`(?i)\b(fixed|resolved|patched)\b.{0,50}\b(bug|error|issue|panic|crash)\b`), "bug"},
	{regexp.MustCompile(`(?i)\b(bug|error|issue|panic|crash)\b.{0,50}\b(fixed|resolved|patched)\b`), "bug"},
	{regexp.MustCompile(`(?i)\b(decided to|decision:|chose .{0,30} over|going with .{0,30} because)\b`), "decision"},
	{regexp.MustCompile(`(?i)\b(discovered|realized|turns out|found out)\b`), "discovery"},
	{regexp.MustCompile(`(?i)\b(lesson:|learned that|key learning|key takeaway)\b`), "lesson"},
	{regexp.MustCompile(`(?i)\b(migrated? from|refactored? .{0,30} (from|to)|upgraded? from)\b`), "change"},
}

type Scheduler struct {
	cfg           config.SchedulerConfig
	topK          int
	topKMaxChars  int
	searchCfg     config.SearchConfig
	vectorCfg     config.VectorConfig
	sessionCfg    config.SessionConfig
	federationCfg config.FederationConfig
	episodeCfg    config.EpisodeConfig
	store         *store.Store
	crawler       *crawler.Crawler
	cron          *cron.Cron
	http          *http.Client
	federationHTTP *http.Client

	mu       sync.Mutex
	running  map[string]bool
	entryIDs map[string]cron.EntryID
}

func New(cfg config.SchedulerConfig, topK int, searchCfg config.SearchConfig, vectorCfg config.VectorConfig, sessionCfg config.SessionConfig, memoryCfg config.MemoryConfig, federationCfg config.FederationConfig, episodeCfg config.EpisodeConfig, st *store.Store, cr *crawler.Crawler) *Scheduler {
	fedTimeout := time.Duration(federationCfg.TimeoutMs) * time.Millisecond
	return &Scheduler{
		cfg:            cfg,
		topK:           topK,
		topKMaxChars:   memoryCfg.ResultMaxChars,
		searchCfg:      searchCfg,
		vectorCfg:      vectorCfg,
		sessionCfg:     sessionCfg,
		federationCfg:  federationCfg,
		episodeCfg:     episodeCfg,
		store:          st,
		crawler:        cr,
		cron:           cron.New(cron.WithSeconds()),
		http:           &http.Client{Timeout: 30 * time.Second},
		federationHTTP: &http.Client{Timeout: fedTimeout},
		running:        map[string]bool{},
		entryIDs:       map[string]cron.EntryID{},
	}
}

func (s *Scheduler) Start() {
	active := 0
	for _, job := range s.cfg.Jobs {
		if !job.Enabled {
			log.Printf("  ⏸  [%s] disabled", job.Name)
			continue
		}
		j := job
		id, err := s.cron.AddFunc(sixField(j.Cron), func() { s.RunJob(j) })
		if err != nil {
			log.Printf("  ❌ [%s] bad cron %q: %v", j.Name, j.Cron, err)
			continue
		}
		s.entryIDs[j.Name] = id
		log.Printf(" [%s] → %s", j.Name, j.Cron)
		active++
	}
	s.cron.Start()
	log.Printf("Scheduler: %d active jobs", active)

	if s.vectorCfg.Enabled && s.vectorCfg.BackgroundReembed {
		s.startBackgroundReembed()
	}
}

func (s *Scheduler) Stop() {
	ctx := s.cron.Stop()
	<-ctx.Done()
}

// RunJob crawls and ingests one job
func (s *Scheduler) RunJob(job config.JobConfig) {
	s.mu.Lock()
	if s.running[job.Name] {
		s.mu.Unlock()
		log.Printf("[%s] already running", job.Name)
		return
	}
	s.running[job.Name] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.running, job.Name)
		s.mu.Unlock()
	}()

	log.Printf("🔄 [%s] start (%s)", job.Name, job.URL)
	start := time.Now()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	pages, err := s.fetch(ctx, job)
	if err != nil {
		log.Printf("[%s] %v", job.Name, err)
		s.store.LogRun(job.Name, job.URL, "error", err.Error(), 0)
		s.store.UpdateJobState(job.Name, "error")
		return
	}

	tags := strings.Join(job.Tags, ",")
	saved := s.ingest(pages, tags)

	log.Printf("[%s] %d pages → %d saved (%s)", job.Name, len(pages), saved, time.Since(start).Round(time.Millisecond))
	s.store.LogRun(job.Name, job.URL, "success", "", saved)
	s.store.UpdateJobState(job.Name, "success")
}

func (s *Scheduler) fetch(ctx context.Context, job config.JobConfig) ([]crawler.Page, error) {
	switch job.Type {
	case "rss":
		return s.crawler.CrawlRSS(ctx, job.URL)
	case "url":
		return s.crawler.CrawlURL(ctx, job.URL, job.Depth)
	default:
		return nil, fmt.Errorf("unknown type: %s", job.Type)
	}
}

func (s *Scheduler) ingest(pages []crawler.Page, tags string) int {
	saved := 0
	for _, page := range pages {
		for _, ch := range page.Chunks {
			if len(strings.TrimSpace(ch)) < 50 {
				continue
			}
			exists, _, _ := s.store.HashExists(ch)
			if exists {
				continue
			}
			id := uuid.New().String()
			if err := s.store.Save(id, ch, page.URL, tags); err != nil {
				log.Printf(" save error: %v", err)
				continue
			}
			s.store.IndexMemory(id, ch)
			if s.vectorCfg.Enabled {
				go s.embedAndStore(id, ch)
			}
			saved++
		}
	}
	return saved
}

// ---- Public API (used by HTTP + MCP) ---------------------------------------

func (s *Scheduler) Recall(query string, topK int) ([]store.Memory, error) {
	if topK <= 0 {
		topK = s.topK
	}

	// 1. Local search: vector + hybrid BM25/TF-IDF/Trigram/RRF/decay
	var vecResults []store.Memory
	if s.vectorCfg.Enabled {
		if vec, err := s.getEmbedding(query); err == nil {
			fetchK := topK * 4
			if fetchK < 20 {
				fetchK = 20
			}
			vecResults, _ = s.store.SearchVector(vec, fetchK)
		}
	}

	localResults, err := s.store.SearchHybrid(query, topK, store.BoostConfig{
		RecencyWeight:      s.searchCfg.RecencyWeight,
		PopularityWeight:   s.searchCfg.PopularityWeight,
		TagBoostFactor:     s.searchCfg.TagBoostFactor,
		BoostedTags:        s.searchCfg.BoostedTags,
		DecayLambda:        s.searchCfg.DecayLambda,
		DecayLambdaBoosted: s.searchCfg.DecayLambdaBoosted,
	}, vecResults)
	if err != nil {
		return nil, err
	}

	// 2. Federation: fan out to peers in parallel, re-rank with RRF
	results := localResults
	if len(s.federationCfg.Peers) > 0 {
		fetchK := topK * 3
		if fetchK < 15 {
			fetchK = 15
		}
		allLists := [][]store.Memory{localResults}
		ch := make(chan []store.Memory, len(s.federationCfg.Peers))
		for _, peer := range s.federationCfg.Peers {
			go func(p string) {
				r, err := s.fetchPeerRecall(p, query, fetchK)
				if err != nil {
					log.Printf(" federation [%s]: %v", p, err)
					ch <- nil
					return
				}
				ch <- r
			}(peer)
		}
		for range s.federationCfg.Peers {
			if r := <-ch; len(r) > 0 {
				allLists = append(allLists, r)
			}
		}
		if len(allLists) > 1 {
			results = federationRRF(allLists, topK)
		}
	}

	// 3. Post-processing: increment local hits (no-ops for peer IDs), truncate
	for i := range results {
		s.store.IncrementHit(results[i].ID)
		if s.topKMaxChars > 0 && len(results[i].Content) > s.topKMaxChars {
			results[i].Content = results[i].Content[:s.topKMaxChars] + "…"
		}
	}
	return results, nil
}

// fetchPeerRecall queries a federation peer's recall endpoint.
func (s *Scheduler) fetchPeerRecall(peer, query string, topK int) ([]store.Memory, error) {
	u := fmt.Sprintf("%s/recall?q=%s&top_k=%d", peer, url.QueryEscape(query), topK)
	resp, err := s.federationHTTP.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var results []store.Memory
	if err := json.NewDecoder(resp.Body).Decode(&results); err != nil {
		return nil, err
	}
	return results, nil
}

// federationRRF merges multiple ranked result lists using Reciprocal Rank Fusion.
// Uses rank position (not raw scores) so results from different brains are comparable.
func federationRRF(lists [][]store.Memory, topK int) []store.Memory {
	const rrfK = 60.0
	scores := map[string]float64{}
	memCache := map[string]store.Memory{}

	for _, list := range lists {
		for rank, m := range list {
			scores[m.ID] += 1.0 / (rrfK + float64(rank+1))
			if _, exists := memCache[m.ID]; !exists {
				memCache[m.ID] = m
			}
		}
	}

	type scored struct {
		id    string
		score float64
	}
	ranked := make([]scored, 0, len(scores))
	for id, sc := range scores {
		ranked = append(ranked, scored{id, sc})
	}
	sort.Slice(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })

	results := make([]store.Memory, 0, topK)
	for _, s := range ranked {
		if len(results) >= topK {
			break
		}
		m := memCache[s.id]
		m.Score = float32(s.score)
		results = append(results, m)
	}
	return results
}

func (s *Scheduler) Remember(content, source string, tags []string) (string, error) {
	exists, id, _ := s.store.HashExists(content)
	if exists {
		return id, nil
	}
	id = uuid.New().String()
	if err := s.store.Save(id, content, source, strings.Join(tags, ",")); err != nil {
		return "", err
	}
	s.store.IndexMemory(id, content)
	if s.vectorCfg.Enabled {
		go s.embedAndStore(id, content)
	}
	go s.detectAndLogEpisode(content, source)
	return id, nil
}

func (s *Scheduler) IngestURL(url string, depth int, tags []string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	var pages []crawler.Page
	var err error
	if crawler.IsRSS(url) {
		pages, err = s.crawler.CrawlRSS(ctx, url)
	} else {
		pages, err = s.crawler.CrawlURL(ctx, url, depth)
	}
	if err != nil {
		return 0, err
	}

	saved := s.ingest(pages, strings.Join(tags, ","))
	s.store.LogRun("manual", url, "success", "", saved)
	return saved, nil
}

func (s *Scheduler) Forget(id string) error {
	return s.store.Delete(id)
}

func (s *Scheduler) TriggerJob(name string) error {
	for _, job := range s.cfg.Jobs {
		if job.Name == name {
			go s.RunJob(job)
			return nil
		}
	}
	return fmt.Errorf("job %q not found", name)
}

func (s *Scheduler) ListJobs() []map[string]interface{} {
	entries := s.cron.Entries()
	nextRun := map[cron.EntryID]time.Time{}
	lastRun := map[cron.EntryID]time.Time{}
	for _, e := range entries {
		nextRun[e.ID] = e.Next
		lastRun[e.ID] = e.Prev
	}

	s.mu.Lock()
	running := map[string]bool{}
	for k, v := range s.running {
		running[k] = v
	}
	s.mu.Unlock()

	var jobs []map[string]interface{}
	for _, job := range s.cfg.Jobs {
		j := map[string]interface{}{
			"name":    job.Name,
			"type":    job.Type,
			"url":     job.URL,
			"cron":    job.Cron,
			"enabled": job.Enabled,
			"tags":    job.Tags,
			"running": running[job.Name],
		}
		if id, ok := s.entryIDs[job.Name]; ok {
			if t := nextRun[id]; !t.IsZero() {
				j["next_run"] = t.Format(time.RFC3339)
			}
			if t := lastRun[id]; !t.IsZero() {
				j["last_run"] = t.Format(time.RFC3339)
			}
		}
		jobs = append(jobs, j)
	}
	return jobs
}

// ---- Background Reembed ----------------------------------------------------

// startBackgroundReembed runs a goroutine that embeds memories missing vectors.
// Runs once at startup (to catch any gap), then on a ticker interval.
func (s *Scheduler) startBackgroundReembed() {
	interval := time.Duration(s.vectorCfg.ReembedIntervalMinutes) * time.Minute
	log.Printf("Background reembed: running now, then every %d min", s.vectorCfg.ReembedIntervalMinutes)
	go func() {
		s.runIncrementalReembed()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for range ticker.C {
			s.runIncrementalReembed()
		}
	}()
}

// runIncrementalReembed embeds all memories that don't have a vector yet.
// Sequential to avoid overwhelming Ollama. Stops on first Ollama error.
func (s *Scheduler) runIncrementalReembed() {
	memories, err := s.store.AllMemories()
	if err != nil {
		return
	}
	count := 0
	for _, m := range memories {
		already, _ := s.store.HasEmbedding(m.ID)
		if !already {
			vec, err := s.getEmbedding(m.Content)
			if err != nil {
				break // Ollama is likely down — stop until next tick
			}
			if err := s.store.StoreEmbedding(m.ID, vec, s.vectorCfg.Model); err != nil {
				continue
			}
			count++
		}
	}
	if count > 0 {
		log.Printf("Background reembed: embedded %d memories", count)
	}
}

// ---- Auto-Episode Detection ------------------------------------------------

// detectAndLogEpisode auto-logs an episode from remembered content.
// Mode is controlled by episodeCfg.Mode: "regex", "llm", "regex+llm", or "none".
// Called async from Remember() — fire and forget.
func (s *Scheduler) detectAndLogEpisode(content, source string) {
	if s.episodeCfg.Mode == "none" {
		return
	}

	var eventType, title string
	var entities []string
	var detected bool

	switch s.episodeCfg.Mode {
	case "llm":
		eventType, title, entities, detected = s.classifyEpisodeLLM(content)

	case "regex+llm":
		// Regex first (instant), LLM only when regex finds nothing
		for _, p := range episodePatterns {
			if p.re.MatchString(content) {
				eventType, title, detected = p.eventType, extractEpisodeTitle(content), true
				break
			}
		}
		if !detected {
			eventType, title, entities, detected = s.classifyEpisodeLLM(content)
		}

	default: // "regex"
		for _, p := range episodePatterns {
			if p.re.MatchString(content) {
				eventType, title, detected = p.eventType, extractEpisodeTitle(content), true
				break
			}
		}
	}

	if !detected {
		return
	}
	id := uuid.New().String()
	if err := s.store.LogEpisode(id, "", eventType, title, content, entities); err == nil {
		log.Printf("Auto-episode [%s]: %s", eventType, title)
	}
}

// classifyEpisodeLLM sends content to a local Ollama model for structured classification.
// Returns empty strings and false if Ollama is unreachable or the response can't be parsed.
func (s *Scheduler) classifyEpisodeLLM(content string) (eventType, title string, entities []string, detected bool) {
	prompt := fmt.Sprintf(`Classify this memory. Reply with valid JSON only — no explanation, no markdown fences.

Memory: %q

Reply format:
{"is_episode":true,"type":"bug|decision|discovery|lesson|change","title":"one-line summary max 100 chars","entities":["key","entities"]}

Rules:
- is_episode=true ONLY for specific events: a bug fixed, decision made, something discovered, lesson learned, or a change applied
- is_episode=false for general facts, documentation, articles, code snippets, or vague statements
- entities: extract specific names (tables, services, tools, functions) mentioned`, content)

	body, _ := json.Marshal(map[string]interface{}{
		"model":  s.episodeCfg.Model,
		"prompt": prompt,
		"stream": false,
	})
	resp, err := s.http.Post(s.episodeCfg.OllamaURL+"/api/generate", "application/json", bytes.NewReader(body))
	if err != nil {
		return "", "", nil, false
	}
	defer resp.Body.Close()

	var ollamaResp struct {
		Response string `json:"response"`
	}
	data, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(data, &ollamaResp); err != nil {
		return "", "", nil, false
	}

	var result struct {
		IsEpisode bool     `json:"is_episode"`
		Type      string   `json:"type"`
		Title     string   `json:"title"`
		Entities  []string `json:"entities"`
	}
	if err := json.Unmarshal([]byte(extractJSON(ollamaResp.Response)), &result); err != nil {
		return "", "", nil, false
	}
	if !result.IsEpisode || result.Type == "" || result.Title == "" {
		return "", "", nil, false
	}
	return result.Type, result.Title, result.Entities, true
}

// extractJSON finds the first {...} block in a string — handles models that wrap
// JSON in markdown code fences or add explanatory text around it.
func extractJSON(s string) string {
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start == -1 || end == -1 || end <= start {
		return s
	}
	return s[start : end+1]
}

// extractEpisodeTitle returns the first meaningful line of content, trimmed
// of markdown decoration, capped at 120 chars.
func extractEpisodeTitle(content string) string {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimLeft(line, "#*->_ ")
		line = strings.TrimSpace(line)
		if len(line) > 10 {
			if len(line) > 120 {
				return line[:120] + "..."
			}
			return line
		}
	}
	if len(content) > 120 {
		return content[:120] + "..."
	}
	return strings.TrimSpace(content)
}

// sixField converts 5-field cron to 6-field (robfig/cron needs seconds)
func sixField(expr string) string {
	if len(strings.Fields(expr)) == 5 {
		return "0 " + expr
	}
	return expr
}

// ---- Vector (Semantic Memory) ----------------------------------------------

func (s *Scheduler) getEmbedding(text string) ([]float64, error) {
	body, _ := json.Marshal(map[string]string{
		"model":  s.vectorCfg.Model,
		"prompt": text,
	})
	resp, err := s.http.Post(s.vectorCfg.OllamaURL+"/api/embeddings", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var result struct {
		Embedding []float64 `json:"embedding"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	if len(result.Embedding) == 0 {
		return nil, fmt.Errorf("empty embedding from Ollama")
	}
	return result.Embedding, nil
}

func (s *Scheduler) embedAndStore(id, content string) {
	vec, err := s.getEmbedding(content)
	if err != nil {
		log.Printf("embed [%s]: %v", id[:8], err)
		return
	}
	if err := s.store.StoreEmbedding(id, vec, s.vectorCfg.Model); err != nil {
		log.Printf("store embedding [%s]: %v", id[:8], err)
	}
}

// ---- Short-term Memory (Sessions) ------------------------------------------

func (s *Scheduler) SaveSession(id, project, summary string, topics []string) (string, error) {
	if id == "" {
		id = uuid.New().String()
	}
	return id, s.store.SaveSession(id, project, summary, topics, s.sessionCfg.TTLDays)
}

func (s *Scheduler) RecentSessions(project string, limit int) ([]store.Session, error) {
	return s.store.RecentSessions(project, limit)
}

// ---- Episodic Memory -------------------------------------------------------

func (s *Scheduler) LogEpisode(project, eventType, title, description string, entities []string) (string, error) {
	id := uuid.New().String()
	return id, s.store.LogEpisode(id, project, eventType, title, description, entities)
}

func (s *Scheduler) RecallEpisodes(project, eventType, from, to string, limit int) ([]store.Episode, error) {
	return s.store.RecallEpisodes(project, eventType, from, to, limit)
}

func (s *Scheduler) EpisodeTimeline(project string, days int) ([]store.Episode, error) {
	return s.store.EpisodeTimeline(project, days)
}
