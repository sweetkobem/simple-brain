package scheduler

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"strings"
	"time"

	"brain/internal/store"
)

// Phase 4 scheduler helpers: P19 recall cache, P22 offline rerank, P21 groundedness sampler.

// ---- P19: semantic recall cache -------------------------------------------

// cacheLookup tries the semantic cache (by query embedding) then an exact
// normalized-query match. Returns hydrated memories on hit.
func (s *Scheduler) cacheLookup(query string, qvec []float64) ([]store.Memory, bool) {
	ttl := time.Duration(s.cacheCfg.TTLSeconds) * time.Second
	var cached []store.CachedResult
	ok := false
	if len(qvec) > 0 {
		cached, _, ok = s.store.CacheSemanticGet(qvec, ttl, s.cacheCfg.CosineThreshold)
	}
	if !ok {
		cached, _, ok = s.store.CacheExactGet(query, ttl)
	}
	if !ok || len(cached) == 0 {
		return nil, false
	}
	mems := s.hydrate(cached)
	if len(mems) == 0 {
		return nil, false
	}
	return mems, true
}

// cacheStore writes the final result set into the recall cache. No-op for empty sets.
func (s *Scheduler) cacheStore(query string, qvec []float64, results []store.Memory, reranked bool) {
	if len(results) == 0 {
		return
	}
	cached := make([]store.CachedResult, len(results))
	for i, m := range results {
		cached[i] = store.CachedResult{ID: m.ID, Score: float64(m.Score)}
	}
	s.store.CacheSet(query, qvec, cached, reranked)
}

// hydrate rebuilds memories from cached IDs, preserving cached order + score and
// applying the same content truncation as the live recall path.
func (s *Scheduler) hydrate(cached []store.CachedResult) []store.Memory {
	ids := make([]string, len(cached))
	for i, c := range cached {
		ids[i] = c.ID
	}
	mems, err := s.store.MemoriesByIDs(ids)
	if err != nil {
		return nil
	}
	byID := make(map[string]store.Memory, len(mems))
	for _, m := range mems {
		byID[m.ID] = m
	}
	out := make([]store.Memory, 0, len(cached))
	for _, c := range cached {
		m, ok := byID[c.ID]
		if !ok {
			continue // memory deleted since caching (version bump would normally prevent this)
		}
		m.Score = float32(c.Score)
		if s.topKMaxChars > 0 && len(m.Content) > s.topKMaxChars {
			m.Content = m.Content[:s.topKMaxChars] + "…"
		}
		out = append(out, m)
	}
	return out
}

// ---- P24: explicit usefulness signal --------------------------------------

// MarkUsed records that the given memory IDs were actually used in an answer,
// nudging their future ranking. Explicit signal only — never inferred.
func (s *Scheduler) MarkUsed(ids []string) int {
	n := 0
	for _, id := range ids {
		if id == "" {
			continue
		}
		if s.store.IncrementUsed(id) == nil {
			n++
		}
	}
	return n
}

// ---- P22: offline rerank for frequent queries -----------------------------

// runOfflineRerank reranks the most frequent queries with the (expensive) LLM
// cross-encoder and stores the improved order in the P19 cache, so interactive
// recalls of those queries get reranked results for free. Runs nightly.
func (s *Scheduler) runOfflineRerank() {
	queries := s.store.TopQueries(s.offlineRerankCfg.TopQueries)
	if len(queries) == 0 {
		return
	}
	done := 0
	for _, q := range queries {
		var qvec []float64
		if s.vectorCfg.Enabled {
			if v, err := s.getEmbedding(q); err == nil {
				qvec = v
			}
		}
		var vecResults []store.Memory
		if qvec != nil {
			vecResults, _ = s.store.SearchVector(qvec, s.rerankCfg.TopN*4)
		}
		pool, err := s.store.SearchHybrid(q, s.rerankCfg.TopN, store.BoostConfig{
			RecencyWeight:      s.searchCfg.RecencyWeight,
			PopularityWeight:   s.searchCfg.PopularityWeight,
			TagBoostFactor:     s.searchCfg.TagBoostFactor,
			BoostedTags:        s.searchCfg.BoostedTags,
			DecayLambda:        s.searchCfg.DecayLambda,
			DecayLambdaBoosted: s.searchCfg.DecayLambdaBoosted,
			UsedBoostWeight:    s.searchCfg.UsedBoostWeight,
			TrustEnabled:       s.trustCfg.Enabled,
		}, vecResults)
		if err != nil || len(pool) < 2 {
			continue
		}
		reranked := s.rerankResults(q, pool)
		if len(reranked) > s.topK {
			reranked = reranked[:s.topK]
		}
		s.cacheStore(q, qvec, reranked, true)
		done++
	}
	log.Printf("  🎯 Offline rerank: precomputed %d/%d frequent queries", done, len(queries))
}

// ---- P21: groundedness sampler + band-threshold proposal -------------------

// runGroundednessSampler samples frequent queries, LLM-judges whether each query's
// top recalled memory is actually relevant, and PROPOSES recall-band thresholds based
// on measured relevance per band. Propose-only — never writes config (like `brain tune`).
func (s *Scheduler) runGroundednessSampler() {
	queries := s.store.TopQueries(s.groundednessCfg.SampleSize)
	if len(queries) == 0 {
		log.Printf("  📊 Groundedness: no queries to sample yet")
		return
	}

	// Per-band tallies: how many sampled queries fell in each band, and of those,
	// how many had an LLM-judged-relevant top result.
	type tally struct{ total, relevant int }
	bands := map[string]*tally{"stable": {}, "uncertain": {}, "gap": {}}

	for _, q := range queries {
		res, err := s.RecallWithState(q, 3, time.Time{})
		if err != nil || len(res.Memories) == 0 {
			continue
		}
		band := string(res.ConfidenceState)
		t, ok := bands[band]
		if !ok {
			continue // skip "unknown"
		}
		t.total++
		if s.judgeRelevance(q, res.Memories[0].Content) {
			t.relevant++
		}
	}

	rate := func(b string) float64 {
		t := bands[b]
		if t.total == 0 {
			return -1
		}
		return float64(t.relevant) / float64(t.total)
	}
	stableRate, gapRate := rate("stable"), rate("gap")

	// Propose adjustments (advisory only):
	//   - if the "stable" band is often NOT relevant → thresholds too low, raise them
	//   - if the "gap" band is often actually relevant → thresholds too high, lower them
	proposedStable, proposedUncertain := s.smartCfg.StableThreshold, s.smartCfg.UncertainThreshold
	if stableRate >= 0 && stableRate < 0.7 {
		proposedStable *= 1.2
		proposedUncertain *= 1.2
	} else if gapRate >= 0 && gapRate > 0.4 {
		proposedStable *= 0.85
		proposedUncertain *= 0.85
	}

	log.Printf("  📊 Groundedness (n=%d): stable rel=%.0f%% (n=%d) · uncertain rel=%.0f%% (n=%d) · gap rel=%.0f%% (n=%d)",
		len(queries), pct(stableRate), bands["stable"].total, pct(rate("uncertain")), bands["uncertain"].total, pct(gapRate), bands["gap"].total)
	if proposedStable != s.smartCfg.StableThreshold || proposedUncertain != s.smartCfg.UncertainThreshold {
		log.Printf("  📊 Groundedness PROPOSAL (review, not auto-applied): smart.stable_threshold %.3f→%.3f, smart.uncertain_threshold %.3f→%.3f",
			s.smartCfg.StableThreshold, proposedStable, s.smartCfg.UncertainThreshold, proposedUncertain)
	} else {
		log.Printf("  📊 Groundedness: current band thresholds look well-calibrated")
	}
}

func pct(r float64) float64 {
	if r < 0 {
		return 0
	}
	return r * 100
}

// judgeRelevance asks the LLM whether the passage actually answers the query.
// Returns false on any error (conservative).
func (s *Scheduler) judgeRelevance(query, passage string) bool {
	if len(passage) > 800 {
		passage = passage[:800]
	}
	prompt := "/no_think\nDoes the passage directly answer the query? Reply with JSON only: {\"relevant\":true|false}\n\nQuery: " + query + "\n\nPassage: " + passage
	body, _ := json.Marshal(map[string]any{
		"model":   s.groundednessCfg.Model,
		"prompt":  prompt,
		"stream":  false,
		"options": map[string]any{"temperature": 0},
	})
	resp, err := s.llmHTTP.Post(s.groundednessCfg.OllamaURL+"/api/generate", "application/json", bytes.NewReader(body))
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var outer struct {
		Response string `json:"response"`
	}
	if json.Unmarshal(data, &outer) != nil {
		return false
	}
	r := outer.Response
	if i := strings.Index(r, "{"); i >= 0 {
		if j := strings.LastIndex(r, "}"); j > i {
			r = r[i : j+1]
		}
	}
	var verdict struct {
		Relevant bool `json:"relevant"`
	}
	if json.Unmarshal([]byte(r), &verdict) != nil {
		return false
	}
	return verdict.Relevant
}
