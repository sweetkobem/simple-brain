package store

import (
	"encoding/json"
	"strings"
	"time"
)

// Phase 4 store methods: semantic recall cache (P19), query-frequency log (P22),
// explicit usefulness counter (P24), and read-time conflict lookup (P20).

// ---- cache invalidation version -------------------------------------------

func (s *Store) bumpVersion()   { s.version.Add(1) }
func (s *Store) Version() int64 { return s.version.Load() }

// normalizeQuery lowercases and collapses whitespace so trivially-different
// phrasings of the same query share a cache key.
func normalizeQuery(q string) string {
	return strings.ToLower(strings.Join(strings.Fields(q), " "))
}

// ---- P19: semantic recall cache -------------------------------------------

// CachedResult is one ranked memory ID + its score, as stored in the recall cache.
type CachedResult struct {
	ID    string  `json:"id"`
	Score float64 `json:"score"`
}

// CacheEntry is a stored recall result with its query embedding for similarity matching.
type CacheEntry struct {
	QueryNorm string
	Query     string
	Embedding []float64
	Results   []CachedResult
	Reranked  bool
}

// CacheExactGet returns the cached results for an exact (normalized) query match
// that is still valid under the current store version and TTL. Used as the
// embedding-free fast path.
func (s *Store) CacheExactGet(query string, ttl time.Duration) ([]CachedResult, bool, bool) {
	var resultsJSON string
	var reranked int
	err := s.db.QueryRow(`SELECT result_ids, reranked FROM recall_cache
		WHERE query_norm = ? AND store_version = ? AND created_at >= ?`,
		normalizeQuery(query), s.version.Load(), time.Now().Add(-ttl).UTC()).Scan(&resultsJSON, &reranked)
	if err != nil {
		return nil, false, false
	}
	var results []CachedResult
	if json.Unmarshal([]byte(resultsJSON), &results) != nil {
		return nil, false, false
	}
	return results, reranked == 1, true
}

// CacheCandidates returns recent cache entries valid under the current version and
// TTL, for the caller to score by embedding cosine similarity. Capped to keep the
// in-memory scan small.
func (s *Store) CacheCandidates(ttl time.Duration) []CacheEntry {
	rows, err := s.db.Query(`SELECT query_norm, query, embedding, result_ids, reranked
		FROM recall_cache WHERE store_version = ? AND created_at >= ?
		ORDER BY created_at DESC LIMIT 500`,
		s.version.Load(), time.Now().Add(-ttl).UTC())
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []CacheEntry
	for rows.Next() {
		var e CacheEntry
		var embJSON, resJSON string
		var reranked int
		if rows.Scan(&e.QueryNorm, &e.Query, &embJSON, &resJSON, &reranked) != nil {
			continue
		}
		if json.Unmarshal([]byte(embJSON), &e.Embedding) != nil {
			continue
		}
		if json.Unmarshal([]byte(resJSON), &e.Results) != nil {
			continue
		}
		e.Reranked = reranked == 1
		out = append(out, e)
	}
	return out
}

// CacheSemanticGet returns the cached results of the most-similar cached query whose
// embedding cosine similarity to qvec is >= threshold (and which is still valid). The
// cosine math stays inside the store package.
func (s *Store) CacheSemanticGet(qvec []float64, ttl time.Duration, threshold float64) ([]CachedResult, bool, bool) {
	if len(qvec) == 0 {
		return nil, false, false
	}
	best := threshold
	var bestRes []CachedResult
	bestReranked, found := false, false
	for _, e := range s.CacheCandidates(ttl) {
		if sim := cosineSimilarity(qvec, e.Embedding); sim >= best {
			best, bestRes, bestReranked, found = sim, e.Results, e.Reranked, true
		}
	}
	return bestRes, bestReranked, found
}

// CacheSet upserts the recall result for a query, stamped with the current store version.
func (s *Store) CacheSet(query string, emb []float64, results []CachedResult, reranked bool) {
	eb, _ := json.Marshal(emb)
	rb, _ := json.Marshal(results)
	rr := 0
	if reranked {
		rr = 1
	}
	s.db.Exec(`INSERT INTO recall_cache (query_norm, query, embedding, result_ids, reranked, store_version, created_at)
		VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(query_norm) DO UPDATE SET
			embedding=excluded.embedding, result_ids=excluded.result_ids,
			reranked=excluded.reranked, store_version=excluded.store_version, created_at=CURRENT_TIMESTAMP`,
		normalizeQuery(query), query, string(eb), string(rb), rr, s.version.Load())
}

// ClearRecallCache empties the cache (called on startup and available to tests).
func (s *Store) ClearRecallCache() { s.db.Exec(`DELETE FROM recall_cache`) }

// ---- P22: query-frequency log ---------------------------------------------

// LogQueryFreq records that a query was recalled, for picking offline-rerank targets.
func (s *Store) LogQueryFreq(query string) {
	n := normalizeQuery(query)
	if n == "" {
		return
	}
	s.db.Exec(`INSERT INTO query_freq (query_norm, query, hits, last_at)
		VALUES (?, ?, 1, CURRENT_TIMESTAMP)
		ON CONFLICT(query_norm) DO UPDATE SET hits = hits + 1, last_at = CURRENT_TIMESTAMP`, n, query)
}

// TopQueries returns the most frequently recalled raw queries, most-hit first.
func (s *Store) TopQueries(limit int) []string {
	if limit <= 0 {
		limit = 20
	}
	return s.queryStrings(`SELECT query FROM query_freq ORDER BY hits DESC, last_at DESC LIMIT ?`, limit)
}

// ---- P24: explicit usefulness signal --------------------------------------

// IncrementUsed bumps the explicit usefulness counter for a memory.
func (s *Store) IncrementUsed(id string) error {
	_, err := s.db.Exec(`UPDATE memories SET used_count = used_count + 1 WHERE id = ?`, id)
	if err == nil {
		s.bumpVersion()
	}
	return err
}

// GetUsedCounts batch-fetches used_count for the given memory IDs.
func (s *Store) GetUsedCounts(ids []string) map[string]int {
	out := make(map[string]int, len(ids))
	if len(ids) == 0 {
		return out
	}
	q := `SELECT id, used_count FROM memories WHERE id IN (` + placeholders(len(ids)) + `)`
	rows, err := s.db.Query(q, toAny(ids)...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int
		if rows.Scan(&id, &n) == nil {
			out[id] = n
		}
	}
	return out
}

// ---- P20: read-time conflict lookup ---------------------------------------

// OpenConflictsAmong returns open conflicts whose BOTH memories are in the given
// result set — i.e. contradictions the caller is about to see together.
func (s *Store) OpenConflictsAmong(ids []string) []Conflict {
	if len(ids) < 2 {
		return nil
	}
	in := placeholders(len(ids))
	q := `SELECT id, memory_a, memory_b, reason, status, created_at FROM conflicts
		WHERE status = 'open' AND memory_a IN (` + in + `) AND memory_b IN (` + in + `)`
	args := append(toAny(ids), toAny(ids)...)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Conflict
	for rows.Next() {
		var c Conflict
		if rows.Scan(&c.ID, &c.MemoryA, &c.MemoryB, &c.Reason, &c.Status, &c.CreatedAt) == nil {
			out = append(out, c)
		}
	}
	return out
}
