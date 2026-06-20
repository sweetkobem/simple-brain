// Package auditor implements the Phase 15 global consistency auditor: it samples
// memory pairs that share a knowledge-graph entity and asks the LLM whether they
// contradict, recording conflicts for human review (never auto-resolving).
package auditor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"brain/internal/config"
	"brain/internal/store"
)

type Worker struct {
	cfg   config.AuditorConfig
	store *store.Store
	http  *http.Client
	cron  *cron.Cron
}

func New(cfg config.AuditorConfig, st *store.Store) *Worker {
	return &Worker{
		cfg:   cfg,
		store: st,
		http:  &http.Client{Timeout: 180 * time.Second},
		cron:  cron.New(cron.WithSeconds()),
	}
}

func (w *Worker) Start() {
	if !w.cfg.Enabled {
		log.Printf("  ⏸  Consistency auditor: disabled (set auditor.enabled: true to activate)")
		return
	}
	w.cron.AddFunc(sixField(w.cfg.Cron), func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		n, err := w.RunOnce(ctx)
		if err != nil {
			log.Printf("  ❌ Auditor: %v", err)
		} else if n > 0 {
			log.Printf("  ⚖️  Auditor: %d conflicts flagged", n)
		}
	})
	w.cron.Start()
	log.Printf("  ⚖️  Consistency auditor: scheduled (%s)", w.cfg.Cron)
}

func (w *Worker) Stop() {
	ctx := w.cron.Stop()
	<-ctx.Done()
}

// RunOnce checks candidate memory pairs for contradictions. Returns the number
// of new conflicts flagged.
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	pairs := w.store.CandidateConflictPairs(w.cfg.MaxPairs)
	if len(pairs) == 0 {
		return 0, nil
	}

	flagged := 0
	for _, p := range pairs {
		select {
		case <-ctx.Done():
			return flagged, ctx.Err()
		default:
		}
		if w.store.ConflictExists(p[0], p[1]) {
			continue
		}
		mems, err := w.store.MemoriesByIDs([]string{p[0], p[1]})
		if err != nil || len(mems) < 2 {
			continue
		}
		byID := map[string]string{}
		for _, m := range mems {
			byID[m.ID] = m.Content
		}
		a, b := byID[p[0]], byID[p[1]]
		if a == "" || b == "" {
			continue
		}
		contradicts, reason := w.checkContradiction(ctx, a, b)
		if !contradicts {
			continue
		}
		if err := w.store.SaveConflict(p[0], p[1], reason); err == nil {
			flagged++
		}
	}
	return flagged, nil
}

// checkContradiction asks the LLM whether two memories contradict each other.
// Defaults to false on any error or uncertainty.
func (w *Worker) checkContradiction(ctx context.Context, a, b string) (bool, string) {
	prompt := fmt.Sprintf(`Do these two memories factually contradict each other? Be strict — complementary or unrelated facts are NOT contradictions.

Memory A: %q
Memory B: %q

Reply with valid JSON only, no markdown fences:
{"contradicts":true|false,"reason":"one sentence"}`, trunc(a, 800), trunc(b, 800))

	body, _ := json.Marshal(map[string]interface{}{
		"model":   w.cfg.Model,
		"prompt":  prompt,
		"stream":  false,
		"options": map[string]interface{}{"temperature": 0},
	})
	req, err := http.NewRequestWithContext(ctx, "POST", w.cfg.OllamaURL+"/api/generate", bytes.NewReader(body))
	if err != nil {
		return false, ""
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.http.Do(req)
	if err != nil {
		return false, ""
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)

	var ollamaResp struct {
		Response string `json:"response"`
	}
	if err := json.Unmarshal(data, &ollamaResp); err != nil {
		return false, ""
	}
	var parsed struct {
		Contradicts bool   `json:"contradicts"`
		Reason      string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(extractJSON(ollamaResp.Response)), &parsed); err != nil {
		return false, ""
	}
	return parsed.Contradicts, parsed.Reason
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func extractJSON(s string) string {
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}

// sixField converts a 5-field cron expression to 6-field (robfig/cron needs seconds).
func sixField(expr string) string {
	if len(strings.Fields(expr)) == 5 {
		return "0 " + expr
	}
	return expr
}
