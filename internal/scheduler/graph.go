package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"sort"
	"strings"

	"brain/internal/auditor"
	"brain/internal/store"
)

// relationalTriggers are query cues that warrant one-hop graph expansion.
var relationalTriggers = []string{
	"affect", "impact", "depend", "related", "relationship", "because",
	"caused", "cause of", "connect", "linked", "between", "lead to", "due to",
}

// isRelationalQuery reports whether a query is asking about connections between
// things (multi-hop), as opposed to a plain lookup.
func isRelationalQuery(query string) bool {
	q := strings.ToLower(query)
	for _, t := range relationalTriggers {
		if strings.Contains(q, t) {
			return true
		}
	}
	return false
}

// expandWithGraph augments relational-query results with memories reachable in
// one hop through the knowledge graph (Phase 12). It appends connected memories
// beyond the seed set, capped by kg.expand_limit. No-op when KG is disabled or
// the query is not relational.
func (s *Scheduler) expandWithGraph(query string, results []store.Memory) []store.Memory {
	if !s.kgCfg.Enabled || len(results) == 0 || !isRelationalQuery(query) {
		return results
	}

	present := map[string]bool{}
	seedIDs := make([]string, 0, 3)
	for i, m := range results {
		present[m.ID] = true
		if i < 3 {
			seedIDs = append(seedIDs, m.ID)
		}
	}

	// Seed entities come from the top results plus any query tokens that name a
	// known entity.
	entities := s.store.EntityIDsForMemories(seedIDs)
	entities = append(entities, s.store.FindEntityIDsByNames(queryTokens(query))...)
	if len(entities) == 0 {
		return results
	}

	// P23: traverse up to MaxHops (budgeted). MaxHops<=1 is the original one-hop path.
	expandedIDs := s.store.ExpandGraphMultiHop(entities, s.kgCfg.MaxHops, s.kgCfg.ExpandLimit, s.kgCfg.ExpandBudget)
	fresh := expandedIDs[:0]
	for _, id := range expandedIDs {
		if !present[id] {
			fresh = append(fresh, id)
		}
	}
	if len(fresh) == 0 {
		return results
	}

	mems, err := s.store.MemoriesByIDs(fresh)
	if err != nil || len(mems) == 0 {
		return results
	}
	log.Printf("  🕸️  KG expansion: +%d connected memories", len(mems))
	return append(results, mems...)
}

// queryTokens returns lowercased query words of length ≥ 3.
func queryTokens(query string) []string {
	var out []string
	for _, w := range strings.Fields(query) {
		w = strings.ToLower(strings.Trim(w, ".,!?;:\"'()"))
		if len(w) >= 3 {
			out = append(out, w)
		}
	}
	return out
}

// extractAndSaveTriples calls the LLM to pull entity-relationship triples from
// content and persists them to the knowledge graph (Phase 12). Fire-and-forget.
func (s *Scheduler) extractAndSaveTriples(memoryID, content string) {
	if len(strings.TrimSpace(content)) < s.kgCfg.MinContentLen {
		return
	}

	prompt := fmt.Sprintf(`/no_think
Extract up to 5 entity-relationship triples from the text below.
Return a JSON array only — no explanation, no markdown:
[{"src":"entity A","src_kind":"table|service|tool|bug|decision|person|concept","rel":"uses|depends-on|caused-by|part-of|relates-to","dst":"entity B","dst_kind":"table|service|tool|bug|decision|person|concept"}]
Only concrete, named entities. If none, return [].

Text: %s`, content[:min(len(content), 1500)])

	body, _ := json.Marshal(map[string]interface{}{
		"model":   s.kgCfg.Model,
		"prompt":  prompt,
		"stream":  false,
		"options": map[string]interface{}{"temperature": 0},
	})
	resp, err := s.llmHTTP.Post(s.kgCfg.OllamaURL+"/api/generate", "application/json", bytes.NewReader(body))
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

	raw := ollamaResp.Response
	start := strings.Index(raw, "[")
	end := strings.LastIndex(raw, "]")
	if start == -1 || end == -1 || end <= start {
		return
	}
	var triples []store.Triple
	if err := json.Unmarshal([]byte(raw[start:end+1]), &triples); err != nil {
		return
	}
	if len(triples) == 0 {
		return
	}
	if err := s.store.SaveTriples(memoryID, triples); err == nil {
		log.Printf("  🕸️  KG: extracted %d triples from [%s]", len(triples), memoryID[:8])
	}
}

// rerankResults reorders candidates by LLM-judged relevance to the query in a
// single listwise call (Phase 13). On any error it returns the input unchanged.
func (s *Scheduler) rerankResults(query string, mems []store.Memory) []store.Memory {
	var sb strings.Builder
	for i, m := range mems {
		c := m.Content
		if len(c) > 300 {
			c = c[:300]
		}
		fmt.Fprintf(&sb, "[%d] %s\n", i+1, c)
	}

	prompt := fmt.Sprintf(`/no_think
Rate how well each numbered passage answers the query, from 0.0 (irrelevant) to 1.0 (directly answers it).
Return a JSON array only, no markdown: [{"i":1,"s":0.0}, ...]

Query: %s

Passages:
%s`, query, sb.String())

	body, _ := json.Marshal(map[string]interface{}{
		"model":   s.rerankCfg.Model,
		"prompt":  prompt,
		"stream":  false,
		"options": map[string]interface{}{"temperature": 0},
	})
	resp, err := s.llmHTTP.Post(s.rerankCfg.OllamaURL+"/api/generate", "application/json", bytes.NewReader(body))
	if err != nil {
		return mems
	}
	defer resp.Body.Close()

	var ollamaResp struct {
		Response string `json:"response"`
	}
	data, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(data, &ollamaResp); err != nil {
		return mems
	}

	raw := ollamaResp.Response
	start := strings.Index(raw, "[")
	end := strings.LastIndex(raw, "]")
	if start == -1 || end == -1 || end <= start {
		return mems
	}
	var scores []struct {
		I int     `json:"i"`
		S float64 `json:"s"`
	}
	if err := json.Unmarshal([]byte(raw[start:end+1]), &scores); err != nil || len(scores) == 0 {
		return mems
	}

	// Map 1-based index → rerank score; unscored passages keep a low default so
	// they sink below scored ones but retain their original relative order.
	scoreOf := make([]float64, len(mems))
	for i := range scoreOf {
		scoreOf[i] = -1
	}
	for _, sc := range scores {
		if sc.I >= 1 && sc.I <= len(mems) {
			scoreOf[sc.I-1] = sc.S
		}
	}

	idx := make([]int, len(mems))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return scoreOf[idx[a]] > scoreOf[idx[b]] })

	out := make([]store.Memory, len(mems))
	for i, j := range idx {
		out[i] = mems[j]
	}
	return out
}

// ---- Phase 15: Consistency auditor surface ---------------------------------

// ListConflicts returns open contradiction records for review.
func (s *Scheduler) ListConflicts(limit int) ([]store.Conflict, error) {
	return s.store.ListConflicts(limit)
}

// TriggerAudit runs the consistency auditor once synchronously.
func (s *Scheduler) TriggerAudit(ctx context.Context) (int, error) {
	if s.auditor == nil {
		s.auditor = auditor.New(s.auditorCfg, s.store)
	}
	return s.auditor.RunOnce(ctx)
}
