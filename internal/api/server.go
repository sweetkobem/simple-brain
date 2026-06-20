package api

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"brain/internal/config"
	"brain/internal/scheduler"
	"brain/internal/store"
)

//go:embed brain-ui.html
var uiHTML []byte

type Server struct {
	cfg   *config.Config
	store *store.Store
	sched *scheduler.Scheduler
	mux   *http.ServeMux
}

func New(cfg *config.Config, st *store.Store, sched *scheduler.Scheduler) *Server {
	s := &Server{cfg: cfg, store: st, sched: sched, mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /health", s.health)
	s.mux.HandleFunc("GET /stats", s.stats)
	s.mux.HandleFunc("GET /recall", s.recall)
	s.mux.HandleFunc("POST /remember", s.remember)
	s.mux.HandleFunc("POST /ingest", s.ingest)
	s.mux.HandleFunc("DELETE /forget", s.forget)
	s.mux.HandleFunc("GET /jobs", s.listJobs)
	s.mux.HandleFunc("POST /jobs/trigger", s.triggerJob)
	s.mux.HandleFunc("GET /history", s.history)
	s.mux.HandleFunc("GET /synonyms", s.listSynonyms)
	s.mux.HandleFunc("POST /synonyms", s.addSynonym)
	s.mux.HandleFunc("DELETE /synonyms", s.removeSynonym)
	s.mux.HandleFunc("GET /sessions", s.recentSessions)
	s.mux.HandleFunc("POST /sessions", s.saveSession)
	s.mux.HandleFunc("GET /episodes", s.recallEpisodes)
	s.mux.HandleFunc("POST /episodes", s.logEpisode)
	s.mux.HandleFunc("GET /episodes/timeline", s.episodeTimeline)
	s.mux.HandleFunc("GET /memories", s.listMemories)
	s.mux.HandleFunc("GET /ui", s.serveUI)
	s.mux.HandleFunc("GET /ui/", s.serveUI)
	s.mux.HandleFunc("POST /consolidate/trigger", s.triggerConsolidation)
	s.mux.HandleFunc("GET /gaps", s.listGaps)
	s.mux.HandleFunc("PATCH /memories", s.updateMemory)
	s.mux.HandleFunc("GET /reconsolidations", s.listReconsolidations)
	s.mux.HandleFunc("POST /reconsolidations/rollback", s.rollbackReconsolidation)
	s.mux.HandleFunc("GET /conflicts", s.listConflicts)
	s.mux.HandleFunc("POST /mark-used", s.markUsed)
	s.mux.HandleFunc("GET /index", s.brainIndex)
	s.mux.HandleFunc("GET /skills", s.listSkills)
	s.mux.HandleFunc("GET /graph", s.graph)
	return s
}

func (s *Server) Start() error {
	addr := fmt.Sprintf(":%d", s.cfg.Server.Port)
	log.Printf("🌐 API listening on http://localhost%s", addr)
	log.Printf("   UI:     http://localhost%s/ui", addr)
	return http.ListenAndServe(addr, corsMiddleware(s.mux))
}

func (s *Server) listMemories(w http.ResponseWriter, r *http.Request) {
	memories, err := s.store.AllMemories()
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	total := len(memories)
	// newest first
	for i, j := 0, len(memories)-1; i < j; i, j = i+1, j-1 {
		memories[i], memories[j] = memories[j], memories[i]
	}
	if offset >= total {
		ok(w, map[string]interface{}{"total": total, "memories": []struct{}{}})
		return
	}
	end := offset + limit
	if end > total {
		end = total
	}
	ok(w, map[string]interface{}{"total": total, "memories": memories[offset:end]})
}

func (s *Server) serveUI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(uiHTML)
}

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func ok(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	st := s.store.Stats()
	ok(w, map[string]interface{}{
		"status":   "ok",
		"search":   config.SearchLabel(s.cfg.Vector.Enabled),
		"memories": st["total_memories"],
	})
}

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	stats := s.store.Stats()
	stats["search"] = config.SearchLabel(s.cfg.Vector.Enabled)
	if tokens := s.sched.TokenSummary(); tokens != nil {
		stats["tokens"] = tokens
	}
	ok(w, stats)
}

func (s *Server) recall(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if q == "" {
		fail(w, "missing ?q=", 400)
		return
	}
	topK, _ := strconv.Atoi(r.URL.Query().Get("top_k"))
	// Phase 14: optional historical query — ?as_of=2026-04-01 or RFC3339.
	var asOf time.Time
	if v := r.URL.Query().Get("as_of"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			asOf = t
		} else if t, err := time.Parse("2006-01-02", v); err == nil {
			asOf = t
		}
	}
	result, err := s.sched.RecallWithState(q, topK, asOf)
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	if result.Memories == nil {
		result.Memories = []store.Memory{}
	}
	ok(w, result)
}

func (s *Server) remember(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Content string   `json:"content"`
		Source  string   `json:"source"`
		Tags    []string `json:"tags"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Content == "" {
		fail(w, "content is required", 400)
		return
	}
	id, err := s.sched.Remember(req.Content, req.Source, req.Tags)
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	ok(w, map[string]string{"id": id})
}

func (s *Server) ingest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL   string   `json:"url"`
		Depth int      `json:"depth"`
		Tags  []string `json:"tags"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.URL == "" {
		fail(w, "url is required", 400)
		return
	}
	saved, err := s.sched.IngestURL(req.URL, req.Depth, req.Tags)
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	ok(w, map[string]interface{}{"url": req.URL, "saved": saved})
}

func (s *Server) forget(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		fail(w, "missing ?id=", 400)
		return
	}
	s.sched.Forget(id)
	ok(w, map[string]string{"deleted": id})
}

func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) {
	jobs := s.sched.ListJobs()
	if jobs == nil {
		jobs = []map[string]interface{}{}
	}
	ok(w, jobs)
}

func (s *Server) triggerJob(w http.ResponseWriter, r *http.Request) {
	var req struct{ Name string `json:"name"` }
	json.NewDecoder(r.Body).Decode(&req)
	if req.Name == "" {
		// also accept ?name= query param
		req.Name = r.URL.Query().Get("name")
	}
	if err := s.sched.TriggerJob(req.Name); err != nil {
		fail(w, err.Error(), 404)
		return
	}
	ok(w, map[string]string{"triggered": req.Name})
}

func (s *Server) listSynonyms(w http.ResponseWriter, r *http.Request) {
	ok(w, s.store.ListSynonyms())
}

func (s *Server) addSynonym(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Term  string `json:"term"`
		Alias string `json:"alias"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Term == "" || req.Alias == "" {
		fail(w, "term and alias are required", 400)
		return
	}
	if err := s.store.AddSynonym(req.Term, req.Alias); err != nil {
		fail(w, err.Error(), 500)
		return
	}
	ok(w, map[string]string{"term": req.Term, "alias": req.Alias})
}

func (s *Server) removeSynonym(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Term  string `json:"term"`
		Alias string `json:"alias"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Term == "" || req.Alias == "" {
		fail(w, "term and alias are required", 400)
		return
	}
	if err := s.store.RemoveSynonym(req.Term, req.Alias); err != nil {
		fail(w, err.Error(), 500)
		return
	}
	ok(w, map[string]string{"removed": req.Term, "alias": req.Alias})
}

func (s *Server) recentSessions(w http.ResponseWriter, r *http.Request) {
	project := r.URL.Query().Get("project")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	sessions, err := s.sched.RecentSessions(project, limit)
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	if sessions == nil {
		ok(w, []struct{}{})
		return
	}
	ok(w, sessions)
}

func (s *Server) saveSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID      string   `json:"id"`
		Project string   `json:"project"`
		Summary string   `json:"summary"`
		Topics  []string `json:"topics"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Summary == "" {
		fail(w, "summary is required", 400)
		return
	}
	id, err := s.sched.SaveSession(req.ID, req.Project, req.Summary, req.Topics)
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	ok(w, map[string]string{"id": id})
}

func (s *Server) recallEpisodes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	episodes, err := s.sched.RecallEpisodes(q.Get("project"), q.Get("type"), q.Get("from"), q.Get("to"), limit)
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	if episodes == nil {
		ok(w, []struct{}{})
		return
	}
	ok(w, episodes)
}

func (s *Server) logEpisode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Project     string   `json:"project"`
		EventType   string   `json:"event_type"`
		Title       string   `json:"title"`
		Description string   `json:"description"`
		Entities    []string `json:"entities"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Title == "" || req.EventType == "" {
		fail(w, "event_type and title are required", 400)
		return
	}
	id, err := s.sched.LogEpisode(req.Project, req.EventType, req.Title, req.Description, req.Entities)
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	ok(w, map[string]string{"id": id})
}

func (s *Server) episodeTimeline(w http.ResponseWriter, r *http.Request) {
	project := r.URL.Query().Get("project")
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	episodes, err := s.sched.EpisodeTimeline(project, days)
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	if episodes == nil {
		ok(w, []struct{}{})
		return
	}
	ok(w, episodes)
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	history, err := s.store.JobHistory(limit)
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	if history == nil {
		ok(w, []string{})
		return
	}
	ok(w, history)
}

// ---- Phase 2: Consolidation & Gaps -----------------------------------------

func (s *Server) triggerConsolidation(w http.ResponseWriter, r *http.Request) {
	n, err := s.sched.TriggerConsolidation(r.Context())
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	ok(w, map[string]interface{}{"clusters_consolidated": n})
}

func (s *Server) listGaps(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	gaps, err := s.sched.ListGaps(limit)
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	if gaps == nil {
		gaps = []store.KnowledgeGap{}
	}
	ok(w, gaps)
}

func (s *Server) updateMemory(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID      string `json:"id"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" || req.Content == "" {
		fail(w, "id and content are required", 400)
		return
	}
	if err := s.sched.UpdateMemory(req.ID, req.Content); err != nil {
		fail(w, err.Error(), 500)
		return
	}
	ok(w, map[string]string{"updated": req.ID})
}

func (s *Server) listReconsolidations(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := s.sched.ListReconsolidations(limit)
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	if items == nil {
		ok(w, []struct{}{})
		return
	}
	ok(w, items)
}

// ---- Phase 15: Consistency auditor -----------------------------------------

func (s *Server) listConflicts(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := s.sched.ListConflicts(limit)
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	if items == nil {
		ok(w, []struct{}{})
		return
	}
	ok(w, items)
}

// markUsed records explicit usefulness for memory IDs (P24).
func (s *Server) markUsed(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.IDs) == 0 {
		fail(w, "ids is required", 400)
		return
	}
	ok(w, map[string]int{"marked": s.sched.MarkUsed(req.IDs)})
}

// brainIndex returns the self-describing L1 index (P25).
func (s *Server) brainIndex(w http.ResponseWriter, r *http.Request) {
	ok(w, map[string]string{"index": s.sched.BuildIndex()})
}

// graph returns a snapshot of the knowledge graph (entities + relations) for the UI.
func (s *Server) graph(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	nodes, edges, err := s.store.GraphSnapshot(limit)
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	ok(w, map[string]interface{}{"nodes": nodes, "edges": edges})
}

// listSkills returns stored skill memories (P26).
func (s *Server) listSkills(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	skills := s.sched.ListSkills(limit)
	if skills == nil {
		ok(w, []struct{}{})
		return
	}
	ok(w, skills)
}

func (s *Server) rollbackReconsolidation(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == 0 {
		fail(w, "id is required", 400)
		return
	}
	if err := s.sched.RollbackReconsolidation(req.ID); err != nil {
		fail(w, err.Error(), 500)
		return
	}
	ok(w, map[string]interface{}{"rolled_back": req.ID})
}

