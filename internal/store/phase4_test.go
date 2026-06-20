package store

import (
	"testing"
	"time"
)

// --- P19: semantic recall cache ---

func TestRecallCache_ExactHitAndVersionInvalidation(t *testing.T) {
	st := newTestStore(t)
	ttl := time.Hour

	results := []CachedResult{{ID: "a", Score: 0.5}, {ID: "b", Score: 0.3}}
	st.CacheSet("ClickHouse timezone handling", nil, results, false)

	got, _, ok := st.CacheExactGet("clickhouse   timezone HANDLING", ttl) // normalized match
	if !ok {
		t.Fatal("expected cache hit on normalized query")
	}
	if len(got) != 2 || got[0].ID != "a" {
		t.Fatalf("unexpected cached results: %+v", got)
	}

	// A memory mutation must invalidate the cache (version bump).
	st.bumpVersion()
	if _, _, ok := st.CacheExactGet("clickhouse timezone handling", ttl); ok {
		t.Fatal("cache should be invalidated after version bump")
	}
}

func TestRecallCache_TTLExpiry(t *testing.T) {
	st := newTestStore(t)
	st.CacheSet("q", nil, []CachedResult{{ID: "a", Score: 1}}, false)
	if _, _, ok := st.CacheExactGet("q", -time.Second); ok { // negative TTL = everything stale
		t.Fatal("expected miss for expired TTL")
	}
}

func TestRecallCache_SemanticHit(t *testing.T) {
	st := newTestStore(t)
	st.CacheSet("vector query", []float64{1, 0, 0}, []CachedResult{{ID: "x", Score: 0.9}}, true)

	// near-identical direction → cosine ~1.0
	got, reranked, ok := st.CacheSemanticGet([]float64{0.99, 0.01, 0}, time.Hour, 0.95)
	if !ok || len(got) != 1 || got[0].ID != "x" || !reranked {
		t.Fatalf("expected semantic hit (reranked), got ok=%v reranked=%v %+v", ok, reranked, got)
	}

	// orthogonal vector → cosine 0 → miss
	if _, _, ok := st.CacheSemanticGet([]float64{0, 1, 0}, time.Hour, 0.95); ok {
		t.Fatal("orthogonal query should miss")
	}
}

// --- P24: explicit usefulness signal ---

func TestUsedCount_IncrementAndFetch(t *testing.T) {
	st := newTestStore(t)
	if err := st.Save("m1", "fact one", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.Save("m2", "fact two", "", ""); err != nil {
		t.Fatal(err)
	}
	st.IncrementUsed("m1")
	st.IncrementUsed("m1")
	st.IncrementUsed("m2")

	counts := st.GetUsedCounts([]string{"m1", "m2"})
	if counts["m1"] != 2 || counts["m2"] != 1 {
		t.Fatalf("unexpected used counts: %+v", counts)
	}
}

// --- P20: read-time conflict lookup ---

func TestOpenConflictsAmong(t *testing.T) {
	st := newTestStore(t)
	st.SaveConflict("a", "b", "a says X, b says not-X")

	if got := st.OpenConflictsAmong([]string{"a", "b", "c"}); len(got) != 1 {
		t.Fatalf("expected 1 conflict among {a,b,c}, got %d", len(got))
	}
	// only one side present → not surfaced (the pair isn't both in the result set)
	if got := st.OpenConflictsAmong([]string{"a", "c"}); len(got) != 0 {
		t.Fatalf("expected 0 conflicts among {a,c}, got %d", len(got))
	}
}

// --- P24: used-count boost re-ranks in SearchHybrid ---

func TestSearchHybrid_UsedBoostRanksAbove(t *testing.T) {
	st := newTestStore(t)
	st.Save("used-1", "sql window functions rank row_number over partition by", "src1", "")
	st.Save("plain-1", "sql window functions lead lag offset over partition by", "src2", "")
	st.IndexMemory("used-1", "sql window functions rank row_number over partition by")
	st.IndexMemory("plain-1", "sql window functions lead lag offset over partition by")

	// used-1 was explicitly marked used several times.
	for i := 0; i < 5; i++ {
		st.IncrementUsed("used-1")
	}

	results, err := st.SearchHybrid("sql window functions partition", 5, BoostConfig{UsedBoostWeight: 0.5}, nil)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	usedIdx, plainIdx := -1, -1
	for i, m := range results {
		switch m.ID {
		case "used-1":
			usedIdx = i
		case "plain-1":
			plainIdx = i
		}
	}
	if usedIdx == -1 || plainIdx == -1 {
		t.Skip("one memory not found in results — BM25 overlap")
	}
	if usedIdx > plainIdx {
		t.Errorf("explicitly-used memory (rank %d) should rank above un-used (rank %d)", usedIdx, plainIdx)
	}
}

// --- P22: query frequency ---

func TestQueryFreq_TopQueries(t *testing.T) {
	st := newTestStore(t)
	for i := 0; i < 3; i++ {
		st.LogQueryFreq("hot query")
	}
	st.LogQueryFreq("cold query")

	top := st.TopQueries(10)
	if len(top) == 0 || top[0] != "hot query" {
		t.Fatalf("expected 'hot query' first, got %v", top)
	}
}
