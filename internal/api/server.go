package api

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"

	"brain/internal/config"
	"brain/internal/scheduler"
	"brain/internal/store"
)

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
	return s
}

func (s *Server) Start() error {
	addr := fmt.Sprintf(":%d", s.cfg.Server.Port)
	log.Printf("🌐 API listening on http://localhost%s", addr)
	return http.ListenAndServe(addr, s.mux)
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
		"search":   "BM25 + SQLite FTS5",
		"memories": st["total_memories"],
	})
}

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	ok(w, s.store.Stats())
}

func (s *Server) recall(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if q == "" {
		fail(w, "missing ?q=", 400)
		return
	}
	topK, _ := strconv.Atoi(r.URL.Query().Get("top_k"))
	results, err := s.sched.Recall(q, topK)
	if err != nil {
		fail(w, err.Error(), 500)
		return
	}
	if results == nil {
		results = []store.Memory{}
	}
	ok(w, results)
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

