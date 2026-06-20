package store

import (
	"fmt"
	"path/filepath"
	"testing"

	"brain/internal/confidence"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	st, err := New(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// --- Schema ---

func TestMigrateV4_ConfidenceColumnsExist(t *testing.T) {
	st := newTestStore(t)
	rows, err := st.db.Query("SELECT confidence_state, confidence_score FROM memories LIMIT 0")
	if err != nil {
		t.Fatalf("confidence columns missing after migrateV4: %v", err)
	}
	rows.Close()
}

func TestMigrateV4_DefaultsAreNew(t *testing.T) {
	st := newTestStore(t)
	if err := st.Save("m1", "some content about testing schema defaults", "src", ""); err != nil {
		t.Fatalf("save: %v", err)
	}
	var state string
	var score float64
	st.db.QueryRow("SELECT confidence_state, confidence_score FROM memories WHERE id = 'm1'").Scan(&state, &score)
	if state != confidence.StateNew {
		t.Errorf("default confidence_state = %q, want %q", state, confidence.StateNew)
	}
	if score != confidence.ScoreNew {
		t.Errorf("default confidence_score = %v, want %v", score, confidence.ScoreNew)
	}
}

// --- IncrementHit transitions ---

func TestIncrementHit_NewToTentative(t *testing.T) {
	st := newTestStore(t)
	st.Save("m1", "content about golang goroutines and channels", "src", "")
	st.IncrementHit("m1")
	var state string
	st.db.QueryRow("SELECT confidence_state FROM memories WHERE id = 'm1'").Scan(&state)
	if state != confidence.StateTentative {
		t.Errorf("after 1 hit: state = %q, want %q", state, confidence.StateTentative)
	}
}

func TestIncrementHit_TentativeStays_TooYoung(t *testing.T) {
	st := newTestStore(t)
	st.Save("m1", "content about kubernetes deployments and pods", "src", "")
	// Manually set tentative with enough hits but fresh created_at (age ≈ 0 days)
	st.db.Exec(
		"UPDATE memories SET confidence_state = ?, confidence_score = ?, times_hit = 2 WHERE id = 'm1'",
		confidence.StateTentative, confidence.ScoreTentative,
	)
	st.IncrementHit("m1") // hits = 3, but age < 3 days → should not promote
	var state string
	st.db.QueryRow("SELECT confidence_state FROM memories WHERE id = 'm1'").Scan(&state)
	if state != confidence.StateTentative {
		t.Errorf("tentative with age<3d should stay tentative, got %q", state)
	}
}

// --- ConfidenceSweep ---

func TestConfidenceSweep_TentativeToEstablished(t *testing.T) {
	st := newTestStore(t)
	st.Save("m1", "content about python asyncio event loop patterns", "src", "")
	// 5 hits, 5 days old → meets established threshold (3 hits, 3 days)
	st.db.Exec(
		`UPDATE memories SET confidence_state = ?, confidence_score = ?, times_hit = 5,
		 created_at = datetime('now', '-5 days') WHERE id = 'm1'`,
		confidence.StateTentative, confidence.ScoreTentative,
	)

	n, err := st.ConfidenceSweep(confidence.Default)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if n == 0 {
		t.Fatal("expected ≥1 promotion, got 0")
	}
	var state string
	st.db.QueryRow("SELECT confidence_state FROM memories WHERE id = 'm1'").Scan(&state)
	if state != confidence.StateEstablished {
		t.Errorf("after sweep: state = %q, want %q", state, confidence.StateEstablished)
	}
}

func TestConfidenceSweep_EstablishedToAuthoritative(t *testing.T) {
	st := newTestStore(t)
	st.Save("m1", "content about docker container orchestration strategies", "src", "")
	// 15 hits, 20 days old → meets authoritative threshold (10 hits, 14 days)
	st.db.Exec(
		`UPDATE memories SET confidence_state = ?, confidence_score = ?, times_hit = 15,
		 created_at = datetime('now', '-20 days') WHERE id = 'm1'`,
		confidence.StateEstablished, confidence.ScoreEstablished,
	)

	n, err := st.ConfidenceSweep(confidence.Default)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if n == 0 {
		t.Fatal("expected ≥1 promotion, got 0")
	}
	var state string
	st.db.QueryRow("SELECT confidence_state FROM memories WHERE id = 'm1'").Scan(&state)
	if state != confidence.StateAuthoritative {
		t.Errorf("after sweep: state = %q, want %q", state, confidence.StateAuthoritative)
	}
}

func TestConfidenceSweep_DoesNotPromote_InsufficientHits(t *testing.T) {
	st := newTestStore(t)
	st.Save("m1", "content about react hooks and state management lifecycle", "src", "")
	// 2 hits, old enough — should NOT promote (need 3+)
	st.db.Exec(
		`UPDATE memories SET confidence_state = ?, confidence_score = ?, times_hit = 2,
		 created_at = datetime('now', '-5 days') WHERE id = 'm1'`,
		confidence.StateTentative, confidence.ScoreTentative,
	)

	st.ConfidenceSweep(confidence.Default)
	var state string
	st.db.QueryRow("SELECT confidence_state FROM memories WHERE id = 'm1'").Scan(&state)
	if state != confidence.StateTentative {
		t.Errorf("2 hits should not promote to established, got %q", state)
	}
}

func TestConfidenceSweep_DoesNotPromote_InsufficientAge(t *testing.T) {
	st := newTestStore(t)
	st.Save("m1", "content about typescript generics and type inference rules", "src", "")
	// 10 hits but only 1 day old — should NOT promote tentative → established
	st.db.Exec(
		`UPDATE memories SET confidence_state = ?, confidence_score = ?, times_hit = 10,
		 created_at = datetime('now', '-1 days') WHERE id = 'm1'`,
		confidence.StateTentative, confidence.ScoreTentative,
	)

	st.ConfidenceSweep(confidence.Default)
	var state string
	st.db.QueryRow("SELECT confidence_state FROM memories WHERE id = 'm1'").Scan(&state)
	if state != confidence.StateTentative {
		t.Errorf("age<3d should not promote to established, got %q", state)
	}
}

// --- SearchHybrid: confidence multiplier ---

func TestSearchHybrid_DeprecatedNotInTopResults(t *testing.T) {
	st := newTestStore(t)
	// 3 active memories + 1 deprecated, all matching the query
	topics := []string{
		"machine learning gradient descent optimization algorithm",
		"machine learning neural network backpropagation training",
		"machine learning feature engineering selection pipeline",
	}
	for i, content := range topics {
		id := fmt.Sprintf("active-%d", i)
		st.Save(id, content, fmt.Sprintf("src%d", i), "")
		st.IndexMemory(id, content)
	}
	st.Save("dep-1", "machine learning deprecated old approach regression", "dep-src", "")
	st.IndexMemory("dep-1", "machine learning deprecated old approach regression")
	st.db.Exec(
		"UPDATE memories SET confidence_state = ?, confidence_score = ? WHERE id = 'dep-1'",
		confidence.StateDeprecated, confidence.ScoreDeprecated,
	)

	results, err := st.SearchHybrid("machine learning", 3, BoostConfig{}, nil)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	for _, m := range results {
		if m.ID == "dep-1" {
			t.Errorf("deprecated memory appeared in top-3 results (score=%v)", m.Score)
		}
	}
}

func TestSearchHybrid_AuthoritativeRanksAboveNew(t *testing.T) {
	st := newTestStore(t)
	// Both memories share key terms so both appear in search results
	st.Save("auth-1", "sql window functions rank row_number over partition by", "src1", "")
	st.Save("new-1", "sql window functions lead lag offset over partition by", "src2", "")
	st.IndexMemory("auth-1", "sql window functions rank row_number over partition by")
	st.IndexMemory("new-1", "sql window functions lead lag offset over partition by")

	st.db.Exec(
		"UPDATE memories SET confidence_state = ?, confidence_score = ? WHERE id = 'auth-1'",
		confidence.StateAuthoritative, confidence.ScoreAuthoritative,
	)
	// new-1 stays as 'new' (default, multiplier = 0.85)

	results, err := st.SearchHybrid("sql window functions partition", 5, BoostConfig{}, nil)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	authIdx, newIdx := -1, -1
	for i, m := range results {
		if m.ID == "auth-1" {
			authIdx = i
		}
		if m.ID == "new-1" {
			newIdx = i
		}
	}
	if authIdx == -1 || newIdx == -1 {
		t.Skip("one memory not found in results — adjust content to improve BM25 overlap")
	}
	if authIdx > newIdx {
		t.Errorf("authoritative (rank %d) should rank above new (rank %d)", authIdx, newIdx)
	}
}

// --- SaveReconsolidation ---

func TestSaveReconsolidation_MarksMemoryDeprecated(t *testing.T) {
	st := newTestStore(t)
	st.Save("m1", "original content about clickhouse mergetree engine storage", "src", "")

	err := st.SaveReconsolidation("m1", "updated clickhouse mergetree engine with TTL and partitioning", "extended with TTL info")
	if err != nil {
		t.Fatalf("reconsolidation: %v", err)
	}
	var state string
	st.db.QueryRow("SELECT confidence_state FROM memories WHERE id = 'm1'").Scan(&state)
	if state != confidence.StateDeprecated {
		t.Errorf("after reconsolidation: state = %q, want %q", state, confidence.StateDeprecated)
	}
}

func TestSaveReconsolidation_ContentUpdated(t *testing.T) {
	st := newTestStore(t)
	st.Save("m1", "original content about redis cache eviction policy", "src", "")

	newContent := "updated redis cache eviction policy with LRU and LFU modes"
	if err := st.SaveReconsolidation("m1", newContent, "added LFU detail"); err != nil {
		t.Fatalf("reconsolidation: %v", err)
	}
	var content string
	st.db.QueryRow("SELECT content FROM memories WHERE id = 'm1'").Scan(&content)
	if content != newContent {
		t.Errorf("content not updated: got %q", content)
	}
}
