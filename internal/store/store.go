package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	_ "modernc.org/sqlite"

	"brain/internal/confidence"
)

type Store struct {
	db       *sql.DB
	mu       sync.RWMutex
	synonyms map[string][]string
	version  atomic.Int64 // bumped on every memory mutation; invalidates the P19 recall cache
}

type Memory struct {
	ID              string    `json:"id"`
	Content         string    `json:"content"`
	Source          string    `json:"source"`
	Tags            string    `json:"tags"`
	Score           float32   `json:"score"`
	CreatedAt       time.Time `json:"created_at"`
	TimesHit        int       `json:"times_hit"`
	ConfidenceState string    `json:"confidence_state"`
	ConfidenceScore float64   `json:"confidence_score"`
}

type Session struct {
	ID        string    `json:"id"`
	Project   string    `json:"project"`
	Summary   string    `json:"summary"`
	Topics    []string  `json:"topics"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Episode struct {
	ID          string    `json:"id"`
	EventType   string    `json:"event_type"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Entities    []string  `json:"entities"`
	OccurredAt  time.Time `json:"occurred_at"`
	Project     string    `json:"project"`
}

type JobRun struct {
	JobName string `json:"job_name"`
	URL     string `json:"url"`
	Status  string `json:"status"`
	Saved   int    `json:"saved"`
	Error   string `json:"error"`
	RanAt   string `json:"ran_at"`
}

// MemoryWithVector is a Memory plus its embedding vector (used by consolidation worker).
type MemoryWithVector struct {
	Memory
	Vector []float64
}

// KnowledgeGap records a low-confidence recall query for proactive gap detection.
type KnowledgeGap struct {
	ID        int64     `json:"id"`
	Query     string    `json:"query"`
	MaxScore  float64   `json:"max_score"`
	QueriedAt time.Time `json:"queried_at"`
}

// Reconsolidation records an automatic memory update: old content archived, new merged content applied.
type Reconsolidation struct {
	ID         int64     `json:"id"`
	MemoryID   string    `json:"memory_id"`
	OldContent string    `json:"old_content"`
	NewContent string    `json:"new_content"`
	Reason     string    `json:"reason"`
	CreatedAt  time.Time `json:"created_at"`
}

// BoostConfig controls post-RRF scoring adjustments.
type BoostConfig struct {
	RecencyWeight      float64   // how much to boost recent memories (0 = off)
	PopularityWeight   float64   // how much to boost frequently recalled memories (0 = off)
	TagBoostFactor     float64   // score multiplier for boosted tags (1.0 = off)
	BoostedTags        []string  // tags that receive the boost
	DecayLambda        float64   // exponential decay rate: score *= exp(-lambda * age_days)
	DecayLambdaBoosted float64   // faster decay for boosted-tag memories (decisions, todos)
	UsedBoostWeight    float64   // Phase 24: boost on explicit used_count (0 = off)
	TrustEnabled       bool      // Phase 16: apply source-trust tier multiplier
	AsOf               time.Time // Phase 14: if set, return memories valid at this instant
}

// ---- Setup -----------------------------------------------------------------

func New(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}

	db, err := sql.Open("sqlite", path+"?_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)

	if err := migrate(db); err != nil {
		return nil, err
	}
	st := &Store{db: db}
	if err := st.seedSynonyms(); err != nil {
		return nil, err
	}
	if err := st.loadSynonyms(); err != nil {
		return nil, err
	}
	st.ClearRecallCache() // P19: drop any cache from a previous process (version resets to 0 on start)
	return st, nil
}

func migrate(db *sql.DB) error {
	_, err := db.Exec(`
		-- Main memory table
		CREATE TABLE IF NOT EXISTS memories (
			id           TEXT PRIMARY KEY,
			content      TEXT NOT NULL,
			source       TEXT DEFAULT '',
			tags         TEXT DEFAULT '',
			content_hash TEXT UNIQUE NOT NULL,
			created_at   DATETIME DEFAULT CURRENT_TIMESTAMP,
			times_hit    INTEGER DEFAULT 0
		);

		-- FTS5 virtual table for BM25 full-text search
		-- porter = stemming (run/runs/running all match)
		-- unicode61 = handles non-english characters
		CREATE VIRTUAL TABLE IF NOT EXISTS memories_fts USING fts5(
			id       UNINDEXED,
			content,
			source   UNINDEXED,
			tags,
			content='memories',
			content_rowid='rowid',
			tokenize='porter unicode61'
		);

		-- Auto-sync FTS index when memories change
		CREATE TRIGGER IF NOT EXISTS memories_ai AFTER INSERT ON memories BEGIN
			INSERT INTO memories_fts(rowid, id, content, source, tags)
			VALUES (new.rowid, new.id, new.content, new.source, new.tags);
		END;

		CREATE TRIGGER IF NOT EXISTS memories_ad AFTER DELETE ON memories BEGIN
			INSERT INTO memories_fts(memories_fts, rowid, id, content, source, tags)
			VALUES ('delete', old.rowid, old.id, old.content, old.source, old.tags);
		END;

		-- TF-IDF term frequency table (per-chunk term stats)
		CREATE TABLE IF NOT EXISTS tfidf_terms (
			memory_id TEXT NOT NULL,
			term      TEXT NOT NULL,
			tf        REAL NOT NULL,
			PRIMARY KEY (memory_id, term)
		);
		CREATE INDEX IF NOT EXISTS idx_tfidf_term   ON tfidf_terms(term);
		CREATE INDEX IF NOT EXISTS idx_tfidf_memory ON tfidf_terms(memory_id);

		-- Document frequency (how many chunks contain each term)
		CREATE TABLE IF NOT EXISTS doc_freq (
			term TEXT PRIMARY KEY,
			df   INTEGER NOT NULL
		);

		-- Trigram index for fuzzy / partial-word matching
		CREATE TABLE IF NOT EXISTS trigrams (
			memory_id TEXT NOT NULL,
			trigram   TEXT NOT NULL,
			PRIMARY KEY (memory_id, trigram)
		);
		CREATE INDEX IF NOT EXISTS idx_trigram        ON trigrams(trigram);
		CREATE INDEX IF NOT EXISTS idx_trigram_memory ON trigrams(memory_id);

		-- Job run history
		CREATE TABLE IF NOT EXISTS job_runs (
			id       INTEGER PRIMARY KEY AUTOINCREMENT,
			job_name TEXT NOT NULL,
			url      TEXT DEFAULT '',
			status   TEXT NOT NULL,
			saved    INTEGER DEFAULT 0,
			error    TEXT DEFAULT '',
			ran_at   DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		-- Scheduler state
		CREATE TABLE IF NOT EXISTS scheduler_state (
			name        TEXT PRIMARY KEY,
			last_run    DATETIME,
			run_count   INTEGER DEFAULT 0,
			last_status TEXT DEFAULT ''
		);

		-- User-editable search synonyms (seeded from defaults, editable at runtime)
		CREATE TABLE IF NOT EXISTS synonyms (
			term  TEXT NOT NULL,
			alias TEXT NOT NULL,
			PRIMARY KEY (term, alias)
		);
		CREATE INDEX IF NOT EXISTS idx_synonym_term ON synonyms(term);

		-- Short-term memory: recent session summaries with TTL
		CREATE TABLE IF NOT EXISTS sessions (
			id         TEXT PRIMARY KEY,
			project    TEXT DEFAULT '',
			summary    TEXT NOT NULL,
			topics     TEXT DEFAULT '[]',
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			expires_at DATETIME NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_session_project ON sessions(project, created_at);
		CREATE INDEX IF NOT EXISTS idx_session_expires ON sessions(expires_at);

		-- Episodic memory: event timeline (decisions, bugs, discoveries, meetings)
		CREATE TABLE IF NOT EXISTS episodes (
			id          TEXT PRIMARY KEY,
			event_type  TEXT NOT NULL,
			title       TEXT NOT NULL,
			description TEXT DEFAULT '',
			entities    TEXT DEFAULT '[]',
			occurred_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			project     TEXT DEFAULT ''
		);
		CREATE INDEX IF NOT EXISTS idx_episode_type    ON episodes(event_type);
		CREATE INDEX IF NOT EXISTS idx_episode_time    ON episodes(occurred_at);
		CREATE INDEX IF NOT EXISTS idx_episode_project ON episodes(project, occurred_at);

		-- Semantic memory: vector embeddings (JSON float array, cosine similarity in Go)
		CREATE TABLE IF NOT EXISTS embeddings (
			memory_id TEXT PRIMARY KEY,
			vector    TEXT NOT NULL,
			model     TEXT DEFAULT ''
		);
	`)
	migrateV2(db)
	migrateV3(db)
	migrateV4(db)
	migrateV5(db)
	migrateV6(db)
	migrateV7(db)
	migrateV8(db)
	migrateV9(db)
	return err
}

// migrateV9 adds Phase 4 tables/columns:
//   - recall_cache: semantic recall cache (P19), invalidated by store_version bump
//   - query_freq:   per-query recall frequency, used to pick offline-rerank targets (P22)
//   - memories.used_count: explicit usefulness signal (P24), distinct from times_hit
func migrateV9(db *sql.DB) {
	db.Exec(`CREATE TABLE IF NOT EXISTS recall_cache (
		query_norm    TEXT PRIMARY KEY,
		query         TEXT NOT NULL,
		embedding     TEXT NOT NULL,
		result_ids    TEXT NOT NULL,
		reranked      INTEGER NOT NULL DEFAULT 0,
		store_version INTEGER NOT NULL,
		created_at    DATETIME DEFAULT CURRENT_TIMESTAMP
	)`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_recall_cache_created ON recall_cache(created_at DESC)`)
	db.Exec(`CREATE TABLE IF NOT EXISTS query_freq (
		query_norm TEXT PRIMARY KEY,
		query      TEXT NOT NULL,
		hits       INTEGER NOT NULL DEFAULT 1,
		last_at    DATETIME DEFAULT CURRENT_TIMESTAMP
	)`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_query_freq_hits ON query_freq(hits DESC)`)
	db.Exec(`ALTER TABLE memories ADD COLUMN used_count INTEGER NOT NULL DEFAULT 0`)
}

// migrateV2 adds Phase 2 tables idempotently. Errors are intentionally ignored:
// ALTER TABLE fails silently if column exists; CREATE TABLE/INDEX IF NOT EXISTS is safe.
func migrateV2(db *sql.DB) {
	db.Exec(`ALTER TABLE memories ADD COLUMN consolidated INTEGER DEFAULT 0`)
	db.Exec(`CREATE TABLE IF NOT EXISTS consolidations (
		id         TEXT PRIMARY KEY,
		summary_id TEXT NOT NULL,
		source_ids TEXT NOT NULL,
		topic      TEXT DEFAULT '',
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	)`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_consolidation_summary ON consolidations(summary_id)`)
	db.Exec(`CREATE TABLE IF NOT EXISTS knowledge_gaps (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		query      TEXT NOT NULL,
		max_score  REAL NOT NULL DEFAULT 0,
		queried_at DATETIME DEFAULT CURRENT_TIMESTAMP
	)`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_gap_queried ON knowledge_gaps(queried_at DESC)`)
}

// migrateV3 adds reconsolidation audit table (Phase 3).
func migrateV3(db *sql.DB) {
	db.Exec(`CREATE TABLE IF NOT EXISTS reconsolidations (
		id          INTEGER PRIMARY KEY AUTOINCREMENT,
		memory_id   TEXT NOT NULL,
		old_content TEXT NOT NULL,
		new_content TEXT NOT NULL,
		reason      TEXT DEFAULT '',
		created_at  DATETIME DEFAULT CURRENT_TIMESTAMP
	)`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_reconsolidation_memory  ON reconsolidations(memory_id)`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_reconsolidation_created ON reconsolidations(created_at DESC)`)
}

// migrateV4 adds SMART confidence state machine columns.
func migrateV4(db *sql.DB) {
	db.Exec(`ALTER TABLE memories ADD COLUMN confidence_state TEXT NOT NULL DEFAULT 'new'`)
	db.Exec(`ALTER TABLE memories ADD COLUMN confidence_score REAL NOT NULL DEFAULT 0.25`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_memory_confidence ON memories(confidence_state)`)
}

// migrateV5 adds the Phase 16 source-trust tier column. Existing memories default
// to the neutral 'derived' tier (1.0 multiplier) so ranking is unchanged.
func migrateV5(db *sql.DB) {
	db.Exec(`ALTER TABLE memories ADD COLUMN source_tier TEXT NOT NULL DEFAULT 'derived'`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_memory_source_tier ON memories(source_tier)`)
}

// migrateV6 adds the Phase 14 bitemporal validity columns. valid_from is
// backfilled from created_at; valid_until stays NULL (= currently valid).
func migrateV6(db *sql.DB) {
	db.Exec(`ALTER TABLE memories ADD COLUMN valid_from DATETIME`)
	db.Exec(`ALTER TABLE memories ADD COLUMN valid_until DATETIME`)
	db.Exec(`UPDATE memories SET valid_from = created_at WHERE valid_from IS NULL`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_memory_valid_until ON memories(valid_until)`)
}

// migrateV7 adds the Phase 12 knowledge-graph tables: entities, relations, and
// the entity↔memory link table.
func migrateV7(db *sql.DB) {
	db.Exec(`CREATE TABLE IF NOT EXISTS kg_entities (
		id        TEXT PRIMARY KEY,
		name      TEXT NOT NULL,
		kind      TEXT DEFAULT '',
		mem_count INTEGER DEFAULT 0
	)`)
	db.Exec(`CREATE TABLE IF NOT EXISTS kg_relations (
		src_id    TEXT NOT NULL,
		dst_id    TEXT NOT NULL,
		kind      TEXT NOT NULL,
		memory_id TEXT NOT NULL,
		weight    REAL DEFAULT 1.0,
		PRIMARY KEY (src_id, dst_id, kind, memory_id)
	)`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_kg_rel_src ON kg_relations(src_id)`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_kg_rel_dst ON kg_relations(dst_id)`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_kg_rel_mem ON kg_relations(memory_id)`)
	db.Exec(`CREATE TABLE IF NOT EXISTS kg_entity_memories (
		entity_id TEXT NOT NULL,
		memory_id TEXT NOT NULL,
		PRIMARY KEY (entity_id, memory_id)
	)`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_kg_em_entity ON kg_entity_memories(entity_id)`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_kg_em_memory ON kg_entity_memories(memory_id)`)
}

// migrateV8 adds the Phase 15 conflicts table for the consistency auditor.
func migrateV8(db *sql.DB) {
	db.Exec(`CREATE TABLE IF NOT EXISTS conflicts (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		memory_a   TEXT NOT NULL,
		memory_b   TEXT NOT NULL,
		reason     TEXT DEFAULT '',
		status     TEXT NOT NULL DEFAULT 'open',
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	)`)
	db.Exec(`CREATE INDEX IF NOT EXISTS idx_conflict_status ON conflicts(status, created_at DESC)`)
}

func (s *Store) Close() error { return s.db.Close() }

// ---- Synonyms --------------------------------------------------------------

// seedSynonyms writes defaultSynonyms to the DB on first run (empty table).
func (s *Store) seedSynonyms() error {
	var count int
	s.db.QueryRow("SELECT COUNT(*) FROM synonyms").Scan(&count)
	if count > 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for term, aliases := range defaultSynonyms {
		for _, alias := range aliases {
			tx.Exec(`INSERT OR IGNORE INTO synonyms (term, alias) VALUES (?, ?)`, term, alias)
		}
	}
	return tx.Commit()
}

// loadSynonyms reads all synonyms from DB into the in-memory cache.
func (s *Store) loadSynonyms() error {
	rows, err := s.db.Query("SELECT term, alias FROM synonyms ORDER BY term")
	if err != nil {
		return err
	}
	defer rows.Close()
	m := map[string][]string{}
	for rows.Next() {
		var term, alias string
		if err := rows.Scan(&term, &alias); err != nil {
			continue
		}
		m[term] = append(m[term], alias)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	s.synonyms = m
	s.mu.Unlock()
	return nil
}

// AddSynonym persists a new term→alias pair and reloads the cache.
func (s *Store) AddSynonym(term, alias string) error {
	term = strings.ToLower(strings.TrimSpace(term))
	alias = strings.ToLower(strings.TrimSpace(alias))
	if term == "" || alias == "" {
		return fmt.Errorf("term and alias must not be empty")
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO synonyms (term, alias) VALUES (?, ?)`, term, alias); err != nil {
		return err
	}
	return s.loadSynonyms()
}

// RemoveSynonym deletes a term→alias pair and reloads the cache.
func (s *Store) RemoveSynonym(term, alias string) error {
	term = strings.ToLower(strings.TrimSpace(term))
	alias = strings.ToLower(strings.TrimSpace(alias))
	if _, err := s.db.Exec(`DELETE FROM synonyms WHERE term = ? AND alias = ?`, term, alias); err != nil {
		return err
	}
	return s.loadSynonyms()
}

// ListSynonyms returns a snapshot of the current synonym cache.
func (s *Store) ListSynonyms() map[string][]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string][]string, len(s.synonyms))
	for k, v := range s.synonyms {
		aliases := make([]string, len(v))
		copy(aliases, v)
		out[k] = aliases
	}
	return out
}

// ---- Write -----------------------------------------------------------------

func (s *Store) Save(id, content, source, tags string) error {
	return s.SaveWithTier(id, content, source, tags, TierDerived)
}

// SaveWithTier saves a memory with an explicit source-trust tier (Phase 16).
// Save() delegates here with the neutral 'derived' tier.
func (s *Store) SaveWithTier(id, content, source, tags, tier string) error {
	h := hash(content)
	if tier == "" {
		tier = TierDerived
	}
	_, err := s.db.Exec(`
		INSERT INTO memories (id, content, source, tags, content_hash, source_tier, valid_from)
		VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(content_hash) DO NOTHING
	`, id, content, source, tags, h, tier)
	if err == nil {
		s.bumpVersion()
	}
	return err
}

func (s *Store) HashExists(content string) (bool, string, error) {
	h := hash(content)
	var id string
	err := s.db.QueryRow("SELECT id FROM memories WHERE content_hash = ?", h).Scan(&id)
	if err == sql.ErrNoRows {
		return false, "", nil
	}
	return err == nil, id, err
}

func (s *Store) Delete(id string) error {
	_, err := s.db.Exec("DELETE FROM memories WHERE id = ?", id)
	if err == nil {
		s.bumpVersion()
	}
	return err
}

func (s *Store) IncrementHit(id string) {
	s.db.Exec("UPDATE memories SET times_hit = times_hit + 1 WHERE id = ?", id)
	s.checkConfidenceTransition(id)
}

// checkConfidenceTransition fires after a hit and advances the confidence state
// if the memory now meets the threshold for the next state.
func (s *Store) checkConfidenceTransition(id string) {
	var timesHit int
	var state string
	var createdAt time.Time
	if err := s.db.QueryRow(
		`SELECT times_hit, confidence_state, created_at FROM memories WHERE id = ?`, id,
	).Scan(&timesHit, &state, &createdAt); err != nil {
		return
	}
	ageDays := time.Since(createdAt).Hours() / 24
	next, score := confidence.Transition(state, timesHit, ageDays, confidence.Default)
	if next != state {
		s.db.Exec(
			`UPDATE memories SET confidence_state = ?, confidence_score = ? WHERE id = ?`,
			next, score, id,
		)
	}
}

// IndexMemory builds TF-IDF and trigram indexes for a memory chunk.
// Call this right after Save() for every new chunk.
func (s *Store) IndexMemory(id, content string) error {
	tokens := tokenize(content)
	if len(tokens) == 0 {
		return nil
	}

	termCount := map[string]int{}
	for _, t := range tokens {
		termCount[t]++
	}
	total := float64(len(tokens))

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for term, count := range termCount {
		// log-normalized TF is more robust than raw frequency
		tf := math.Log(1 + float64(count)/total)

		tx.Exec(`
			INSERT INTO tfidf_terms (memory_id, term, tf)
			VALUES (?, ?, ?)
			ON CONFLICT(memory_id, term) DO UPDATE SET tf = excluded.tf
		`, id, term, tf)

		tx.Exec(`
			INSERT INTO doc_freq (term, df) VALUES (?, 1)
			ON CONFLICT(term) DO UPDATE SET df = df + 1
		`, term)
	}

	seen := map[string]bool{}
	for _, t := range tokens {
		for _, tri := range makeTrigrams(t) {
			if !seen[tri] {
				tx.Exec(`INSERT OR IGNORE INTO trigrams (memory_id, trigram) VALUES (?, ?)`, id, tri)
				seen[tri] = true
			}
		}
	}

	return tx.Commit()
}

// AllMemories returns every memory in insertion order (used by reindex).
func (s *Store) AllMemories() ([]Memory, error) {
	rows, err := s.db.Query(`
		SELECT id, content, source, tags, created_at, times_hit, confidence_state, confidence_score
		FROM memories ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []Memory
	for rows.Next() {
		var m Memory
		if err := rows.Scan(&m.ID, &m.Content, &m.Source, &m.Tags, &m.CreatedAt, &m.TimesHit, &m.ConfidenceState, &m.ConfidenceScore); err != nil {
			continue
		}
		results = append(results, m)
	}
	return results, rows.Err()
}

// ---- Search (BM25) ---------------------------------------------------------

// Search uses SQLite FTS5 BM25 ranking with a small popularity boost.
func (s *Store) Search(query string, topK int) ([]Memory, error) {
	if topK <= 0 {
		topK = 5
	}

	ftsQuery := s.buildFTSQuery(query)
	if ftsQuery == "" {
		return nil, nil
	}

	rows, err := s.db.Query(`
		SELECT m.id, m.content, m.source, m.tags,
		       CAST((-bm25(memories_fts)) * (1.0 + 0.05 * CAST(m.times_hit AS REAL)) AS REAL) AS score,
		       m.created_at, m.times_hit, m.confidence_state, m.confidence_score
		FROM memories_fts
		JOIN memories m ON m.id = memories_fts.id
		WHERE memories_fts MATCH ?
		ORDER BY score DESC
		LIMIT ?
	`, ftsQuery, topK)
	if err != nil {
		return s.searchFallback(query, topK)
	}
	defer rows.Close()

	var results []Memory
	for rows.Next() {
		var m Memory
		if err := rows.Scan(&m.ID, &m.Content, &m.Source, &m.Tags, &m.Score, &m.CreatedAt, &m.TimesHit, &m.ConfidenceState, &m.ConfidenceScore); err != nil {
			continue
		}
		results = append(results, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if len(results) == 0 {
		return s.searchFallback(query, topK)
	}
	return results, nil
}

// searchFallback uses simple LIKE when FTS returns nothing.
func (s *Store) searchFallback(query string, topK int) ([]Memory, error) {
	words := strings.Fields(query)
	if len(words) == 0 {
		return nil, nil
	}

	conditions := make([]string, len(words))
	args := make([]interface{}, len(words)+1)
	for i, w := range words {
		conditions[i] = "content LIKE ?"
		args[i] = "%" + w + "%"
	}
	args[len(words)] = topK

	rows, err := s.db.Query(fmt.Sprintf(`
		SELECT id, content, source, tags, 1.0 AS score, created_at, times_hit, confidence_state, confidence_score
		FROM memories
		WHERE %s
		ORDER BY times_hit DESC, created_at DESC
		LIMIT ?
	`, strings.Join(conditions, " OR ")), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []Memory
	for rows.Next() {
		var m Memory
		if err := rows.Scan(&m.ID, &m.Content, &m.Source, &m.Tags, &m.Score, &m.CreatedAt, &m.TimesHit, &m.ConfidenceState, &m.ConfidenceScore); err != nil {
			continue
		}
		results = append(results, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// ---- Search (TF-IDF) -------------------------------------------------------

// SearchTFIDF scores memories using TF-IDF math.
// Complements BM25: TF-IDF handles term weighting differently and often
// surfaces different relevant results for the same query.
func (s *Store) SearchTFIDF(query string, topK int) ([]Memory, error) {
	tokens := tokenize(query)
	if len(tokens) == 0 {
		return nil, nil
	}

	var totalDocs float64
	s.db.QueryRow("SELECT COUNT(*) FROM memories").Scan(&totalDocs)
	if totalDocs == 0 {
		return nil, nil
	}

	scores := map[string]float64{}
	for _, term := range tokens {
		var df float64
		s.db.QueryRow("SELECT df FROM doc_freq WHERE term = ?", term).Scan(&df)
		if df == 0 {
			continue
		}
		// IDF with +1 smoothing prevents division by zero and reduces weight of
		// terms that appear in nearly every document
		idf := math.Log(totalDocs/df + 1)

		rows, err := s.db.Query("SELECT memory_id, tf FROM tfidf_terms WHERE term = ?", term)
		if err != nil {
			continue
		}
		for rows.Next() {
			var memID string
			var tf float64
			rows.Scan(&memID, &tf)
			scores[memID] += tf * idf
		}
		rows.Close()
	}

	if len(scores) == 0 {
		return nil, nil
	}

	type scoredID struct {
		id    string
		score float64
	}
	ranked := make([]scoredID, 0, len(scores))
	for id, score := range scores {
		ranked = append(ranked, scoredID{id, score})
	}
	sort.Slice(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })

	if topK > len(ranked) {
		topK = len(ranked)
	}

	results := make([]Memory, 0, topK)
	for _, item := range ranked[:topK] {
		var m Memory
		err := s.db.QueryRow(`
			SELECT id, content, source, tags, created_at, times_hit, confidence_state, confidence_score
			FROM memories WHERE id = ?
		`, item.id).Scan(&m.ID, &m.Content, &m.Source, &m.Tags, &m.CreatedAt, &m.TimesHit, &m.ConfidenceState, &m.ConfidenceScore)
		if err == nil {
			m.Score = float32(item.score)
			results = append(results, m)
		}
	}
	return results, nil
}

// ---- Search (Trigram) ------------------------------------------------------

// SearchTrigram finds memories by partial/fuzzy word matching using trigrams.
// Score is the Jaccard-like ratio: matched trigrams / total query trigrams.
// Catches typos, partial words, and terms not in the FTS vocabulary.
func (s *Store) SearchTrigram(query string, topK int) ([]Memory, error) {
	tokens := tokenize(query)
	if len(tokens) == 0 {
		return nil, nil
	}

	queryTrigrams := map[string]bool{}
	for _, t := range tokens {
		for _, tri := range makeTrigrams(t) {
			queryTrigrams[tri] = true
		}
	}
	totalQ := float64(len(queryTrigrams))
	if totalQ == 0 {
		return nil, nil
	}

	matchCount := map[string]int{}
	for tri := range queryTrigrams {
		rows, err := s.db.Query("SELECT memory_id FROM trigrams WHERE trigram = ?", tri)
		if err != nil {
			continue
		}
		for rows.Next() {
			var id string
			rows.Scan(&id)
			matchCount[id]++
		}
		rows.Close()
	}

	if len(matchCount) == 0 {
		return nil, nil
	}

	type scoredID struct {
		id    string
		score float64
	}
	ranked := make([]scoredID, 0, len(matchCount))
	for id, count := range matchCount {
		ranked = append(ranked, scoredID{id, float64(count) / totalQ})
	}
	sort.Slice(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })

	if topK > len(ranked) {
		topK = len(ranked)
	}

	results := make([]Memory, 0, topK)
	for _, item := range ranked[:topK] {
		var m Memory
		err := s.db.QueryRow(`
			SELECT id, content, source, tags, created_at, times_hit, confidence_state, confidence_score
			FROM memories WHERE id = ?
		`, item.id).Scan(&m.ID, &m.Content, &m.Source, &m.Tags, &m.CreatedAt, &m.TimesHit, &m.ConfidenceState, &m.ConfidenceScore)
		if err == nil {
			m.Score = float32(item.score)
			results = append(results, m)
		}
	}
	return results, nil
}

// ---- Search (Hybrid: BM25 + TF-IDF + Trigram → RRF → boosts) --------------

// SearchHybrid runs BM25, TF-IDF, and Trigram search concurrently,
// merges results using Reciprocal Rank Fusion, then applies recency,
// popularity, and tag boosts. Source diversity limits results per URL.
func (s *Store) SearchHybrid(query string, topK int, cfg BoostConfig, vecResults []Memory) ([]Memory, error) {
	fetchK := topK * 4
	if fetchK < 20 {
		fetchK = 20
	}
	if fetchK > 100 {
		fetchK = 100
	}

	type result struct {
		mems []Memory
		err  error
	}
	bm25Ch    := make(chan result, 1)
	tfidfCh   := make(chan result, 1)
	trigramCh := make(chan result, 1)

	go func() { r, e := s.Search(query, fetchK); bm25Ch <- result{r, e} }()
	go func() { r, e := s.SearchTFIDF(query, fetchK); tfidfCh <- result{r, e} }()
	go func() { r, e := s.SearchTrigram(query, fetchK); trigramCh <- result{r, e} }()

	bm25Res    := (<-bm25Ch).mems
	tfidfRes   := (<-tfidfCh).mems
	trigramRes := (<-trigramCh).mems

	// RRF: score = Σ 1/(k + rank) across all lists.
	// k=60 is the standard value — dampens top-rank dominance.
	const rrfK = 60.0
	rrfScores := map[string]float64{}
	memCache  := map[string]Memory{}

	applyRRF := func(mems []Memory) {
		for rank, m := range mems {
			rrfScores[m.ID] += 1.0 / (rrfK + float64(rank+1))
			if _, exists := memCache[m.ID]; !exists {
				memCache[m.ID] = m
			}
		}
	}
	applyRRF(bm25Res)
	applyRRF(tfidfRes)
	applyRRF(trigramRes)
	applyRRF(vecResults)

	if len(rrfScores) == 0 {
		return s.Search(query, topK) // fallback to plain BM25
	}

	// Build boosted-tag lookup
	boostedTags := map[string]bool{}
	for _, t := range cfg.BoostedTags {
		boostedTags[strings.ToLower(t)] = true
	}

	// Phase 14/16: batch-fetch validity + trust metadata for the candidate set,
	// only when one of those features is active (keeps the default path query-free).
	var meta map[string]MemoryMeta
	if cfg.TrustEnabled || !cfg.AsOf.IsZero() {
		ids := make([]string, 0, len(rrfScores))
		for id := range rrfScores {
			ids = append(ids, id)
		}
		meta = s.GetMemoryMeta(ids)
	}

	// Phase 24: batch-fetch explicit usefulness counts for the candidate set.
	var usedCounts map[string]int
	if cfg.UsedBoostWeight > 0 {
		ids := make([]string, 0, len(rrfScores))
		for id := range rrfScores {
			ids = append(ids, id)
		}
		usedCounts = s.GetUsedCounts(ids)
	}
	excluded := map[string]bool{}

	for id, score := range rrfScores {
		m := memCache[id]

		// Recency boost: score × (1 + w / log(days_old + 2))
		// Newer memories get a larger boost; decays logarithmically
		if cfg.RecencyWeight > 0 && !m.CreatedAt.IsZero() {
			daysOld := time.Since(m.CreatedAt).Hours() / 24
			score *= 1 + cfg.RecencyWeight/math.Log(daysOld+2)
		}

		// Popularity boost: score × (1 + w × log(hits + 1))
		// Logarithmic so one hit gives a meaningful bump but 1000 hits
		// doesn't dominate over relevance
		if cfg.PopularityWeight > 0 && m.TimesHit > 0 {
			score *= 1 + cfg.PopularityWeight*math.Log(float64(m.TimesHit)+1)
		}

		// Phase 24: explicit usefulness boost — facts the caller marked as actually used
		// rank above merely-retrieved ones. Distinct signal from TimesHit popularity.
		if cfg.UsedBoostWeight > 0 && usedCounts != nil {
			if u := usedCounts[id]; u > 0 {
				score *= 1 + cfg.UsedBoostWeight*math.Log(float64(u)+1)
			}
		}

		// Tag boost: multiply score for memories with priority tags
		if cfg.TagBoostFactor > 1.0 {
			memTags := strings.ToLower(m.Tags)
			for tag := range boostedTags {
				if strings.Contains(memTags, tag) {
					score *= cfg.TagBoostFactor
					break
				}
			}
		}

		// Memory decay: older memories score lower via exponential decay.
		// Boosted-tag memories (decisions, todos) decay faster — stale priorities
		// should fade even if they were once highly relevant.
		if cfg.DecayLambda > 0 && !m.CreatedAt.IsZero() {
			ageDays := time.Since(m.CreatedAt).Hours() / 24
			lambda := cfg.DecayLambda
			if cfg.DecayLambdaBoosted > 0 {
				memTags := strings.ToLower(m.Tags)
				for tag := range boostedTags {
					if strings.Contains(memTags, tag) {
						lambda = cfg.DecayLambdaBoosted
						break
					}
				}
			}
			score *= math.Exp(-lambda * ageDays)
		}

		// Phase 14: bitemporal validity. For a historical (as_of) query, keep only
		// memories whose validity window contains as_of — surfacing superseded facts
		// that were true then. Normal queries (AsOf zero) are unaffected.
		md, hasMeta := meta[id]
		inHistory := false
		if !cfg.AsOf.IsZero() {
			if !hasMeta || !validAt(md, cfg.AsOf) {
				excluded[id] = true
				rrfScores[id] = score
				continue
			}
			inHistory = true
		}

		// Confidence multiplier: boosts authoritative/established, penalises new,
		// and zeros out deprecated (effectively excluding them from results).
		// In a historical query, a deprecated-but-in-window memory is kept (neutral).
		if mult, ok := confidence.Multiplier[m.ConfidenceState]; ok {
			if !(inHistory && m.ConfidenceState == confidence.StateDeprecated) {
				score *= mult
			}
		}

		// Phase 16: source-trust tier multiplier (opt-in via TrustEnabled).
		if cfg.TrustEnabled && hasMeta {
			score *= TrustMultiplierFor(md.SourceTier)
		}

		rrfScores[id] = score
	}

	type finalScore struct {
		id    string
		score float64
	}
	ranked := make([]finalScore, 0, len(rrfScores))
	for id, score := range rrfScores {
		if excluded[id] {
			continue
		}
		ranked = append(ranked, finalScore{id, score})
	}
	sort.Slice(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })

	// Source diversity: cap at 2 results per source URL so one article
	// doesn't fill all top-K slots with its own chunks
	sourceCounts := map[string]int{}
	results := make([]Memory, 0, topK)
	for _, fs := range ranked {
		if len(results) >= topK {
			break
		}
		m := memCache[fs.id]
		if sourceCounts[m.Source] >= 2 {
			continue
		}
		sourceCounts[m.Source]++
		m.Score = float32(fs.score)
		results = append(results, m)
	}
	return results, nil
}

// ---- FTS5 query builder ----------------------------------------------------

// defaultSynonyms seeds the synonyms table on first run.
// After seeding, synonyms live in SQLite and are editable via add_synonym / remove_synonym.
var defaultSynonyms = map[string][]string{

	// ---- AI / ML / LLM -------------------------------------------------------
	"llm":               {"language model"},
	"llms":              {"language model"},
	"ai":                {"artificial intelligence"},
	"ml":                {"machine learning"},
	"dl":                {"deep learning"},
	"rl":                {"reinforcement learning"},
	"rlhf":              {"reinforcement learning human feedback"},
	"nlp":               {"natural language processing"},
	"nlu":               {"natural language understanding"},
	"nlg":               {"natural language generation"},
	"cv":                {"computer vision"},
	"rag":               {"retrieval augmented generation"},
	"gpt":               {"chatgpt", "openai"},
	"chatgpt":           {"gpt", "openai"},
	"claude":            {"anthropic"},
	"gemini":            {"google deepmind"},
	"llama":             {"meta ai"},
	"transformer":       {"attention mechanism"},
	"bert":              {"bidirectional encoder"},
	"embedding":         {"vector", "representation"},
	"vector":            {"embedding", "representation"},
	"finetune":          {"fine-tuning", "finetuning"},
	"finetuning":        {"fine-tuning", "finetune"},
	"pretrain":          {"pre-training", "pretraining"},
	"pretraining":       {"pre-training", "pretrain"},
	"inference":         {"serving", "prediction"},
	"serving":           {"inference", "deployment"},
	"quantization":      {"compression", "quantize"},
	"pruning":           {"compression", "sparsity"},
	"distillation":      {"knowledge distillation", "model compression"},
	"hallucination":     {"confabulation", "fabrication"},
	"grounding":         {"factuality", "factual accuracy"},
	"prompt":            {"instruction", "query"},
	"prompting":         {"prompt engineering"},
	"agentic":           {"agent", "autonomous"},
	"agent":             {"autonomous"},
	"autonomous":        {"agent", "agentic"},
	"multimodal":        {"vision language model"},
	"vlm":               {"vision language model"},
	"moe":               {"mixture of experts"},
	"lora":              {"low-rank adaptation"},
	"peft":              {"parameter efficient fine-tuning"},

	// ---- Data science / analytics --------------------------------------------
	"ds":                {"data science"},
	"da":                {"data analytics"},
	"de":                {"data engineering"},
	"etl":               {"extract transform load"},
	"elt":               {"extract load transform"},
	"dw":                {"data warehouse"},
	"datalake":          {"data lake"},
	"lakehouse":         {"data lakehouse"},
	"olap":              {"analytical processing"},
	"oltp":              {"transactional processing"},
	"bi":                {"business intelligence"},
	"kpi":               {"key performance indicator"},
	"dashboard":         {"report", "visualization"},
	"pipeline":          {"workflow", "dataflow"},
	"batch":             {"bulk processing"},
	"streaming":         {"realtime", "stream processing"},
	"realtime":          {"streaming", "real-time"},
	"spark":             {"apache spark"},
	"flink":             {"apache flink"},
	"kafka":             {"apache kafka"},
	"airflow":           {"apache airflow"},
	"dbt":               {"data build tool"},
	"pandas":            {"dataframe"},
	"dataframe":         {"pandas", "tabular data"},
	"sklearn":           {"scikit-learn"},
	"scikit":            {"sklearn", "scikit-learn"},
	"tensorflow":        {"tf", "keras"},
	"tf":                {"tensorflow", "keras"},
	"pytorch":           {"torch"},
	"torch":             {"pytorch"},
	"huggingface":       {"transformers library"},
	"hf":                {"huggingface"},
	"mlflow":            {"experiment tracking"},
	"feature":           {"feature engineering", "feature store"},
	"parquet":           {"columnar storage"},
	"avro":              {"schema serialization"},

	// ---- Databases -----------------------------------------------------------
	"db":                {"database"},
	"database":          {"db"},
	"sql":               {"structured query language", "relational database"},
	"nosql":             {"non-relational database"},
	"rdbms":             {"relational database"},
	"postgres":          {"postgresql"},
	"postgresql":        {"postgres"},
	"mysql":             {"relational database"},
	"mongo":             {"mongodb"},
	"mongodb":           {"mongo", "document database"},
	"redis":             {"cache", "key-value store"},
	"elastic":           {"elasticsearch"},
	"elasticsearch":     {"elastic", "search engine"},
	"cassandra":         {"wide column store"},
	"dynamodb":          {"amazon dynamodb"},
	"bigquery":          {"google bigquery"},
	"snowflake":         {"cloud data warehouse"},
	"clickhouse":        {"analytical database"},
	"sqlite":            {"embedded database"},
	"vectordb":          {"vector database"},
	"pinecone":          {"vector database"},
	"weaviate":          {"vector database"},
	"qdrant":            {"vector database"},
	"chroma":            {"vector database"},
	"orm":               {"object relational mapping"},
	"migration":         {"schema migration", "database migration"},
	"replication":       {"database replication"},
	"sharding":          {"database sharding", "horizontal scaling"},

	// ---- Programming languages -----------------------------------------------
	"js":                {"javascript"},
	"javascript":        {"js"},
	"ts":                {"typescript"},
	"typescript":        {"ts"},
	"py":                {"python"},
	"python":            {"py"},
	"golang":            {"go language"},
	"rb":                {"ruby"},
	"ruby":              {"rb"},
	"rs":                {"rust"},
	"rust":              {"rs"},
	"cpp":               {"c++"},
	"cs":                {"c#"},
	"jvm":               {"java virtual machine"},
	"kotlin":            {"android development"},
	"swift":             {"ios development"},
	"php":               {"hypertext preprocessor"},
	"bash":              {"shell script"},
	"sh":                {"bash", "shell"},

	// ---- Web / Backend / Frameworks ------------------------------------------
	"api":               {"interface", "endpoint"},
	"rest":              {"restful", "http api"},
	"restful":           {"rest", "http api"},
	"graphql":           {"query language api"},
	"grpc":              {"remote procedure call"},
	"rpc":               {"remote procedure call"},
	"http":              {"hypertext transfer protocol"},
	"https":             {"secure http", "tls"},
	"websocket":         {"ws", "realtime connection"},
	"node":              {"nodejs"},
	"nodejs":            {"node", "javascript server"},
	"react":             {"frontend framework", "jsx"},
	"vue":               {"vuejs", "frontend framework"},
	"angular":           {"frontend framework"},
	"nextjs":            {"react framework", "server side rendering"},
	"nuxt":              {"vue framework", "server side rendering"},
	"django":            {"python web framework"},
	"flask":             {"python microframework"},
	"fastapi":           {"python async api"},
	"spring":            {"java framework"},
	"laravel":           {"php framework"},
	"rails":             {"ruby on rails"},
	"ssr":               {"server side rendering"},
	"csr":               {"client side rendering"},
	"spa":               {"single page application"},
	"pwa":               {"progressive web app"},

	// ---- Cloud / Infrastructure ----------------------------------------------
	"aws":               {"amazon web services"},
	"gcp":               {"google cloud platform"},
	"azure":             {"microsoft azure"},
	"cloud":             {"cloud computing"},
	"serverless":        {"faas", "function as a service"},
	"faas":              {"serverless", "function as a service"},
	"paas":              {"platform as a service"},
	"saas":              {"software as a service"},
	"iaas":              {"infrastructure as a service"},
	"k8s":               {"kubernetes"},
	"kubernetes":        {"k8s", "container orchestration"},
	"docker":            {"container"},
	"container":         {"docker", "containerization"},
	"helm":              {"kubernetes package manager"},
	"terraform":         {"infrastructure as code"},
	"iac":               {"infrastructure as code"},
	"ansible":           {"configuration management"},
	"ci":                {"continuous integration"},
	"cd":                {"continuous deployment", "continuous delivery"},
	"cicd":              {"continuous integration", "continuous deployment"},
	"devops":            {"development operations"},
	"sre":               {"site reliability engineering"},
	"gitops":            {"git operations", "deployment automation"},
	"lb":                {"load balancer"},
	"cdn":               {"content delivery network"},
	"dns":               {"domain name system"},
	"vpc":               {"virtual private cloud"},
	"iam":               {"identity access management"},
	"s3":                {"amazon s3", "object storage"},
	"ec2":               {"amazon ec2", "virtual machine"},
	"lambda":            {"amazon lambda", "serverless function"},

	// ---- Security / Auth -----------------------------------------------------
	"auth":              {"authentication", "authorization"},
	"authn":             {"authentication"},
	"authz":             {"authorization"},
	"oauth":             {"open authorization"},
	"jwt":               {"json web token"},
	"sso":               {"single sign-on"},
	"saml":              {"security assertion markup language"},
	"mfa":               {"multi-factor authentication"},
	"2fa":               {"two-factor authentication"},
	"tls":               {"transport layer security", "ssl"},
	"ssl":               {"secure sockets layer", "tls"},
	"rbac":              {"role based access control"},
	"abac":              {"attribute based access control"},
	"pentest":           {"penetration testing"},
	"vulnerability":     {"security flaw", "cve"},
	"cve":               {"vulnerability", "common vulnerabilities"},
	"xss":               {"cross site scripting"},
	"csrf":              {"cross site request forgery"},
	"sqli":              {"sql injection"},
	"ddos":              {"distributed denial of service"},

	// ---- Monitoring / Observability ------------------------------------------
	"o11y":              {"observability"},
	"observability":     {"monitoring", "o11y"},
	"monitoring":        {"observability", "alerting"},
	"apm":               {"application performance monitoring"},
	"tracing":           {"distributed tracing"},
	"logging":           {"log management"},
	"metrics":           {"telemetry", "monitoring data"},
	"grafana":           {"monitoring dashboard"},
	"prometheus":        {"metrics collection"},
	"datadog":           {"monitoring platform"},
	"newrelic":          {"monitoring platform"},
	"sentry":            {"error tracking"},
	"opentelemetry":     {"otel", "observability framework"},
	"otel":              {"opentelemetry"},
	"sla":               {"service level agreement"},
	"slo":               {"service level objective"},
	"sli":               {"service level indicator"},
	"mttr":              {"mean time to recovery"},
	"mtbf":              {"mean time between failures"},

	// ---- Architecture / Design -----------------------------------------------
	"arch":              {"architecture"},
	"microservice":      {"microservices", "service oriented"},
	"microservices":     {"microservice"},
	"monolith":          {"monolithic architecture"},
	"ddd":               {"domain driven design"},
	"cqrs":              {"command query responsibility segregation"},
	"event sourcing":    {"event driven architecture"},
	"eda":               {"event driven architecture"},
	"saga":              {"distributed transaction"},
	"api gateway":       {"gateway", "reverse proxy"},
	"message queue":     {"mq", "broker"},
	"mq":                {"message queue", "broker"},
	"pub sub":           {"publish subscribe"},
	"pubsub":            {"publish subscribe"},
	"circuit breaker":   {"resilience pattern"},
	"rate limiting":     {"throttling"},
	"throttling":        {"rate limiting"},
	"caching":           {"cache"},
	"cache":             {"caching", "redis", "memcached"},
	"repo":              {"repository"},
	"repository":        {"repo"},

	// ---- Version control / Collaboration ------------------------------------
	"vcs":               {"version control"},
	"scm":               {"source control management"},
	"pr":                {"pull request"},
	"mr":                {"merge request"},
	"cr":                {"code review"},

	// ---- QA / Testing --------------------------------------------------------
	"qa":                {"quality assurance"},
	"qe":                {"quality engineering"},
	"tdd":               {"test driven development"},
	"bdd":               {"behavior driven development"},
	"atdd":              {"acceptance test driven development"},
	"unit test":         {"unit testing"},
	"integration test":  {"integration testing"},
	"e2e":               {"end to end testing"},
	"smoke test":        {"smoke testing"},
	"regression test":   {"regression testing"},
	"load test":         {"load testing", "performance testing"},
	"stress test":       {"stress testing"},
	"chaos":             {"chaos engineering"},
	"mocking":           {"mock", "stub", "test double"},
	"mock":              {"mocking", "stub"},
	"stub":              {"mock", "test double"},
	"fixture":           {"test data", "test fixture"},
	"coverage":          {"code coverage", "test coverage"},
	"assertion":         {"test assertion"},
	"jest":              {"javascript testing"},
	"pytest":            {"python testing"},
	"junit":             {"java testing"},
	"selenium":          {"browser automation", "ui testing"},
	"cypress":           {"e2e testing", "browser testing"},
	"playwright":        {"e2e testing", "browser testing"},
	"postman":           {"api testing"},
	"k6":               {"load testing"},
	"jmeter":            {"load testing"},
	"locust":            {"load testing"},
	"bug":               {"defect", "issue", "error"},
	"defect":            {"bug", "issue"},
	"flaky":             {"flaky test", "non-deterministic test"},

	// ---- Cost / Performance --------------------------------------------------
	"cost":              {"price", "pricing"},
	"price":             {"cost", "pricing"},
	"pricing":           {"cost", "price"},
	"latency":           {"response time", "p99"},
	"throughput":        {"requests per second", "rps"},
	"rps":               {"requests per second", "throughput"},
	"p99":               {"99th percentile", "latency"},
	"p95":               {"95th percentile", "latency"},
	"tps":               {"transactions per second"},
	"scalability":       {"scaling", "horizontal scaling"},
	"performance":       {"optimization", "speed"},

	// ---- General tech -------------------------------------------------------
	"gpu":               {"graphics processing unit"},
	"cpu":               {"processor"},
	"tpu":               {"tensor processing unit"},
	"memory":            {"ram"},
	"ram":               {"memory"},
	"disk":              {"storage"},
	"ssd":               {"solid state drive"},
	"os":                {"operating system"},
	"vm":                {"virtual machine"},
	"cli":               {"command line interface"},
	"gui":               {"graphical user interface"},
	"sdk":               {"software development kit"},
	"ide":               {"integrated development environment"},
	"open source":       {"oss", "opensource"},
	"oss":               {"open source"},
	"swe":               {"software engineer"},
	"dev":               {"developer", "development"},
	"prod":              {"production"},
	"staging":           {"pre-production"},
	"infra":             {"infrastructure"},
	"config":            {"configuration"},
	"env":               {"environment"},
	"debug":             {"debugging", "troubleshooting"},
	"refactor":          {"refactoring", "code cleanup"},
	"deprecate":         {"deprecated", "end of life"},
	"breaking change":   {"breaking", "api breaking"},
}

// buildFTSQuery converts a natural language query to FTS5 MATCH syntax.
// Words are unquoted so the porter stemmer applies (e.g. run/runs/running match).
// Prefix "tag:X" searches only the tags column.
// Each word is expanded using the DB-backed synonym cache (s.synonyms).
func (s *Store) buildFTSQuery(query string) string {
	s.mu.RLock()
	syns := s.synonyms
	s.mu.RUnlock()

	words := strings.Fields(query)
	if len(words) == 0 {
		return ""
	}

	seen := map[string]bool{}
	safe := make([]string, 0, len(words)*2)

	addTerm := func(term string) {
		if term == "" || seen[term] {
			return
		}
		seen[term] = true
		safe = append(safe, term)
	}

	for _, w := range words {
		if strings.HasPrefix(w, "tag:") {
			tag := cleanFTSWord(w[4:])
			if tag != "" {
				addTerm("tags:" + tag)
			}
			continue
		}
		clean := cleanFTSWord(w)
		if len(clean) < 2 {
			continue
		}
		addTerm(clean)

		// Expand from DB-backed synonym cache
		for _, syn := range syns[strings.ToLower(clean)] {
			synWords := strings.Fields(syn)
			if len(synWords) == 1 {
				if sc := cleanFTSWord(synWords[0]); len(sc) >= 2 {
					addTerm(sc)
				}
			} else {
				addTerm(`"` + syn + `"`)
			}
		}
	}

	if len(safe) == 0 {
		return ""
	}
	return strings.Join(safe, " OR ")
}

func cleanFTSWord(w string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(`"'():-*^{}[]`, r) {
			return -1
		}
		return r
	}, w)
}

// ---- Text processing helpers -----------------------------------------------

var stopWords = map[string]bool{
	"the": true, "a": true, "an": true, "and": true, "or": true,
	"but": true, "in": true, "on": true, "at": true, "to": true,
	"for": true, "of": true, "with": true, "by": true, "from": true,
	"is": true, "was": true, "are": true, "be": true, "been": true,
	"it": true, "this": true, "that": true, "as": true, "its": true,
	"we": true, "our": true, "not": true, "has": true, "have": true,
	"had": true, "do": true, "can": true, "will": true, "would": true,
	"if": true, "so": true, "up": true, "he": true, "she": true,
	"they": true, "his": true, "her": true, "their": true,
}

// tokenize splits text into lowercase stemmed tokens, removing stop words.
func tokenize(text string) []string {
	words := strings.Fields(strings.ToLower(text))
	tokens := make([]string, 0, len(words))
	for _, w := range words {
		clean := strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return r
			}
			return -1
		}, w)
		if len(clean) >= 3 && !stopWords[clean] {
			tokens = append(tokens, stem(clean))
		}
	}
	return tokens
}

// stem applies basic English suffix stripping so "running" and "runner"
// both reduce toward "run", improving TF-IDF and trigram match rates.
func stem(word string) string {
	type rule struct{ suffix, repl string }
	rules := []rule{
		{"ational", "ate"}, {"tional", "tion"}, {"ization", "ize"},
		{"fulness", "ful"}, {"ousness", "ous"}, {"iveness", "ive"},
		{"nesses", ""}, {"ments", "ment"}, {"ings", "ing"},
		{"tion", ""}, {"ness", ""}, {"ment", ""},
		{"ers", "er"}, {"ies", "y"}, {"ing", ""},
		{"ily", ""}, {"ied", ""}, {"ess", ""},
		{"ed", ""}, {"ly", ""}, {"er", ""},
	}
	for _, r := range rules {
		if strings.HasSuffix(word, r.suffix) && len(word)-len(r.suffix) >= 3 {
			return word[:len(word)-len(r.suffix)] + r.repl
		}
	}
	return word
}

// makeTrigrams returns all 3-rune substrings of a word.
// Unicode-safe (operates on rune slices, not bytes).
func makeTrigrams(word string) []string {
	runes := []rune(word)
	if len(runes) < 3 {
		return []string{word}
	}
	result := make([]string, 0, len(runes)-2)
	for i := 0; i <= len(runes)-3; i++ {
		result = append(result, string(runes[i:i+3]))
	}
	return result
}

// ---- Stats -----------------------------------------------------------------

func (s *Store) Stats() map[string]interface{} {
	stats := map[string]interface{}{}

	var total int
	s.db.QueryRow("SELECT COUNT(*) FROM memories").Scan(&total)
	stats["total_memories"] = total

	var today int
	s.db.QueryRow("SELECT COUNT(*) FROM memories WHERE date(created_at) = date('now')").Scan(&today)
	stats["added_today"] = today

	var runs int
	s.db.QueryRow("SELECT COUNT(*) FROM job_runs").Scan(&runs)
	stats["total_runs"] = runs

	return stats
}

func (s *Store) LogRun(jobName, url, status, errMsg string, saved int) {
	s.db.Exec(`
		INSERT INTO job_runs (job_name, url, status, saved, error)
		VALUES (?, ?, ?, ?, ?)
	`, jobName, url, status, saved, errMsg)
}

func (s *Store) UpdateJobState(name, status string) {
	s.db.Exec(`
		INSERT INTO scheduler_state (name, last_run, run_count, last_status)
		VALUES (?, CURRENT_TIMESTAMP, 1, ?)
		ON CONFLICT(name) DO UPDATE SET
			last_run    = CURRENT_TIMESTAMP,
			run_count   = run_count + 1,
			last_status = ?
	`, name, status, status)
}

func (s *Store) JobHistory(limit int) ([]JobRun, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`
		SELECT job_name, url, status, saved, error, ran_at
		FROM job_runs ORDER BY ran_at DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var runs []JobRun
	for rows.Next() {
		var r JobRun
		rows.Scan(&r.JobName, &r.URL, &r.Status, &r.Saved, &r.Error, &r.RanAt)
		runs = append(runs, r)
	}
	return runs, nil
}

// ---- Helpers ---------------------------------------------------------------

func hash(content string) string {
	h := sha256.Sum256([]byte(strings.TrimSpace(content)))
	return fmt.Sprintf("%x", h[:16])
}

// ---- Short-term Memory (Sessions) ------------------------------------------

func (s *Store) SaveSession(id, project, summary string, topics []string, ttlDays int) error {
	topicsJSON, _ := json.Marshal(topics)
	expiresAt := time.Now().AddDate(0, 0, ttlDays).Format(time.RFC3339)
	_, err := s.db.Exec(`
		INSERT INTO sessions (id, project, summary, topics, expires_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			summary    = excluded.summary,
			topics     = excluded.topics,
			expires_at = excluded.expires_at
	`, id, project, summary, string(topicsJSON), expiresAt)
	return err
}

func (s *Store) RecentSessions(project string, limit int) ([]Session, error) {
	if limit <= 0 {
		limit = 10
	}
	var rows *sql.Rows
	var err error
	if project != "" {
		rows, err = s.db.Query(`
			SELECT id, project, summary, topics, created_at, expires_at
			FROM sessions
			WHERE project = ? AND expires_at > CURRENT_TIMESTAMP
			ORDER BY created_at DESC LIMIT ?
		`, project, limit)
	} else {
		rows, err = s.db.Query(`
			SELECT id, project, summary, topics, created_at, expires_at
			FROM sessions
			WHERE expires_at > CURRENT_TIMESTAMP
			ORDER BY created_at DESC LIMIT ?
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanSessions(rows)
}

func (s *Store) PurgeExpiredSessions() error {
	_, err := s.db.Exec("DELETE FROM sessions WHERE expires_at <= CURRENT_TIMESTAMP")
	return err
}

func scanSessions(rows *sql.Rows) ([]Session, error) {
	var sessions []Session
	for rows.Next() {
		var sess Session
		var topicsJSON string
		if err := rows.Scan(&sess.ID, &sess.Project, &sess.Summary, &topicsJSON, &sess.CreatedAt, &sess.ExpiresAt); err != nil {
			continue
		}
		json.Unmarshal([]byte(topicsJSON), &sess.Topics)
		sessions = append(sessions, sess)
	}
	return sessions, rows.Err()
}

// ---- Episodic Memory -------------------------------------------------------

func (s *Store) LogEpisode(id, project, eventType, title, description string, entities []string) error {
	entitiesJSON, _ := json.Marshal(entities)
	_, err := s.db.Exec(`
		INSERT INTO episodes (id, project, event_type, title, description, entities)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO NOTHING
	`, id, project, eventType, title, description, string(entitiesJSON))
	return err
}

func (s *Store) RecallEpisodes(project, eventType, from, to string, limit int) ([]Episode, error) {
	if limit <= 0 {
		limit = 20
	}
	q := `SELECT id, event_type, title, description, entities, occurred_at, project FROM episodes WHERE 1=1`
	var args []interface{}
	if project != "" {
		q += " AND project = ?"
		args = append(args, project)
	}
	if eventType != "" {
		q += " AND event_type = ?"
		args = append(args, eventType)
	}
	if from != "" {
		q += " AND occurred_at >= ?"
		args = append(args, from)
	}
	if to != "" {
		q += " AND occurred_at <= ?"
		args = append(args, to)
	}
	q += " ORDER BY occurred_at DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEpisodes(rows)
}

func (s *Store) EpisodeTimeline(project string, days int) ([]Episode, error) {
	if days <= 0 {
		days = 30
	}
	var rows *sql.Rows
	var err error
	if project != "" {
		rows, err = s.db.Query(`
			SELECT id, event_type, title, description, entities, occurred_at, project
			FROM episodes
			WHERE project = ? AND occurred_at >= datetime('now', printf('-%d days', ?))
			ORDER BY occurred_at ASC
		`, project, days)
	} else {
		rows, err = s.db.Query(`
			SELECT id, event_type, title, description, entities, occurred_at, project
			FROM episodes
			WHERE occurred_at >= datetime('now', printf('-%d days', ?))
			ORDER BY occurred_at ASC
		`, days)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEpisodes(rows)
}

func scanEpisodes(rows *sql.Rows) ([]Episode, error) {
	var episodes []Episode
	for rows.Next() {
		var ep Episode
		var entitiesJSON string
		if err := rows.Scan(&ep.ID, &ep.EventType, &ep.Title, &ep.Description, &entitiesJSON, &ep.OccurredAt, &ep.Project); err != nil {
			continue
		}
		json.Unmarshal([]byte(entitiesJSON), &ep.Entities)
		episodes = append(episodes, ep)
	}
	return episodes, rows.Err()
}

// ---- Semantic Memory (Vector Embeddings) -----------------------------------

func (s *Store) HasEmbedding(memoryID string) (bool, error) {
	var count int
	err := s.db.QueryRow("SELECT COUNT(*) FROM embeddings WHERE memory_id = ?", memoryID).Scan(&count)
	return count > 0, err
}

func (s *Store) StoreEmbedding(memoryID string, vector []float64, model string) error {
	vecJSON, err := json.Marshal(vector)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`
		INSERT INTO embeddings (memory_id, vector, model)
		VALUES (?, ?, ?)
		ON CONFLICT(memory_id) DO UPDATE SET vector = excluded.vector, model = excluded.model
	`, memoryID, string(vecJSON), model)
	return err
}

func (s *Store) SearchVector(queryVec []float64, topK int) ([]Memory, error) {
	if topK <= 0 {
		topK = 5
	}
	rows, err := s.db.Query(`
		SELECT e.memory_id, e.vector, m.content, m.source, m.tags, m.created_at, m.times_hit, m.confidence_state, m.confidence_score
		FROM embeddings e
		JOIN memories m ON m.id = e.memory_id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type scored struct {
		mem   Memory
		score float64
	}
	var candidates []scored
	for rows.Next() {
		var memID, vecJSON, content, source, tags string
		var createdAt time.Time
		var timesHit int
		var confState string
		var confScore float64
		if err := rows.Scan(&memID, &vecJSON, &content, &source, &tags, &createdAt, &timesHit, &confState, &confScore); err != nil {
			continue
		}
		var vec []float64
		if err := json.Unmarshal([]byte(vecJSON), &vec); err != nil {
			continue
		}
		score := cosineSimilarity(queryVec, vec)
		candidates = append(candidates, scored{
			mem: Memory{
				ID: memID, Content: content, Source: source,
				Tags: tags, CreatedAt: createdAt, TimesHit: timesHit,
				ConfidenceState: confState, ConfidenceScore: confScore,
			},
			score: score,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	sort.Slice(candidates, func(i, j int) bool { return candidates[i].score > candidates[j].score })
	if topK > len(candidates) {
		topK = len(candidates)
	}
	results := make([]Memory, topK)
	for i, c := range candidates[:topK] {
		c.mem.Score = float32(c.score)
		results[i] = c.mem
	}
	return results, nil
}

// FindSimilarEmbedding returns the most similar existing embedding above threshold.
// excludeID is the calling memory's own ID so it doesn't match itself.
func (s *Store) FindSimilarEmbedding(excludeID string, vec []float64, threshold float64) (matchID string, matchVec []float64, found bool) {
	rows, err := s.db.Query(`SELECT memory_id, vector FROM embeddings WHERE memory_id != ?`, excludeID)
	if err != nil {
		return "", nil, false
	}
	defer rows.Close()

	bestScore := 0.0
	bestID := ""
	var bestVec []float64

	for rows.Next() {
		var memID, vecJSON string
		if err := rows.Scan(&memID, &vecJSON); err != nil {
			continue
		}
		var v []float64
		if err := json.Unmarshal([]byte(vecJSON), &v); err != nil {
			continue
		}
		if score := cosineSimilarity(vec, v); score > bestScore {
			bestScore = score
			bestID = memID
			bestVec = v
		}
	}

	if bestScore >= threshold {
		return bestID, bestVec, true
	}
	return "", nil, false
}

// MergeIntoExisting blends newVec into the existing memory's embedding using EMA,
// then deletes the duplicate (dropID) from all tables.
func (s *Store) MergeIntoExisting(keepID, dropID string, newVec []float64, alpha float64) error {
	// Load existing vector
	var vecJSON string
	if err := s.db.QueryRow(`SELECT vector FROM embeddings WHERE memory_id = ?`, keepID).Scan(&vecJSON); err != nil {
		return err
	}
	var oldVec []float64
	if err := json.Unmarshal([]byte(vecJSON), &oldVec); err != nil {
		return err
	}

	// EMA blend + L2 normalize
	merged := l2Normalize(emaBlend(oldVec, newVec, alpha))
	mergedJSON, err := json.Marshal(merged)
	if err != nil {
		return err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	tx.Exec(`UPDATE embeddings SET vector = ? WHERE memory_id = ?`, string(mergedJSON), keepID)
	tx.Exec(`DELETE FROM embeddings WHERE memory_id = ?`, dropID)
	tx.Exec(`DELETE FROM tfidf_index WHERE memory_id = ?`, dropID)
	tx.Exec(`DELETE FROM trigrams WHERE memory_id = ?`, dropID)
	tx.Exec(`DELETE FROM memories WHERE id = ?`, dropID)

	if err := tx.Commit(); err != nil {
		return err
	}
	s.bumpVersion()
	return nil
}

// l2Normalize returns a unit-length copy of v. Returns v unchanged if norm is zero.
func l2Normalize(v []float64) []float64 {
	var norm float64
	for _, x := range v {
		norm += x * x
	}
	norm = math.Sqrt(norm)
	if norm == 0 {
		return v
	}
	out := make([]float64, len(v))
	for i, x := range v {
		out[i] = x / norm
	}
	return out
}

// emaBlend returns alpha*old + (1-alpha)*new (before normalization).
func emaBlend(old, new []float64, alpha float64) []float64 {
	out := make([]float64, len(old))
	for i := range old {
		out[i] = alpha*old[i] + (1-alpha)*new[i]
	}
	return out
}

func cosineSimilarity(a, b []float64) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		dot += a[i] * b[i]
		normA += a[i] * a[i]
		normB += b[i] * b[i]
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

// ---- Phase 2: Consolidation ------------------------------------------------

// MemoriesForConsolidation returns unconsolidated memories older than minAgeDays
// that have vector embeddings — the input set for the consolidation worker.
func (s *Store) MemoriesForConsolidation(minAgeDays int) ([]MemoryWithVector, error) {
	rows, err := s.db.Query(`
		SELECT e.memory_id, e.vector, m.content, m.source, m.tags, m.created_at, m.times_hit, m.confidence_state, m.confidence_score
		FROM embeddings e
		JOIN memories m ON m.id = e.memory_id
		WHERE COALESCE(m.consolidated, 0) = 0
		  AND m.created_at < datetime('now', printf('-%d days', ?))
		ORDER BY m.created_at ASC
	`, minAgeDays)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []MemoryWithVector
	for rows.Next() {
		var mv MemoryWithVector
		var vecJSON string
		if err := rows.Scan(&mv.ID, &vecJSON, &mv.Content, &mv.Source, &mv.Tags, &mv.CreatedAt, &mv.TimesHit, &mv.ConfidenceState, &mv.ConfidenceScore); err != nil {
			continue
		}
		if err := json.Unmarshal([]byte(vecJSON), &mv.Vector); err != nil {
			continue
		}
		results = append(results, mv)
	}
	return results, rows.Err()
}

// MarkConsolidated marks memories as consolidated so they are excluded from
// future consolidation sweeps.
func (s *Store) MarkConsolidated(ids []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		tx.Exec(`UPDATE memories SET consolidated = 1 WHERE id = ?`, id)
	}
	return tx.Commit()
}

// SaveConsolidation records the consolidation event: which sources were merged
// into which summary memory.
func (s *Store) SaveConsolidation(id, summaryID string, sourceIDs []string, topic string) error {
	b, _ := json.Marshal(sourceIDs)
	_, err := s.db.Exec(
		`INSERT INTO consolidations (id, summary_id, source_ids, topic) VALUES (?, ?, ?, ?)`,
		id, summaryID, string(b), topic,
	)
	return err
}

// LogKnowledgeGap records a low-confidence recall query for proactive gap detection.
func (s *Store) LogKnowledgeGap(query string, maxScore float64) error {
	_, err := s.db.Exec(`INSERT INTO knowledge_gaps (query, max_score) VALUES (?, ?)`, query, maxScore)
	return err
}

// ListKnowledgeGaps returns recent low-confidence queries, newest first.
func (s *Store) ListKnowledgeGaps(limit int) ([]KnowledgeGap, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`
		SELECT id, query, max_score, queried_at FROM knowledge_gaps
		ORDER BY queried_at DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var gaps []KnowledgeGap
	for rows.Next() {
		var g KnowledgeGap
		if err := rows.Scan(&g.ID, &g.Query, &g.MaxScore, &g.QueriedAt); err != nil {
			continue
		}
		gaps = append(gaps, g)
	}
	return gaps, rows.Err()
}

// UpdateMemory replaces a memory's content and resets its consolidated flag.
// Caller is responsible for re-indexing via IndexMemory after this call.
func (s *Store) UpdateMemory(id, content string) error {
	h := hash(content)
	_, err := s.db.Exec(
		`UPDATE memories SET content = ?, content_hash = ?, consolidated = 0 WHERE id = ?`,
		content, h, id,
	)
	if err == nil {
		s.bumpVersion()
	}
	return err
}

// UpdateConfidence sets confidence state and score for a memory directly.
func (s *Store) UpdateConfidence(id, state string, score float64) error {
	_, err := s.db.Exec(
		`UPDATE memories SET confidence_state = ?, confidence_score = ? WHERE id = ?`,
		state, score, id,
	)
	if err == nil {
		s.bumpVersion()
	}
	return err
}

// ConfidenceSweep runs the nightly age-based state promotions:
//   - tentative → established  (hits ≥ EstablishedMinHits AND age ≥ EstablishedMinDays)
//   - established → authoritative (hits ≥ AuthoritativeMinHits AND age ≥ AuthoritativeMinDays)
//
// Returns the number of memories promoted.
func (s *Store) ConfidenceSweep(t confidence.Thresholds) (int, error) {
	promoted := 0

	// tentative → established
	res, err := s.db.Exec(`
		UPDATE memories
		SET confidence_state = ?, confidence_score = ?
		WHERE confidence_state = ?
		  AND times_hit >= ?
		  AND (julianday('now') - julianday(created_at)) >= ?
	`, confidence.StateEstablished, confidence.ScoreEstablished,
		confidence.StateTentative, t.EstablishedMinHits, t.EstablishedMinDays)
	if err == nil {
		n, _ := res.RowsAffected()
		promoted += int(n)
	}

	// established → authoritative
	res, err = s.db.Exec(`
		UPDATE memories
		SET confidence_state = ?, confidence_score = ?
		WHERE confidence_state = ?
		  AND times_hit >= ?
		  AND (julianday('now') - julianday(created_at)) >= ?
	`, confidence.StateAuthoritative, confidence.ScoreAuthoritative,
		confidence.StateEstablished, t.AuthoritativeMinHits, t.AuthoritativeMinDays)
	if err == nil {
		n, _ := res.RowsAffected()
		promoted += int(n)
	}

	return promoted, nil
}

// ---- Phase 3: Reconsolidation ----------------------------------------------

// SaveReconsolidation archives the current content of memoryID, then replaces it
// with newContent. The caller should re-index and re-embed after this call.
func (s *Store) SaveReconsolidation(memoryID, newContent, reason string) error {
	var oldContent string
	if err := s.db.QueryRow(`SELECT content FROM memories WHERE id = ?`, memoryID).Scan(&oldContent); err != nil {
		return fmt.Errorf("memory %s not found: %w", memoryID, err)
	}
	if _, err := s.db.Exec(
		`INSERT INTO reconsolidations (memory_id, old_content, new_content, reason) VALUES (?, ?, ?, ?)`,
		memoryID, oldContent, newContent, reason,
	); err != nil {
		return err
	}
	// The old memory is superseded — mark it deprecated so it is excluded from recall,
	// and close its validity interval (Phase 14) to record when it stopped being true.
	s.db.Exec(
		`UPDATE memories SET confidence_state = ?, confidence_score = ?, valid_until = CURRENT_TIMESTAMP WHERE id = ?`,
		confidence.StateDeprecated, confidence.ScoreDeprecated, memoryID,
	)
	return s.UpdateMemory(memoryID, newContent)
}

// ListReconsolidations returns recent reconsolidation events, newest first.
func (s *Store) ListReconsolidations(limit int) ([]Reconsolidation, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.db.Query(
		`SELECT id, memory_id, old_content, new_content, reason, created_at
		 FROM reconsolidations ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var results []Reconsolidation
	for rows.Next() {
		var r Reconsolidation
		if err := rows.Scan(&r.ID, &r.MemoryID, &r.OldContent, &r.NewContent, &r.Reason, &r.CreatedAt); err != nil {
			continue
		}
		results = append(results, r)
	}
	return results, nil
}

// RollbackReconsolidation restores a memory to its pre-reconsolidation content.
// Returns the memory ID and restored content so the caller can re-index.
func (s *Store) RollbackReconsolidation(id int64) (memoryID, restoredContent string, err error) {
	if err = s.db.QueryRow(
		`SELECT memory_id, old_content FROM reconsolidations WHERE id = ?`, id,
	).Scan(&memoryID, &restoredContent); err != nil {
		return "", "", fmt.Errorf("reconsolidation %d not found: %w", id, err)
	}
	return memoryID, restoredContent, s.UpdateMemory(memoryID, restoredContent)
}
