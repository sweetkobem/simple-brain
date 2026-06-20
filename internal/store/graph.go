package store

import (
	"database/sql"
	"strings"
	"time"
)

// ---- Phase 12: Knowledge Graph ---------------------------------------------

// Triple is an extracted (subject, relation, object) fact with entity kinds.
type Triple struct {
	Src     string `json:"src"`
	SrcKind string `json:"src_kind"`
	Rel     string `json:"rel"`
	Dst     string `json:"dst"`
	DstKind string `json:"dst_kind"`
}

// entityID normalizes an entity name into a stable key (lowercased, trimmed).
func entityID(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// SaveTriples upserts entities, links them to the asserting memory, and stores
// the relations with provenance (memory_id). Best-effort: malformed triples are skipped.
func (s *Store) SaveTriples(memoryID string, triples []Triple) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	upsertEntity := func(name, kind string) string {
		id := entityID(name)
		if id == "" {
			return ""
		}
		tx.Exec(`INSERT INTO kg_entities (id, name, kind) VALUES (?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET kind = CASE WHEN kg_entities.kind = '' THEN excluded.kind ELSE kg_entities.kind END`,
			id, name, kind)
		tx.Exec(`INSERT OR IGNORE INTO kg_entity_memories (entity_id, memory_id) VALUES (?, ?)`, id, memoryID)
		return id
	}

	for _, t := range triples {
		srcID := upsertEntity(t.Src, t.SrcKind)
		dstID := upsertEntity(t.Dst, t.DstKind)
		if srcID == "" || dstID == "" || srcID == dstID {
			continue
		}
		rel := strings.ToLower(strings.TrimSpace(t.Rel))
		if rel == "" {
			rel = "relates-to"
		}
		tx.Exec(`INSERT INTO kg_relations (src_id, dst_id, kind, memory_id, weight) VALUES (?, ?, ?, ?, 1.0)
			ON CONFLICT(src_id, dst_id, kind, memory_id) DO UPDATE SET weight = kg_relations.weight + 0.5`,
			srcID, dstID, rel, memoryID)
	}

	// Refresh mem_count for entities touched by this memory.
	tx.Exec(`UPDATE kg_entities SET mem_count = (
		SELECT COUNT(*) FROM kg_entity_memories WHERE entity_id = kg_entities.id
	) WHERE id IN (SELECT entity_id FROM kg_entity_memories WHERE memory_id = ?)`, memoryID)

	return tx.Commit()
}

// GraphNode and GraphEdge form a serializable snapshot of the knowledge graph.
type GraphNode struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	MemCount int    `json:"mem_count"`
}

type GraphEdge struct {
	Src    string  `json:"src"`
	Dst    string  `json:"dst"`
	Kind   string  `json:"kind"`
	Weight float64 `json:"weight"`
}

// GraphSnapshot returns the top entities (by mem_count) and the relations that
// connect them, for visualization. Provenance duplicates are collapsed by summing
// weight; edges with an endpoint outside the node set are omitted. limit caps nodes.
func (s *Store) GraphSnapshot(limit int) ([]GraphNode, []GraphEdge, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := s.db.Query(`SELECT id, name, kind, mem_count FROM kg_entities ORDER BY mem_count DESC, name LIMIT ?`, limit)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	nodes := []GraphNode{}
	inSet := map[string]bool{}
	for rows.Next() {
		var n GraphNode
		if err := rows.Scan(&n.ID, &n.Name, &n.Kind, &n.MemCount); err != nil {
			return nil, nil, err
		}
		nodes = append(nodes, n)
		inSet[n.ID] = true
	}
	edges := []GraphEdge{}
	erows, err := s.db.Query(`SELECT src_id, dst_id, kind, SUM(weight) FROM kg_relations GROUP BY src_id, dst_id, kind`)
	if err != nil {
		return nodes, edges, err
	}
	defer erows.Close()
	for erows.Next() {
		var e GraphEdge
		if err := erows.Scan(&e.Src, &e.Dst, &e.Kind, &e.Weight); err != nil {
			return nodes, edges, err
		}
		if inSet[e.Src] && inSet[e.Dst] {
			edges = append(edges, e)
		}
	}
	return nodes, edges, nil
}

// EntityIDsForMemories returns the distinct entity IDs mentioned by the given memories.
func (s *Store) EntityIDsForMemories(memIDs []string) []string {
	if len(memIDs) == 0 {
		return nil
	}
	q := `SELECT DISTINCT entity_id FROM kg_entity_memories WHERE memory_id IN (` + placeholders(len(memIDs)) + `)`
	return s.queryStrings(q, toAny(memIDs)...)
}

// FindEntityIDsByNames matches query tokens against known entity names.
// Returns entity IDs whose normalized name exactly equals one of the tokens.
func (s *Store) FindEntityIDsByNames(names []string) []string {
	ids := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, n := range names {
		id := entityID(n)
		if id == "" || seen[id] {
			continue
		}
		var exists string
		if err := s.db.QueryRow(`SELECT id FROM kg_entities WHERE id = ?`, id).Scan(&exists); err == nil {
			ids = append(ids, exists)
			seen[id] = true
		}
	}
	return ids
}

// ExpandGraph returns memory IDs reachable in one hop from the given entities:
// it follows relations to neighbouring entities, then collects the memories that
// mention those neighbours. Capped at limit memory IDs.
func (s *Store) ExpandGraph(entityIDs []string, limit int) []string {
	if len(entityIDs) == 0 {
		return nil
	}
	if limit <= 0 {
		limit = 5
	}
	ph := placeholders(len(entityIDs))
	args := toAny(entityIDs)

	// neighbouring entities (relations in either direction), ranked by weight
	neighbours := s.queryStrings(`
		SELECT dst_id FROM kg_relations WHERE src_id IN (`+ph+`)
		UNION
		SELECT src_id FROM kg_relations WHERE dst_id IN (`+ph+`)
	`, append(args, args...)...)
	if len(neighbours) == 0 {
		return nil
	}

	// memories mentioning those neighbours, most-connected first
	mq := `SELECT memory_id FROM kg_entity_memories WHERE entity_id IN (` + placeholders(len(neighbours)) + `)
		GROUP BY memory_id ORDER BY COUNT(*) DESC LIMIT ?`
	margs := append(toAny(neighbours), limit)
	return s.queryStrings(mq, margs...)
}

// ExpandGraphMultiHop returns memory IDs reachable within maxHops of the seed
// entities, following relations breadth-first (P23). Budgeted: it stops once
// `budget` memory IDs are collected, dedupes visited entities, and caps the final
// list at `limit`. maxHops <= 1 delegates to the single-hop ExpandGraph.
func (s *Store) ExpandGraphMultiHop(entityIDs []string, maxHops, limit, budget int) []string {
	if maxHops <= 1 {
		return s.ExpandGraph(entityIDs, limit)
	}
	if len(entityIDs) == 0 {
		return nil
	}
	if limit <= 0 {
		limit = 5
	}
	if budget <= 0 {
		budget = 50
	}

	seenEntity := make(map[string]bool, len(entityIDs))
	frontier := make([]string, 0, len(entityIDs))
	for _, e := range entityIDs {
		if !seenEntity[e] {
			seenEntity[e] = true
			frontier = append(frontier, e)
		}
	}

	memSet := map[string]bool{}
	var ordered []string

	for hop := 0; hop < maxHops && len(frontier) > 0 && len(ordered) < budget; hop++ {
		ph := placeholders(len(frontier))
		args := toAny(frontier)
		neighbours := s.queryStrings(`
			SELECT dst_id FROM kg_relations WHERE src_id IN (`+ph+`)
			UNION
			SELECT src_id FROM kg_relations WHERE dst_id IN (`+ph+`)
		`, append(args, args...)...)

		next := neighbours[:0]
		for _, n := range neighbours {
			if !seenEntity[n] {
				seenEntity[n] = true
				next = append(next, n)
			}
		}
		if len(next) == 0 {
			break
		}

		mems := s.queryStrings(
			`SELECT memory_id FROM kg_entity_memories WHERE entity_id IN (`+placeholders(len(next))+`)
			GROUP BY memory_id ORDER BY COUNT(*) DESC LIMIT ?`,
			append(toAny(next), budget)...)
		for _, id := range mems {
			if !memSet[id] {
				memSet[id] = true
				ordered = append(ordered, id)
				if len(ordered) >= budget {
					break
				}
			}
		}
		frontier = next
	}

	if len(ordered) > limit {
		return ordered[:limit]
	}
	return ordered
}

// MemoriesByIDs fetches full memories for the given IDs (order not guaranteed).
func (s *Store) MemoriesByIDs(ids []string) ([]Memory, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`
		SELECT id, content, source, tags, created_at, times_hit, confidence_state, confidence_score
		FROM memories WHERE id IN (`+placeholders(len(ids))+`)`, toAny(ids)...)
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

// ---- Phase 16/14: per-memory ranking metadata ------------------------------

// MemoryMeta carries the trust tier and validity window for ranking decisions.
type MemoryMeta struct {
	SourceTier string
	ValidFrom  sql.NullTime
	ValidUntil sql.NullTime
}

// GetMemoryMeta batch-fetches source_tier and validity columns for the given IDs.
func (s *Store) GetMemoryMeta(ids []string) map[string]MemoryMeta {
	out := map[string]MemoryMeta{}
	if len(ids) == 0 {
		return out
	}
	rows, err := s.db.Query(`SELECT id, source_tier, valid_from, valid_until
		FROM memories WHERE id IN (`+placeholders(len(ids))+`)`, toAny(ids)...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var meta MemoryMeta
		if err := rows.Scan(&id, &meta.SourceTier, &meta.ValidFrom, &meta.ValidUntil); err != nil {
			continue
		}
		out[id] = meta
	}
	return out
}

// validAt reports whether a memory's validity window [valid_from, valid_until)
// contains the instant t. Missing bounds are treated as open.
func validAt(md MemoryMeta, t time.Time) bool {
	if md.ValidFrom.Valid && md.ValidFrom.Time.After(t) {
		return false // not yet created
	}
	if md.ValidUntil.Valid && !md.ValidUntil.Time.After(t) {
		return false // expired at or before t
	}
	return true
}

// SetSourceTier sets the trust tier for a memory.
func (s *Store) SetSourceTier(id, tier string) error {
	_, err := s.db.Exec(`UPDATE memories SET source_tier = ? WHERE id = ?`, tier, id)
	return err
}

// MarkValidUntilNow closes a memory's validity interval at the current time —
// called when a fact is superseded so the brain records when it stopped being true.
func (s *Store) MarkValidUntilNow(id string) error {
	_, err := s.db.Exec(`UPDATE memories SET valid_until = CURRENT_TIMESTAMP WHERE id = ? AND valid_until IS NULL`, id)
	return err
}

// ---- Phase 15: Consistency auditor -----------------------------------------

// Conflict records a detected contradiction between two memories, pending review.
type Conflict struct {
	ID        int64     `json:"id"`
	MemoryA   string    `json:"memory_a"`
	MemoryB   string    `json:"memory_b"`
	Reason    string    `json:"reason"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

// CandidateConflictPairs returns memory-ID pairs that share at least one entity —
// the candidate set the auditor checks for contradictions. Capped at limit pairs.
func (s *Store) CandidateConflictPairs(limit int) [][2]string {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(`
		SELECT a.memory_id, b.memory_id
		FROM kg_entity_memories a
		JOIN kg_entity_memories b ON a.entity_id = b.entity_id AND a.memory_id < b.memory_id
		GROUP BY a.memory_id, b.memory_id
		LIMIT ?`, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var pairs [][2]string
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			continue
		}
		pairs = append(pairs, [2]string{a, b})
	}
	return pairs
}

// ConflictExists reports whether a conflict between two memories is already recorded.
func (s *Store) ConflictExists(a, b string) bool {
	var id int64
	err := s.db.QueryRow(`SELECT id FROM conflicts WHERE memory_a = ? AND memory_b = ?`, a, b).Scan(&id)
	return err == nil
}

// SaveConflict records a detected contradiction.
func (s *Store) SaveConflict(a, b, reason string) error {
	_, err := s.db.Exec(`INSERT INTO conflicts (memory_a, memory_b, reason) VALUES (?, ?, ?)`, a, b, reason)
	return err
}

// ListConflicts returns open conflicts, newest first.
func (s *Store) ListConflicts(limit int) ([]Conflict, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT id, memory_a, memory_b, reason, status, created_at
		FROM conflicts WHERE status = 'open' ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Conflict
	for rows.Next() {
		var c Conflict
		if err := rows.Scan(&c.ID, &c.MemoryA, &c.MemoryB, &c.Reason, &c.Status, &c.CreatedAt); err != nil {
			continue
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---- small query helpers ---------------------------------------------------

func (s *Store) queryStrings(query string, args ...any) []string {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			continue
		}
		out = append(out, v)
	}
	return out
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}
