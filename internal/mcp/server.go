package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"brain/internal/config"
)

type Server struct {
	cfg  *config.Config
	api  string
	http *http.Client
}

func New(cfg *config.Config) *Server {
	return &Server{
		cfg:  cfg,
		api:  fmt.Sprintf("http://localhost:%d", cfg.Server.Port),
		http: &http.Client{Timeout: 120 * time.Second},
	}
}

func (s *Server) Start() error {
	srv := server.NewMCPServer(s.cfg.Server.Name, "1.0.0",
		server.WithToolCapabilities(true),
	)

	srv.AddTool(mcp.NewTool("recall",
		mcp.WithDescription("Search brain memory. Call this FIRST before answering any question."),
		mcp.WithString("query", mcp.Required(), mcp.Description("What to search for")),
		mcp.WithNumber("top_k", mcp.Description("Number of results (default 5)")),
	), s.recall)

	srv.AddTool(mcp.NewTool("remember",
		mcp.WithDescription("Save new information to brain memory."),
		mcp.WithString("content", mcp.Required(), mcp.Description("What to remember")),
		mcp.WithString("source", mcp.Description("Where this came from (URL or description)")),
		mcp.WithArray("tags", mcp.Description("Tags like [\"golang\", \"docs\"]")),
	), s.remember)

	srv.AddTool(mcp.NewTool("ingest_url",
		mcp.WithDescription("Crawl a URL or RSS feed and learn from it right now."),
		mcp.WithString("url", mcp.Required(), mcp.Description("URL to crawl")),
		mcp.WithNumber("depth", mcp.Description("Crawl depth: 1=just this page, 2=follow links")),
		mcp.WithArray("tags", mcp.Description("Tags to apply")),
	), s.ingestURL)

	srv.AddTool(mcp.NewTool("forget",
		mcp.WithDescription("Delete a memory by ID (from recall results)."),
		mcp.WithString("id", mcp.Required(), mcp.Description("Memory ID to delete")),
	), s.forget)

	srv.AddTool(mcp.NewTool("mark_used",
		mcp.WithDescription("Mark recalled memories as actually used in your answer, boosting their future ranking. Pass the IDs (from recall results) you relied on."),
		mcp.WithArray("ids", mcp.Required(), mcp.Description("Memory IDs that were used")),
	), s.markUsed)

	srv.AddTool(mcp.NewTool("brain_index",
		mcp.WithDescription("Self-describing map of what the brain knows: top topics, available skills, and red-line rules. Cheap (<1k tokens). Call at session start to discover what's knowable before recall()."),
	), s.brainIndex)

	srv.AddTool(mcp.NewTool("list_skills",
		mcp.WithDescription("List stored skills/SOPs (procedures with trigger keywords + pitfalls). Save one with remember(..., tags=[\"skill\"])."),
		mcp.WithNumber("limit", mcp.Description("Max skills to return (default 25)")),
	), s.listSkills)

	srv.AddTool(mcp.NewTool("brain_status",
		mcp.WithDescription("Show memory count and brain health."),
	), s.status)

	srv.AddTool(mcp.NewTool("list_jobs",
		mcp.WithDescription("Show all scheduler jobs and their next run times."),
	), s.listJobs)

	srv.AddTool(mcp.NewTool("trigger_job",
		mcp.WithDescription("Manually run a scheduler job right now."),
		mcp.WithString("name", mcp.Required(), mcp.Description("Job name from list_jobs")),
	), s.triggerJob)

	srv.AddTool(mcp.NewTool("history",
		mcp.WithDescription("Show recent ingestion run history."),
		mcp.WithNumber("limit", mcp.Description("How many runs to show (default 20)")),
	), s.history)

	srv.AddTool(mcp.NewTool("list_synonyms",
		mcp.WithDescription("Show all search synonyms. Searching a term also finds its aliases."),
	), s.listSynonyms)

	srv.AddTool(mcp.NewTool("add_synonym",
		mcp.WithDescription("Add a search synonym so that searching 'term' also matches 'alias' content. Persisted in DB — survives restarts."),
		mcp.WithString("term", mcp.Required(), mcp.Description("The word to expand (e.g. 'llm')")),
		mcp.WithString("alias", mcp.Required(), mcp.Description("The alternative word or phrase (e.g. 'language model')")),
	), s.addSynonym)

	srv.AddTool(mcp.NewTool("remove_synonym",
		mcp.WithDescription("Remove a synonym pair from brain search."),
		mcp.WithString("term", mcp.Required(), mcp.Description("The term to remove from")),
		mcp.WithString("alias", mcp.Required(), mcp.Description("The alias to remove")),
	), s.removeSynonym)

	srv.AddTool(mcp.NewTool("save_session",
		mcp.WithDescription("Save a short-term session summary (expires after TTL days). Call at session end to persist context for next session."),
		mcp.WithString("summary", mcp.Required(), mcp.Description("What happened this session")),
		mcp.WithString("project", mcp.Description("Project name for filtering")),
		mcp.WithArray("topics", mcp.Description("Key topics covered, e.g. [\"clickhouse\", \"daily_customer\"]")),
	), s.saveSession)

	srv.AddTool(mcp.NewTool("recent_sessions",
		mcp.WithDescription("Recall recent session summaries (short-term memory). Use at session start to re-establish context."),
		mcp.WithString("project", mcp.Description("Filter by project name")),
		mcp.WithNumber("limit", mcp.Description("Number of sessions to return (default 5)")),
	), s.recentSessions)

	srv.AddTool(mcp.NewTool("log_episode",
		mcp.WithDescription("Record a significant event to episodic memory: decisions, bugs found, discoveries, meetings, architecture choices."),
		mcp.WithString("event_type", mcp.Required(), mcp.Description("Type: decision | bug | discovery | meeting | architecture | lesson")),
		mcp.WithString("title", mcp.Required(), mcp.Description("Short title of the event")),
		mcp.WithString("description", mcp.Description("Detailed description")),
		mcp.WithString("project", mcp.Description("Project this belongs to")),
		mcp.WithArray("entities", mcp.Description("Key entities involved, e.g. [\"fact_work_order\", \"clickhouse\"]")),
	), s.logEpisode)

	srv.AddTool(mcp.NewTool("recall_episodes",
		mcp.WithDescription("Search episodic memory: past decisions, bugs, discoveries, meetings. Filtered by project/type/date."),
		mcp.WithString("project", mcp.Description("Filter by project")),
		mcp.WithString("event_type", mcp.Description("Filter by type: decision | bug | discovery | meeting | architecture | lesson")),
		mcp.WithString("from", mcp.Description("Start date (YYYY-MM-DD)")),
		mcp.WithString("to", mcp.Description("End date (YYYY-MM-DD)")),
		mcp.WithNumber("limit", mcp.Description("Max results (default 20)")),
	), s.recallEpisodes)

	srv.AddTool(mcp.NewTool("episode_timeline",
		mcp.WithDescription("Show chronological timeline of events for a project over the last N days."),
		mcp.WithString("project", mcp.Description("Project to show timeline for")),
		mcp.WithNumber("days", mcp.Description("How many days back (default 30)")),
	), s.episodeTimeline)

	srv.AddTool(mcp.NewTool("trigger_consolidation",
		mcp.WithDescription("Run sleep-phase consolidation: clusters similar memories and summarizes them into richer meta-memories. Reduces memory bloat. Run when brain has 1000+ memories."),
	), s.triggerConsolidation)

	srv.AddTool(mcp.NewTool("list_gaps",
		mcp.WithDescription("Show recent low-confidence recall queries (knowledge gaps). Use these to decide what topics to ingest next."),
		mcp.WithNumber("limit", mcp.Description("Number of gaps to return (default 20)")),
	), s.listGaps)

	srv.AddTool(mcp.NewTool("update_memory",
		mcp.WithDescription("Update an existing memory's content (reconsolidation). Use when a memory is stale, incorrect, or needs correction."),
		mcp.WithString("id", mcp.Required(), mcp.Description("Memory ID to update (from recall results)")),
		mcp.WithString("content", mcp.Required(), mcp.Description("New content to replace the old memory with")),
	), s.updateMemory)

	srv.AddTool(mcp.NewTool("list_reconsolidations",
		mcp.WithDescription("Show recent automatic memory updates (reconsolidations). Use to audit what memories were auto-updated and roll back if incorrect."),
		mcp.WithNumber("limit", mcp.Description("Number of events to return (default 20)")),
	), s.listReconsolidations)

	return server.ServeStdio(srv)
}

// ---- handlers --------------------------------------------------------------

func (s *Server) recall(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	query, _ := req.Params.Arguments["query"].(string)
	topK := 5
	if v, ok := req.Params.Arguments["top_k"].(float64); ok && v > 0 {
		topK = int(v)
	}

	data, err := s.get(fmt.Sprintf("%s/recall?q=%s&top_k=%d", s.api, url.QueryEscape(query), topK))
	if err != nil {
		return mcp.NewToolResultError("Brain server not running. Start with: ./brain serve"), nil
	}

	var result struct {
		Memories        []map[string]interface{} `json:"memories"`
		ConfidenceState string                   `json:"confidence_state"`
		ConfidenceNote  string                   `json:"confidence_note"`
		ConflictNote    string                   `json:"conflict_note"`
		TopScore        float64                  `json:"top_score"`
	}
	json.Unmarshal(data, &result)

	if len(result.Memories) == 0 {
		out := "No memories found for: " + query
		if result.ConfidenceNote != "" {
			out += "\n⚠️  " + result.ConfidenceNote
		}
		return mcp.NewToolResultText(out), nil
	}

	out := fmt.Sprintf("Found %d memories (top_score: %.3f):\n\n", len(result.Memories), result.TopScore)
	for i, r := range result.Memories {
		content := fmt.Sprint(r["content"])
		source := fmt.Sprint(r["source"])
		// Truncate ingested URL content only — user memories (manual/session/extracted) are
		// already compact and must not be shortened (accuracy loss > token saving).
		if strings.HasPrefix(source, "http") && len(content) > 600 {
			content = truncateToSentence(content, 600) + " ↩ [truncated — call ingest_url(source) for full]"
		}
		out += fmt.Sprintf("[%d] score:%.3f\n%s\nsource: %s\n\n",
			i+1, toFloat(r["score"]), content, source)
	}

	// Append confidence note for uncertain/gap states
	switch result.ConfidenceState {
	case "uncertain":
		out += "⚠️  " + result.ConfidenceNote
	case "gap":
		out += "🔍 " + result.ConfidenceNote
	}

	// P20: read-time contradiction warning, if the auditor flagged any returned pair.
	if result.ConflictNote != "" {
		out += "\n⚠️  " + result.ConflictNote
	}

	return mcp.NewToolResultText(out), nil
}

func (s *Server) remember(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	content, _ := req.Params.Arguments["content"].(string)
	source, _ := req.Params.Arguments["source"].(string)
	tags := toStringSlice(req.Params.Arguments["tags"])

	body, _ := json.Marshal(map[string]interface{}{"content": content, "source": source, "tags": tags})
	data, err := s.post(s.api+"/remember", body)
	if err != nil {
		return mcp.NewToolResultError("Failed: " + err.Error()), nil
	}

	var result map[string]string
	json.Unmarshal(data, &result)
	return mcp.NewToolResultText("✅ Saved. ID: " + result["id"]), nil
}

func (s *Server) ingestURL(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	rawURL, _ := req.Params.Arguments["url"].(string)
	depth := 1
	if v, ok := req.Params.Arguments["depth"].(float64); ok && v > 0 {
		depth = int(v)
	}
	tags := toStringSlice(req.Params.Arguments["tags"])

	body, _ := json.Marshal(map[string]interface{}{"url": rawURL, "depth": depth, "tags": tags})
	data, err := s.post(s.api+"/ingest", body)
	if err != nil {
		return mcp.NewToolResultError("Failed: " + err.Error()), nil
	}

	var result map[string]interface{}
	json.Unmarshal(data, &result)
	return mcp.NewToolResultText(fmt.Sprintf("✅ Ingested %v chunks from %s", result["saved"], rawURL)), nil
}

func (s *Server) forget(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id, _ := req.Params.Arguments["id"].(string)
	if _, err := s.del(s.api + "/forget?id=" + url.QueryEscape(id)); err != nil {
		return mcp.NewToolResultError("Failed: " + err.Error()), nil
	}
	return mcp.NewToolResultText("🗑️ Deleted: " + id), nil
}

func (s *Server) markUsed(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	ids := toStringSlice(req.Params.Arguments["ids"])
	if len(ids) == 0 {
		return mcp.NewToolResultError("ids is required"), nil
	}
	body, _ := json.Marshal(map[string]interface{}{"ids": ids})
	data, err := s.post(s.api+"/mark-used", body)
	if err != nil {
		return mcp.NewToolResultError("Failed: " + err.Error()), nil
	}
	var result map[string]interface{}
	json.Unmarshal(data, &result)
	return mcp.NewToolResultText(fmt.Sprintf("✅ Marked %v memories as used", result["marked"])), nil
}

func (s *Server) brainIndex(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	data, err := s.get(s.api + "/index")
	if err != nil {
		return mcp.NewToolResultError("Brain server not running. Start with: ./brain serve"), nil
	}
	var result struct {
		Index string `json:"index"`
	}
	json.Unmarshal(data, &result)
	return mcp.NewToolResultText(result.Index), nil
}

func (s *Server) listSkills(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	limit := 25
	if v, ok := req.Params.Arguments["limit"].(float64); ok && v > 0 {
		limit = int(v)
	}
	data, err := s.get(fmt.Sprintf("%s/skills?limit=%d", s.api, limit))
	if err != nil {
		return mcp.NewToolResultError("Brain server not running. Start with: ./brain serve"), nil
	}
	var skills []map[string]interface{}
	json.Unmarshal(data, &skills)
	if len(skills) == 0 {
		return mcp.NewToolResultText("No skills stored yet. Save one with remember(..., tags=[\"skill\"])."), nil
	}
	out := fmt.Sprintf("Found %d skills:\n\n", len(skills))
	for i, sk := range skills {
		out += fmt.Sprintf("[%d] %v\n%v\n\n", i+1, sk["id"], sk["content"])
	}
	return mcp.NewToolResultText(out), nil
}

func (s *Server) status(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	data, err := s.get(s.api + "/stats")
	if err != nil {
		return mcp.NewToolResultError("Brain server not running. Start with: ./brain serve"), nil
	}
	var stats map[string]interface{}
	json.Unmarshal(data, &stats)
	search := "Hybrid BM25 + TF-IDF + Trigram + RRF"
	if v, ok := stats["search"].(string); ok && v != "" {
		search = v
	}
	out := fmt.Sprintf(
		"🧠 Brain Status\n"+
			"  Memories:     %v\n"+
			"  Added today:  %v\n"+
			"  Total runs:   %v\n"+
			"  Search:       %s (local)",
		stats["total_memories"], stats["added_today"], stats["total_runs"], search,
	)
	if tokens, ok := stats["tokens"].(map[string]interface{}); ok {
		out += fmt.Sprintf(
			"\n\n  Session tokens (est.)\n"+
				"    Recall:      %v\n"+
				"    Store:       %v\n"+
				"    Extracted:   %v\n"+
				"    Total:       %v  (%v)\n"+
				"    Session age: %v min",
			tokens["recall_tokens"], tokens["store_tokens"],
			tokens["extract_tokens"], tokens["total_tokens"],
			tokens["est_cost_usd"], tokens["session_age_min"],
		)
	}
	return mcp.NewToolResultText(out), nil
}

func (s *Server) listJobs(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	data, err := s.get(s.api + "/jobs")
	if err != nil {
		return mcp.NewToolResultError("Brain server not running"), nil
	}
	var jobs []map[string]interface{}
	json.Unmarshal(data, &jobs)
	if len(jobs) == 0 {
		return mcp.NewToolResultText("No jobs. Edit config.yaml to add sources."), nil
	}
	out := ""
	for _, j := range jobs {
		status := "⏸ disabled"
		if en, _ := j["enabled"].(bool); en {
			status = "✅ enabled"
			if run, _ := j["running"].(bool); run {
				status = "🔄 running"
			}
		}
		out += fmt.Sprintf("• %v [%v] %s  cron: %v\n", j["name"], j["type"], status, j["cron"])
		if j["next_run"] != nil {
			out += fmt.Sprintf("  next: %v\n", j["next_run"])
		}
	}
	return mcp.NewToolResultText(out), nil
}

func (s *Server) triggerJob(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name, _ := req.Params.Arguments["name"].(string)
	body, _ := json.Marshal(map[string]string{"name": name})
	data, err := s.post(s.api+"/jobs/trigger", body)
	if err != nil {
		return mcp.NewToolResultError("Failed: " + err.Error()), nil
	}
	var result map[string]interface{}
	json.Unmarshal(data, &result)
	if e, ok := result["error"].(string); ok {
		return mcp.NewToolResultError(e), nil
	}
	return mcp.NewToolResultText("🚀 Triggered: " + name), nil
}

func (s *Server) history(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	limit := 20
	if v, ok := req.Params.Arguments["limit"].(float64); ok && v > 0 {
		limit = int(v)
	}
	data, err := s.get(fmt.Sprintf("%s/history?limit=%d", s.api, limit))
	if err != nil {
		return mcp.NewToolResultError("Brain server not running"), nil
	}
	var runs []map[string]interface{}
	json.Unmarshal(data, &runs)
	if len(runs) == 0 {
		return mcp.NewToolResultText("No history yet."), nil
	}
	out := ""
	for _, r := range runs {
		icon := "✅"
		if r["status"] == "error" {
			icon = "❌"
		}
		out += fmt.Sprintf("%s [%v] %v — %v chunks\n   %v\n",
			icon, r["job_name"], r["ran_at"], r["saved"], r["url"])
	}
	return mcp.NewToolResultText(out), nil
}

func (s *Server) listSynonyms(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	data, err := s.get(s.api + "/synonyms")
	if err != nil {
		return mcp.NewToolResultError("Brain server not running"), nil
	}
	var syns map[string][]string
	json.Unmarshal(data, &syns)
	if len(syns) == 0 {
		return mcp.NewToolResultText("No synonyms defined."), nil
	}
	out := fmt.Sprintf("Search synonyms (%d terms):\n\n", len(syns))
	for term, aliases := range syns {
		out += fmt.Sprintf("  %s → %s\n", term, strings.Join(aliases, ", "))
	}
	return mcp.NewToolResultText(out), nil
}

func (s *Server) addSynonym(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	term, _ := req.Params.Arguments["term"].(string)
	alias, _ := req.Params.Arguments["alias"].(string)
	body, _ := json.Marshal(map[string]string{"term": term, "alias": alias})
	if _, err := s.post(s.api+"/synonyms", body); err != nil {
		return mcp.NewToolResultError("Failed: " + err.Error()), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf("✅ Added: %q → %q", term, alias)), nil
}

func (s *Server) removeSynonym(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	term, _ := req.Params.Arguments["term"].(string)
	alias, _ := req.Params.Arguments["alias"].(string)
	body, _ := json.Marshal(map[string]string{"term": term, "alias": alias})
	if _, err := s.delBody(s.api+"/synonyms", body); err != nil {
		return mcp.NewToolResultError("Failed: " + err.Error()), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf("🗑️ Removed: %q → %q", term, alias)), nil
}

func (s *Server) saveSession(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	summary, _ := req.Params.Arguments["summary"].(string)
	project, _ := req.Params.Arguments["project"].(string)
	topics := toStringSlice(req.Params.Arguments["topics"])

	body, _ := json.Marshal(map[string]interface{}{
		"summary": summary, "project": project, "topics": topics,
	})
	data, err := s.post(s.api+"/sessions", body)
	if err != nil {
		return mcp.NewToolResultError("Failed: " + err.Error()), nil
	}
	var result map[string]string
	json.Unmarshal(data, &result)
	return mcp.NewToolResultText("✅ Session saved. ID: " + result["id"]), nil
}

func (s *Server) recentSessions(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	project, _ := req.Params.Arguments["project"].(string)
	limit := 5
	if v, ok := req.Params.Arguments["limit"].(float64); ok && v > 0 {
		limit = int(v)
	}

	apiURL := fmt.Sprintf("%s/sessions?limit=%d", s.api, limit)
	if project != "" {
		apiURL += "&project=" + url.QueryEscape(project)
	}
	data, err := s.get(apiURL)
	if err != nil {
		return mcp.NewToolResultError("Brain server not running"), nil
	}
	var sessions []map[string]interface{}
	json.Unmarshal(data, &sessions)
	if len(sessions) == 0 {
		return mcp.NewToolResultText("No recent sessions found."), nil
	}
	out := fmt.Sprintf("Recent sessions (%d):\n\n", len(sessions))
	for i, sess := range sessions {
		out += fmt.Sprintf("[%d] %v\n  project: %v | created: %v\n  topics: %v\n  %v\n\n",
			i+1, sess["id"], sess["project"], sess["created_at"], sess["topics"], sess["summary"])
	}
	return mcp.NewToolResultText(out), nil
}

func (s *Server) logEpisode(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	eventType, _ := req.Params.Arguments["event_type"].(string)
	title, _ := req.Params.Arguments["title"].(string)
	description, _ := req.Params.Arguments["description"].(string)
	project, _ := req.Params.Arguments["project"].(string)
	entities := toStringSlice(req.Params.Arguments["entities"])

	body, _ := json.Marshal(map[string]interface{}{
		"event_type": eventType, "title": title,
		"description": description, "project": project, "entities": entities,
	})
	data, err := s.post(s.api+"/episodes", body)
	if err != nil {
		return mcp.NewToolResultError("Failed: " + err.Error()), nil
	}
	var result map[string]string
	json.Unmarshal(data, &result)
	return mcp.NewToolResultText(fmt.Sprintf("✅ Episode logged [%s]: %s", eventType, title)), nil
}

func (s *Server) recallEpisodes(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	project, _ := req.Params.Arguments["project"].(string)
	eventType, _ := req.Params.Arguments["event_type"].(string)
	from, _ := req.Params.Arguments["from"].(string)
	to, _ := req.Params.Arguments["to"].(string)
	limit := 20
	if v, ok := req.Params.Arguments["limit"].(float64); ok && v > 0 {
		limit = int(v)
	}

	apiURL := fmt.Sprintf("%s/episodes?limit=%d", s.api, limit)
	if project != "" {
		apiURL += "&project=" + url.QueryEscape(project)
	}
	if eventType != "" {
		apiURL += "&type=" + url.QueryEscape(eventType)
	}
	if from != "" {
		apiURL += "&from=" + url.QueryEscape(from)
	}
	if to != "" {
		apiURL += "&to=" + url.QueryEscape(to)
	}
	data, err := s.get(apiURL)
	if err != nil {
		return mcp.NewToolResultError("Brain server not running"), nil
	}
	var episodes []map[string]interface{}
	json.Unmarshal(data, &episodes)
	if len(episodes) == 0 {
		return mcp.NewToolResultText("No episodes found."), nil
	}
	out := fmt.Sprintf("Episodes (%d):\n\n", len(episodes))
	for _, ep := range episodes {
		out += fmt.Sprintf("[%v] %v — %v\n  %v\n  entities: %v\n\n",
			ep["event_type"], ep["occurred_at"], ep["title"], ep["description"], ep["entities"])
	}
	return mcp.NewToolResultText(out), nil
}

func (s *Server) episodeTimeline(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	project, _ := req.Params.Arguments["project"].(string)
	days := 30
	if v, ok := req.Params.Arguments["days"].(float64); ok && v > 0 {
		days = int(v)
	}

	apiURL := fmt.Sprintf("%s/episodes/timeline?days=%d", s.api, days)
	if project != "" {
		apiURL += "&project=" + url.QueryEscape(project)
	}
	data, err := s.get(apiURL)
	if err != nil {
		return mcp.NewToolResultError("Brain server not running"), nil
	}
	var episodes []map[string]interface{}
	json.Unmarshal(data, &episodes)
	if len(episodes) == 0 {
		return mcp.NewToolResultText("No events in timeline."), nil
	}
	out := fmt.Sprintf("Timeline — last %d days", days)
	if project != "" {
		out += " [" + project + "]"
	}
	out += fmt.Sprintf(" (%d events):\n\n", len(episodes))
	for _, ep := range episodes {
		out += fmt.Sprintf("• %v [%v] %v\n", ep["occurred_at"], ep["event_type"], ep["title"])
		if ep["description"] != "" && ep["description"] != nil {
			out += fmt.Sprintf("  %v\n", ep["description"])
		}
	}
	return mcp.NewToolResultText(out), nil
}

// ---- http helpers ----------------------------------------------------------

func (s *Server) get(url string) ([]byte, error) {
	resp, err := s.http.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func (s *Server) post(url string, body []byte) ([]byte, error) {
	resp, err := s.http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func (s *Server) del(url string) ([]byte, error) {
	return s.delBody(url, nil)
}

func (s *Server) delBody(url string, body []byte) ([]byte, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequest(http.MethodDelete, url, r)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func toFloat(v interface{}) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}

func toStringSlice(v interface{}) []string {
	arr, _ := v.([]interface{})
	var out []string
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// ---- Phase 2: Consolidation & Gaps -----------------------------------------

func (s *Server) triggerConsolidation(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	data, err := s.post(s.api+"/consolidate/trigger", []byte(`{}`))
	if err != nil {
		return mcp.NewToolResultError("Brain server not running: " + err.Error()), nil
	}
	var result map[string]interface{}
	json.Unmarshal(data, &result)
	if e, ok := result["error"].(string); ok {
		return mcp.NewToolResultError(e), nil
	}
	n := result["clusters_consolidated"]
	return mcp.NewToolResultText(fmt.Sprintf("🧹 Consolidation complete: %v cluster(s) merged into meta-memories", n)), nil
}

func (s *Server) listGaps(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	limit := 20
	if v, ok := req.Params.Arguments["limit"].(float64); ok && v > 0 {
		limit = int(v)
	}
	data, err := s.get(fmt.Sprintf("%s/gaps?limit=%d", s.api, limit))
	if err != nil {
		return mcp.NewToolResultError("Brain server not running"), nil
	}
	var gaps []map[string]interface{}
	json.Unmarshal(data, &gaps)
	if len(gaps) == 0 {
		return mcp.NewToolResultText("✅ No knowledge gaps — brain has confident answers for all recent queries."), nil
	}
	out := fmt.Sprintf("⚠️  %d knowledge gap(s) detected:\n\n", len(gaps))
	for i, g := range gaps {
		out += fmt.Sprintf("[%d] score:%.3f  %q\n    queried: %v\n",
			i+1, toFloat(g["max_score"]), g["query"], g["queried_at"])
	}
	out += "\nConsider ingesting articles on these topics."
	return mcp.NewToolResultText(out), nil
}

func (s *Server) updateMemory(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id, _ := req.Params.Arguments["id"].(string)
	content, _ := req.Params.Arguments["content"].(string)
	if id == "" || content == "" {
		return mcp.NewToolResultError("id and content are required"), nil
	}
	body, _ := json.Marshal(map[string]string{"id": id, "content": content})
	data, err := s.patch(s.api+"/memories", body)
	if err != nil {
		return mcp.NewToolResultError("Failed: " + err.Error()), nil
	}
	var result map[string]interface{}
	json.Unmarshal(data, &result)
	if e, ok := result["error"].(string); ok {
		return mcp.NewToolResultError(e), nil
	}
	return mcp.NewToolResultText("✅ Memory updated and re-indexed: " + id), nil
}

func (s *Server) listReconsolidations(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	limit := 20
	if v, ok := req.Params.Arguments["limit"].(float64); ok && v > 0 {
		limit = int(v)
	}
	data, err := s.get(fmt.Sprintf("%s/reconsolidations?limit=%d", s.api, limit))
	if err != nil {
		return mcp.NewToolResultError("Brain server not running"), nil
	}
	var items []map[string]interface{}
	json.Unmarshal(data, &items)
	if len(items) == 0 {
		return mcp.NewToolResultText("No automatic reconsolidations recorded yet."), nil
	}
	out := fmt.Sprintf("🔄 %d reconsolidation(s):\n\n", len(items))
	for i, r := range items {
		out += fmt.Sprintf("[%d] id:%v  memory:%v\n    reason: %v\n    at: %v\n    old: %v\n    new: %v\n\n",
			i+1, r["id"], r["memory_id"], r["reason"], r["created_at"],
			truncate(fmt.Sprint(r["old_content"]), 80),
			truncate(fmt.Sprint(r["new_content"]), 80))
	}
	out += "Use rollback API (POST /reconsolidations/rollback {\"id\":N}) to revert any entry."
	return mcp.NewToolResultText(out), nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// truncateToSentence cuts s to at most n bytes at the last sentence boundary
// found past the halfway mark, falling back to a hard cut if none exists.
func truncateToSentence(s string, n int) string {
	if len(s) <= n {
		return s
	}
	sub := s[:n]
	for _, sep := range []string{". ", ".\n", "! ", "? "} {
		if idx := strings.LastIndex(sub, sep); idx > n/2 {
			return strings.TrimSpace(s[:idx+len(sep)]) + "..."
		}
	}
	return strings.TrimSpace(sub) + "..."
}

func (s *Server) patch(url string, body []byte) ([]byte, error) {
	req, err := http.NewRequest("PATCH", url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}
