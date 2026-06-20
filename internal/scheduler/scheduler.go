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

	"brain/internal/auditor"
	"brain/internal/confidence"
	"brain/internal/config"
	"brain/internal/consolidation"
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

// TokenLedger tracks estimated token usage for the current brain serve session.
// All counts are estimates using len(content)/4 (1 token ≈ 4 chars).
type TokenLedger struct {
	mu            sync.Mutex
	RecallTokens  int64 // tokens injected into Claude via recall()
	StoreTokens   int64 // tokens from new memories saved via remember()
	ExtractTokens int64 // tokens from auto-extracted atomic facts
	StartedAt     time.Time
}

func (l *TokenLedger) addRecall(memories []store.Memory) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, m := range memories {
		l.RecallTokens += int64(len(m.Content) / 4)
	}
}

func (l *TokenLedger) addStore(content string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.StoreTokens += int64(len(content) / 4)
}

func (l *TokenLedger) addExtract(fact string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ExtractTokens += int64(len(fact) / 4)
}

func (l *TokenLedger) total() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.RecallTokens + l.StoreTokens + l.ExtractTokens
}

func (l *TokenLedger) snapshot() map[string]interface{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	total := l.RecallTokens + l.StoreTokens + l.ExtractTokens
	return map[string]interface{}{
		"recall_tokens":   l.RecallTokens,
		"store_tokens":    l.StoreTokens,
		"extract_tokens":  l.ExtractTokens,
		"total_tokens":    total,
		"session_age_min": int(time.Since(l.StartedAt).Minutes()),
		"est_cost_usd":    fmt.Sprintf("$%.4f", float64(total)/1_000_000*3.0), // Sonnet input rate
	}
}

type Scheduler struct {
	cfg              config.SchedulerConfig
	topK             int
	topKMaxChars     int
	searchCfg        config.SearchConfig
	vectorCfg        config.VectorConfig
	sessionCfg       config.SessionConfig
	federationCfg    config.FederationConfig
	episodeCfg       config.EpisodeConfig
	consolidationCfg    config.ConsolidationConfig
	reconsolidationCfg  config.ReconsolidationConfig
	confidenceCfg       config.ConfidenceConfig
	engramCfg           config.EngramConfig
	tokenTrackingCfg    config.TokenTrackingConfig
	smartCfg            config.SmartConfig
	kgCfg               config.KGConfig
	auditorCfg          config.AuditorConfig
	rerankCfg           config.RerankConfig
	trustCfg            config.TrustConfig
	cacheCfg            config.CacheConfig         // P19
	groundednessCfg     config.GroundednessConfig  // P21
	offlineRerankCfg    config.OfflineRerankConfig // P22
	store               *store.Store
	crawler          *crawler.Crawler
	cron             *cron.Cron
	http             *http.Client
	federationHTTP   *http.Client
	llmHTTP          *http.Client // longer timeout for slow local LLM calls (KG triples, rerank)
	consolidation    *consolidation.Worker
	auditor          *auditor.Worker

	// engram state
	engramMu     sync.Mutex
	engramBuffer []string
	engramLastAt time.Time

	// token ledger
	ledger TokenLedger

	mu       sync.Mutex
	running  map[string]bool
	entryIDs map[string]cron.EntryID
}

func New(cfg config.SchedulerConfig, topK int, searchCfg config.SearchConfig, vectorCfg config.VectorConfig, sessionCfg config.SessionConfig, memoryCfg config.MemoryConfig, federationCfg config.FederationConfig, episodeCfg config.EpisodeConfig, consolidationCfg config.ConsolidationConfig, reconsolidationCfg config.ReconsolidationConfig, confidenceCfg config.ConfidenceConfig, engramCfg config.EngramConfig, tokenTrackingCfg config.TokenTrackingConfig, smartCfg config.SmartConfig, kgCfg config.KGConfig, auditorCfg config.AuditorConfig, rerankCfg config.RerankConfig, trustCfg config.TrustConfig, cacheCfg config.CacheConfig, groundednessCfg config.GroundednessConfig, offlineRerankCfg config.OfflineRerankConfig, st *store.Store, cr *crawler.Crawler) *Scheduler {
	fedTimeout := time.Duration(federationCfg.TimeoutMs) * time.Millisecond
	return &Scheduler{
		cfg:                 cfg,
		topK:                topK,
		topKMaxChars:        memoryCfg.ResultMaxChars,
		searchCfg:           searchCfg,
		vectorCfg:           vectorCfg,
		sessionCfg:          sessionCfg,
		federationCfg:       federationCfg,
		episodeCfg:          episodeCfg,
		consolidationCfg:    consolidationCfg,
		reconsolidationCfg:  reconsolidationCfg,
		confidenceCfg:       confidenceCfg,
		engramCfg:           engramCfg,
		tokenTrackingCfg:    tokenTrackingCfg,
		smartCfg:            smartCfg,
		kgCfg:               kgCfg,
		auditorCfg:          auditorCfg,
		rerankCfg:           rerankCfg,
		trustCfg:            trustCfg,
		cacheCfg:            cacheCfg,
		groundednessCfg:     groundednessCfg,
		offlineRerankCfg:    offlineRerankCfg,
		store:               st,
		crawler:             cr,
		cron:                cron.New(cron.WithSeconds()),
		http:                &http.Client{Timeout: 30 * time.Second},
		federationHTTP:      &http.Client{Timeout: fedTimeout},
		llmHTTP:             &http.Client{Timeout: 180 * time.Second},
		running:             map[string]bool{},
		entryIDs:            map[string]cron.EntryID{},
		ledger:              TokenLedger{StartedAt: time.Now()},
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
		log.Printf("  ✅ [%s] → %s", j.Name, j.Cron)
		active++
	}
	s.cron.Start()
	log.Printf("📅 Scheduler: %d active jobs", active)

	if s.vectorCfg.Enabled && s.vectorCfg.BackgroundReembed {
		s.startBackgroundReembed()
	}
	s.consolidation = consolidation.New(s.consolidationCfg, s.store)
	s.consolidation.Start()

	s.auditor = auditor.New(s.auditorCfg, s.store)
	s.auditor.Start()

	// #3 Gap-driven re-ingestion — weekly Sunday 4am
	s.cron.AddFunc("0 0 4 * * 0", func() { s.runGapReingestion() })
	log.Printf("  🔍 Gap reingestion scheduled: Sundays at 4am")

	if s.confidenceCfg.Enabled {
		s.cron.AddFunc(sixField(s.confidenceCfg.SweepCron), func() {
			n, err := s.store.ConfidenceSweep(confidence.Thresholds{
				TentativeMinHits:     s.confidenceCfg.TentativeMinHits,
				EstablishedMinHits:   s.confidenceCfg.EstablishedMinHits,
				EstablishedMinDays:   s.confidenceCfg.EstablishedMinDays,
				AuthoritativeMinHits: s.confidenceCfg.AuthoritativeMinHits,
				AuthoritativeMinDays: s.confidenceCfg.AuthoritativeMinDays,
			})
			if err != nil {
				log.Printf("❌ confidence sweep error: %v", err)
			} else {
				log.Printf("🔬 confidence sweep: promoted %d memories", n)
			}
		})
		log.Printf("🔬 Confidence sweep scheduled at %s", s.confidenceCfg.SweepCron)
	}

	// Phase 22: offline rerank of frequent queries (precompute into the P19 cache).
	if s.offlineRerankCfg.Enabled {
		s.cron.AddFunc(sixField(s.offlineRerankCfg.Cron), func() { s.runOfflineRerank() })
		log.Printf("  🎯 Offline rerank scheduled at %s", s.offlineRerankCfg.Cron)
	}

	// Phase 21: nightly groundedness sampler — proposes band thresholds (propose-only).
	if s.groundednessCfg.Enabled {
		s.cron.AddFunc(sixField(s.groundednessCfg.Cron), func() { s.runGroundednessSampler() })
		log.Printf("  📊 Groundedness sampler scheduled at %s", s.groundednessCfg.Cron)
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
		log.Printf("⚠️  [%s] already running", job.Name)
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
		log.Printf("❌ [%s] %v", job.Name, err)
		s.store.LogRun(job.Name, job.URL, "error", err.Error(), 0)
		s.store.UpdateJobState(job.Name, "error")
		return
	}

	tags := strings.Join(job.Tags, ",")
	saved := s.ingest(pages, tags)

	log.Printf("✅ [%s] %d pages → %d saved (%s)", job.Name, len(pages), saved, time.Since(start).Round(time.Millisecond))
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
				log.Printf("  ⚠️  save error: %v", err)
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
	return s.recall(query, topK, time.Time{})
}

// recall is the core retrieval path. asOf, when non-zero, returns memories that
// were valid at that instant (Phase 14); the zero value means "currently valid".
func (s *Scheduler) recall(query string, topK int, asOf time.Time) ([]store.Memory, error) {
	if topK <= 0 {
		topK = s.topK
	}

	// P22: record query frequency so the offline reranker can target hot queries.
	s.store.LogQueryFreq(query)

	// Embed the query once: reused for the P19 cache lookup, vector search, and cache store.
	var qvec []float64
	if s.vectorCfg.Enabled {
		if vec, err := s.getEmbedding(query); err == nil {
			qvec = vec
		}
	}

	// P19: serve from the semantic recall cache on a hit (default queries only —
	// historical as_of queries bypass the cache).
	cacheable := s.cacheCfg.On() && asOf.IsZero()
	if cacheable {
		if mems, ok := s.cacheLookup(query, qvec); ok {
			return mems, nil
		}
	}

	// Rerank (Phase 13) needs a larger candidate pool to reorder before truncating.
	poolK := topK
	if s.rerankCfg.Enabled && s.rerankCfg.TopN > poolK {
		poolK = s.rerankCfg.TopN
	}

	// 1. Local search: vector + hybrid BM25/TF-IDF/Trigram/RRF/decay
	var vecResults []store.Memory
	if qvec != nil {
		fetchK := poolK * 4
		if fetchK < 20 {
			fetchK = 20
		}
		vecResults, _ = s.store.SearchVector(qvec, fetchK)
	}

	localResults, err := s.store.SearchHybrid(query, poolK, store.BoostConfig{
		RecencyWeight:      s.searchCfg.RecencyWeight,
		PopularityWeight:   s.searchCfg.PopularityWeight,
		TagBoostFactor:     s.searchCfg.TagBoostFactor,
		BoostedTags:        s.searchCfg.BoostedTags,
		DecayLambda:        s.searchCfg.DecayLambda,
		DecayLambdaBoosted: s.searchCfg.DecayLambdaBoosted,
		UsedBoostWeight:    s.searchCfg.UsedBoostWeight,
		TrustEnabled:       s.trustCfg.Enabled,
		AsOf:               asOf,
	}, vecResults)
	if err != nil {
		return nil, err
	}

	// Phase 13: rerank the candidate pool, then truncate to the requested topK.
	if s.rerankCfg.Enabled && len(localResults) > 1 {
		localResults = s.rerankResults(query, localResults)
	}
	if len(localResults) > topK {
		localResults = localResults[:topK]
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
					log.Printf("  ⚠️  federation [%s]: %v", p, err)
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

	// Phase 12: one-hop knowledge-graph expansion for relational queries.
	results = s.expandWithGraph(query, results)

	// 3. Post-processing: increment local hits (no-ops for peer IDs), truncate
	for i := range results {
		s.store.IncrementHit(results[i].ID)
		if s.topKMaxChars > 0 && len(results[i].Content) > s.topKMaxChars {
			results[i].Content = results[i].Content[:s.topKMaxChars] + "…"
		}
	}

	// Token tracking
	if s.tokenTrackingCfg.Enabled {
		s.ledger.addRecall(results)
		if total := s.ledger.total(); s.tokenTrackingCfg.WarnThreshold > 0 && total > s.tokenTrackingCfg.WarnThreshold {
			log.Printf("  ⚠️  Token budget: session has used ~%d tokens (threshold: %d)", total, s.tokenTrackingCfg.WarnThreshold)
		}
	}

	// Proactive gap detection: log queries where brain has low confidence
	threshold := s.consolidationCfg.GapScoreThreshold
	if threshold > 0 {
		if len(results) == 0 {
			go s.store.LogKnowledgeGap(query, 0)
		} else if float64(results[0].Score) < threshold {
			go s.store.LogKnowledgeGap(query, float64(results[0].Score))
		}
	}

	// P19: store the final result set in the recall cache (skip federated results —
	// peer IDs aren't local and can't be re-hydrated).
	if cacheable && len(s.federationCfg.Peers) == 0 {
		s.cacheStore(query, qvec, results, s.rerankCfg.Enabled)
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

	// P27: No-Volatile-State axiom — flag ephemeral content (timestamps, PIDs,
	// session IDs, /tmp paths) so it's distinguishable and prunable. Flag + log,
	// non-destructive (we still store, tagged) — tune patterns before hard-rejecting.
	tagstr := strings.Join(tags, ",")
	if looksVolatile(content) {
		log.Printf("  ⚠️  Volatile-state flagged (axiom): %.60q", content)
		if tagstr == "" {
			tagstr = "volatile-flagged"
		} else {
			tagstr += ",volatile-flagged"
		}
	}

	// A deliberate remember() is owner-confirmed — the highest trust tier (Phase 16).
	if err := s.store.SaveWithTier(id, content, source, tagstr, store.TierOwnerConfirmed); err != nil {
		return "", err
	}
	s.store.IndexMemory(id, content)
	if s.vectorCfg.Enabled {
		go s.embedAndStore(id, content)
	}
	go s.detectAndLogEpisode(content, source)
	if s.reconsolidationCfg.Enabled && s.vectorCfg.Enabled {
		go s.checkReconsolidation(id, content)
	}
	// #2 Auto-extraction — extract atomic facts from long-form remember() content
	if s.episodeCfg.ExtractFacts && s.episodeCfg.Mode != "none" {
		go s.extractAndSaveAtomicFacts(id, content, strings.Join(tags, ","))
	}
	// Phase 12: extract knowledge-graph triples (entities + relations) async
	if s.kgCfg.Enabled {
		go s.extractAndSaveTriples(id, content)
	}
	// Token tracking
	if s.tokenTrackingCfg.Enabled {
		s.ledger.addStore(content)
	}
	// Engram — auto work-burst digest
	if s.engramCfg.Enabled {
		go s.maybeWriteEngram(content)
	}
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
	log.Printf("  🔢 Background reembed: running now, then every %d min", s.vectorCfg.ReembedIntervalMinutes)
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
		log.Printf("  🔢 Background reembed: embedded %d memories", count)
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
		log.Printf("  🎯 Auto-episode [%s]: %s", eventType, title)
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

// ---- #2 Auto-Extraction -------------------------------------------------------

// extractAndSaveAtomicFacts calls the LLM to extract 3-5 atomic facts from
// long-form content, then saves each as a separate memory tagged "extracted".
// Skips content under 100 chars — not worth extracting from short snippets.
func (s *Scheduler) extractAndSaveAtomicFacts(parentID, content, parentTags string) {
	if len(strings.TrimSpace(content)) < 100 {
		return
	}

	prompt := fmt.Sprintf(`/no_think
Extract 3-5 atomic facts from this text. Each fact must be a single self-contained sentence.
Return a JSON array of strings only — no explanation, no markdown.
Example: ["fact one","fact two","fact three"]

Text: %s`, content[:min(len(content), 1500)])

	body, _ := json.Marshal(map[string]interface{}{
		"model":  s.episodeCfg.Model,
		"prompt": prompt,
		"stream": false,
	})
	resp, err := s.http.Post(s.episodeCfg.OllamaURL+"/api/generate", "application/json", bytes.NewReader(body))
	if err != nil {
		return
	}
	defer resp.Body.Close()

	var ollamaResp struct {
		Response string `json:"response"`
	}
	data, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(data, &ollamaResp); err != nil {
		return
	}

	// Extract JSON array from response
	raw := ollamaResp.Response
	start := strings.Index(raw, "[")
	end := strings.LastIndex(raw, "]")
	if start == -1 || end == -1 || end <= start {
		return
	}

	var facts []string
	if err := json.Unmarshal([]byte(raw[start:end+1]), &facts); err != nil {
		return
	}

	tags := "extracted"
	if parentTags != "" {
		tags = "extracted," + parentTags
	}

	saved := 0
	for _, fact := range facts {
		fact = strings.TrimSpace(fact)
		if len(fact) < 10 {
			continue
		}
		id := uuid.New().String()
		source := "extracted:" + parentID
		if err := s.store.Save(id, fact, source, tags); err != nil {
			continue
		}
		s.store.IndexMemory(id, fact)
		if s.vectorCfg.Enabled {
			go s.embedAndStore(id, fact)
		}
		if s.tokenTrackingCfg.Enabled {
			s.ledger.addExtract(fact)
		}
		saved++
	}
	if saved > 0 {
		log.Printf("  🔬 Extracted %d atomic facts from [%s]", saved, parentID[:8])
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ---- SMARt Recall Confidence State Machine ----------------------------------

// RecallState represents the brain's confidence in a set of recall results.
type RecallState string

const (
	RecallStateStable    RecallState = "stable"    // top score > stable_threshold
	RecallStateUncertain RecallState = "uncertain" // between uncertain and stable threshold
	RecallStateGap       RecallState = "gap"       // top score ≤ uncertain_threshold
	RecallStateUnknown   RecallState = "unknown"   // no results at all
)

// RecallResult wraps recall results with a confidence state and note.
type RecallResult struct {
	Memories        []store.Memory `json:"memories"`
	ConfidenceState RecallState    `json:"confidence_state"`
	ConfidenceNote  string         `json:"confidence_note,omitempty"`
	ConflictNote    string         `json:"conflict_note,omitempty"` // P20: read-time contradiction warning
	TopScore        float32        `json:"top_score"`
}

// RecallWithState runs recall() and appends a SMARt confidence state.
// asOf, when non-zero, runs a historical (Phase 14) query.
func (s *Scheduler) RecallWithState(query string, topK int, asOf time.Time) (*RecallResult, error) {
	memories, err := s.recall(query, topK, asOf)
	if err != nil {
		return nil, err
	}

	result := &RecallResult{Memories: memories}

	if !s.smartCfg.Enabled {
		result.ConfidenceState = RecallStateStable
		return result, nil
	}

	if len(memories) == 0 {
		result.ConfidenceState = RecallStateUnknown
		result.ConfidenceNote = "No relevant memories found. Consider ingesting sources with ingest_url()."
		return result, nil
	}

	topScore := float64(memories[0].Score)
	result.TopScore = memories[0].Score

	switch {
	case topScore > s.smartCfg.StableThreshold:
		result.ConfidenceState = RecallStateStable
	case topScore > s.smartCfg.UncertainThreshold:
		result.ConfidenceState = RecallStateUncertain
		result.ConfidenceNote = fmt.Sprintf("Results may be incomplete (score: %.3f). Consider verifying or ingesting more sources.", topScore)
	default:
		result.ConfidenceState = RecallStateGap
		result.ConfidenceNote = fmt.Sprintf("Low confidence (score: %.3f). Brain has limited knowledge on this topic. Consider: ingest_url() on a relevant source.", topScore)
		go s.store.LogKnowledgeGap(query, topScore)
	}

	// P20: read-time contradiction flag. If the returned set contains memories the
	// consistency auditor already flagged as conflicting, warn the caller inline.
	ids := make([]string, 0, len(memories))
	for _, m := range memories {
		ids = append(ids, m.ID)
	}
	if conflicts := s.store.OpenConflictsAmong(ids); len(conflicts) > 0 {
		result.ConflictNote = fmt.Sprintf("Conflicting facts in this result set (%d pair(s) flagged) — verify before relying.", len(conflicts))
	}

	return result, nil
}

// ---- Engrams ----------------------------------------------------------------

// maybeWriteEngram fires after Remember() and checks if a work burst happened.
// If N remembers occurred within M minutes, it writes a template digest to the
// sessions table — no LLM call, pure string assembly.
func (s *Scheduler) maybeWriteEngram(content string) {
	s.engramMu.Lock()
	defer s.engramMu.Unlock()

	now := time.Now()
	burstWindow := time.Duration(s.engramCfg.BurstWindowMinutes) * time.Minute

	// Reset buffer if last remember was too long ago
	if !s.engramLastAt.IsZero() && now.Sub(s.engramLastAt) > burstWindow {
		s.engramBuffer = nil
	}

	s.engramBuffer = append(s.engramBuffer, content)
	s.engramLastAt = now

	if len(s.engramBuffer) < s.engramCfg.MinRemembersToTrigger {
		return
	}

	// Build digest — first sentence or 80 chars per item, no LLM
	var lines []string
	for _, c := range s.engramBuffer {
		lines = append(lines, "• "+engramFirstSentence(c, 80))
	}
	digest := fmt.Sprintf("Work burst [%s]:\n%s",
		now.Format("15:04"),
		strings.Join(lines, "\n"),
	)

	id := uuid.New().String()
	project := s.engramCfg.Project
	topics := []string{"engram"}
	if err := s.store.SaveSession(id, project, digest, topics, s.sessionCfg.TTLDays); err == nil {
		log.Printf("  📍 Engram: captured %d-item work burst", len(lines))
	}
	s.engramBuffer = nil // reset after firing
}

// engramFirstSentence returns the first sentence of content, capped at maxChars.
func engramFirstSentence(content string, maxChars int) string {
	content = strings.TrimSpace(content)
	// strip markdown headers
	content = strings.TrimLeft(content, "#*->_ ")
	content = strings.TrimSpace(content)
	// find first sentence end
	for i, r := range content {
		if (r == '.' || r == '!' || r == '?') && i > 10 {
			s := strings.TrimSpace(content[:i+1])
			if len(s) > maxChars {
				return s[:maxChars] + "…"
			}
			return s
		}
	}
	if len(content) > maxChars {
		return content[:maxChars] + "…"
	}
	return content
}

// TokenSummary returns current session token usage estimates.
func (s *Scheduler) TokenSummary() map[string]interface{} {
	if !s.tokenTrackingCfg.Enabled {
		return nil
	}
	snap := s.ledger.snapshot()
	snap["budget"] = s.tokenTrackingCfg.WarnThreshold
	return snap
}

// ---- #3 Gap-Driven Re-ingestion ----------------------------------------------

// runGapReingestion queries recent knowledge gaps and triggers scheduler jobs
// whose tags overlap with the gap queries — proactively filling weak spots.
func (s *Scheduler) runGapReingestion() {
	gaps, err := s.store.ListKnowledgeGaps(20)
	if err != nil || len(gaps) == 0 {
		return
	}

	// Build set of gap keywords (words ≥ 4 chars from gap queries)
	gapWords := map[string]bool{}
	for _, g := range gaps {
		for _, w := range strings.Fields(strings.ToLower(g.Query)) {
			if len(w) >= 4 {
				gapWords[w] = true
			}
		}
	}

	// Find jobs whose tags match any gap keyword
	triggered := map[string]bool{}
	for _, job := range s.cfg.Jobs {
		if !job.Enabled || triggered[job.Name] {
			continue
		}
		for _, tag := range job.Tags {
			if gapWords[strings.ToLower(tag)] {
				triggered[job.Name] = true
				break
			}
		}
		// Also check job name words
		for _, w := range strings.Fields(strings.ToLower(job.Name)) {
			if len(w) >= 4 && gapWords[w] {
				triggered[job.Name] = true
				break
			}
		}
	}

	if len(triggered) == 0 {
		log.Printf("  🔍 Gap reingestion: %d gaps found, no matching jobs", len(gaps))
		return
	}

	log.Printf("  🔍 Gap reingestion: %d gaps → triggering %d job(s)", len(gaps), len(triggered))
	for name := range triggered {
		for _, job := range s.cfg.Jobs {
			if job.Name == name {
				go s.RunJob(job)
				break
			}
		}
	}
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
		log.Printf("  ⚠️  embed [%s]: %v", id[:8], err)
		return
	}

	// #1 Semantic dedup — check if a very similar memory already exists
	if s.consolidationCfg.DedupThreshold > 0 {
		if matchID, matchVec, found := s.store.FindSimilarEmbedding(id, vec, s.consolidationCfg.DedupThreshold); found {
			_ = matchVec
			// P28 — Sanctity of Verified Data: never let dedup silently drop a higher-trust
			// or skill memory in favour of a lower-trust near-duplicate. The new memory is a
			// deliberate owner-confirmed remember(); if it outranks the match, keep it.
			if s.store.DedupProtected(id, matchID) {
				log.Printf("  🛡️  Dedup skipped: [%s] is higher-trust/skill — kept, not merged into [%s]", id[:8], matchID[:8])
			} else {
				if err := s.store.MergeIntoExisting(matchID, id, vec, 0.8); err != nil {
					log.Printf("  ⚠️  dedup merge [%s→%s]: %v", id[:8], matchID[:8], err)
				} else {
					log.Printf("  🔀 Dedup: merged [%s] into [%s] (cosine ≥ %.2f)", id[:8], matchID[:8], s.consolidationCfg.DedupThreshold)
				}
				return // dropped the duplicate — kept memory's embedding is updated
			}
		}
	}

	if err := s.store.StoreEmbedding(id, vec, s.vectorCfg.Model); err != nil {
		log.Printf("  ⚠️  store embedding [%s]: %v", id[:8], err)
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

// ---- Phase 2: Consolidation & Gaps -----------------------------------------

// TriggerConsolidation runs the consolidation sweep synchronously.
func (s *Scheduler) TriggerConsolidation(ctx context.Context) (int, error) {
	if s.consolidation == nil {
		s.consolidation = consolidation.New(s.consolidationCfg, s.store)
	}
	return s.consolidation.RunOnce(ctx)
}

// ListGaps returns recent low-confidence recall queries.
func (s *Scheduler) ListGaps(limit int) ([]store.KnowledgeGap, error) {
	return s.store.ListKnowledgeGaps(limit)
}

// UpdateMemory replaces a memory's content and re-indexes it.
func (s *Scheduler) UpdateMemory(id, content string) error {
	if err := s.store.UpdateMemory(id, content); err != nil {
		return err
	}
	s.store.IndexMemory(id, content)
	if s.vectorCfg.Enabled {
		go s.embedAndStore(id, content)
	}
	return nil
}

// ---- Phase 3: Reconsolidation ----------------------------------------------

// checkReconsolidation runs async after Remember(). It embeds the new content,
// finds similar existing memories, and updates any that are contradicted or extended.
func (s *Scheduler) checkReconsolidation(newID, newContent string) {
	vec, err := s.getEmbedding(newContent)
	if err != nil {
		return
	}

	candidates, err := s.store.SearchVector(vec, 10)
	if err != nil {
		return
	}

	for _, candidate := range candidates {
		if candidate.ID == newID {
			continue
		}
		if float64(candidate.Score) < s.reconsolidationCfg.SimilarityThreshold {
			break // sorted descending — no point checking further
		}
		if !s.reconsolidationTagMatch(candidate.Tags) {
			continue
		}

		action, reason, merged := s.detectContradiction(candidate.Content, newContent)
		if action == "none" || merged == "" {
			continue
		}

		if err := s.store.SaveReconsolidation(candidate.ID, merged, reason); err != nil {
			log.Printf("  ⚠️  reconsolidation [%s]: %v", candidate.ID[:8], err)
			continue
		}
		s.store.IndexMemory(candidate.ID, merged)
		go s.embedAndStore(candidate.ID, merged)
		log.Printf("  🔄 Reconsolidated [%s] (%s): %s", candidate.ID[:8], action, reason)
	}
}

// reconsolidationTagMatch returns true when apply_to_tags is empty (all pass)
// or when the memory's tags contain at least one of the configured tags.
func (s *Scheduler) reconsolidationTagMatch(tags string) bool {
	if len(s.reconsolidationCfg.ApplyToTags) == 0 {
		return true
	}
	for _, t := range s.reconsolidationCfg.ApplyToTags {
		if strings.Contains(tags, t) {
			return true
		}
	}
	return false
}

// detectContradiction asks the LLM whether incoming content contradicts or extends
// an existing memory. Returns action ("none"|"update"|"append"), a reason, and the
// merged content to store. Returns "none" if the LLM is unreachable or uncertain.
func (s *Scheduler) detectContradiction(existing, incoming string) (action, reason, merged string) {
	prompt := fmt.Sprintf(`Compare two memories. Does Memory B contradict or meaningfully extend Memory A?

Memory A (existing): %q
Memory B (new): %q

Reply with valid JSON only, no markdown fences:
{"action":"none|update|append","reason":"one sentence","merged":"combined content max 400 chars"}

Rules:
- "none": B is about the same topic but adds nothing new or contradicts nothing. Return empty merged.
- "update": B directly contradicts A — A is now wrong or outdated. merged = corrected version.
- "append": B adds distinct new facts to A without contradiction. merged = A enriched with B's facts.
Only act on meaningful factual differences. Ignore minor rephrasings.`,
		existing, incoming)

	body, _ := json.Marshal(map[string]interface{}{
		"model":   s.reconsolidationCfg.Model,
		"prompt":  prompt,
		"stream":  false,
		"options": map[string]interface{}{"temperature": 0},
	})
	resp, err := s.http.Post(s.reconsolidationCfg.OllamaURL+"/api/generate", "application/json", bytes.NewReader(body))
	if err != nil {
		return "none", "", ""
	}
	defer resp.Body.Close()

	var ollamaResp struct {
		Response string `json:"response"`
	}
	data, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(data, &ollamaResp); err != nil {
		return "none", "", ""
	}

	var result struct {
		Action string `json:"action"`
		Reason string `json:"reason"`
		Merged string `json:"merged"`
	}
	if err := json.Unmarshal([]byte(extractJSON(ollamaResp.Response)), &result); err != nil {
		return "none", "", ""
	}
	if result.Action == "none" || result.Merged == "" {
		return "none", "", ""
	}
	return result.Action, result.Reason, result.Merged
}

func (s *Scheduler) ListReconsolidations(limit int) ([]store.Reconsolidation, error) {
	return s.store.ListReconsolidations(limit)
}

func (s *Scheduler) RollbackReconsolidation(id int64) error {
	memoryID, content, err := s.store.RollbackReconsolidation(id)
	if err != nil {
		return err
	}
	s.store.IndexMemory(memoryID, content)
	if s.vectorCfg.Enabled {
		go s.embedAndStore(memoryID, content)
	}
	return nil
}
