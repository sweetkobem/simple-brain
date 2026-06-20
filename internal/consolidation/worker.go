package consolidation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"

	"brain/internal/config"
	"brain/internal/store"
)

// Worker performs sleep-phase consolidation: clusters semantically similar
// memories and summarizes each cluster into a single richer meta-memory.
type Worker struct {
	cfg   config.ConsolidationConfig
	store *store.Store
	http  *http.Client
	cron  *cron.Cron
}

func New(cfg config.ConsolidationConfig, st *store.Store) *Worker {
	return &Worker{
		cfg:   cfg,
		store: st,
		http:  &http.Client{Timeout: 60 * time.Second},
		cron:  cron.New(cron.WithSeconds()),
	}
}

func (w *Worker) Start() {
	if !w.cfg.Enabled {
		log.Printf("  ⏸  Consolidation worker: disabled (set consolidation.enabled: true to activate)")
		return
	}
	w.cron.AddFunc(w.cfg.Cron, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		n, err := w.RunOnce(ctx)
		if err != nil {
			log.Printf("  ❌ Consolidation: %v", err)
		} else if n > 0 {
			log.Printf("  🧹 Consolidation: %d clusters consolidated", n)
		}
	})
	w.cron.Start()
	log.Printf("  🧹 Consolidation worker: scheduled (%s)", w.cfg.Cron)
}

func (w *Worker) Stop() {
	ctx := w.cron.Stop()
	<-ctx.Done()
}

// RunOnce performs a full consolidation sweep synchronously.
// Returns number of clusters that were consolidated.
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	memories, err := w.store.MemoriesForConsolidation(w.cfg.MinAgeDays)
	if err != nil {
		return 0, fmt.Errorf("fetch memories for consolidation: %w", err)
	}
	if len(memories) < w.cfg.MinClusterSize {
		return 0, nil
	}

	clusters := findClusters(memories, w.cfg.SimilarityThreshold, w.cfg.MinClusterSize)
	if len(clusters) == 0 {
		return 0, nil
	}

	consolidated := 0
	for _, cluster := range clusters {
		select {
		case <-ctx.Done():
			return consolidated, ctx.Err()
		default:
		}

		summary, topic, err := w.summarize(ctx, cluster)
		if err != nil {
			log.Printf("  ⚠️  Consolidation summarize: %v", err)
			continue
		}
		if summary == "" {
			continue
		}

		summaryID := uuid.New().String()
		if err := w.store.Save(summaryID, summary, "consolidation", "consolidated,abstraction"); err != nil {
			continue
		}
		w.store.IndexMemory(summaryID, summary)

		sourceIDs := make([]string, len(cluster))
		for i, m := range cluster {
			sourceIDs[i] = m.ID
		}
		w.store.SaveConsolidation(uuid.New().String(), summaryID, sourceIDs, topic)
		w.store.MarkConsolidated(sourceIDs)

		preview := summary
		if len(preview) > 80 {
			preview = preview[:80] + "..."
		}
		log.Printf("  🧹 Consolidated %d → [%s]: %s", len(cluster), topic, preview)
		consolidated++
	}
	return consolidated, nil
}

// findClusters groups memories by cosine similarity >= threshold using a greedy sweep.
// Each memory can only belong to one cluster.
func findClusters(memories []store.MemoryWithVector, threshold float64, minSize int) [][]store.MemoryWithVector {
	used := make([]bool, len(memories))
	var clusters [][]store.MemoryWithVector

	for i := range memories {
		if used[i] {
			continue
		}
		cluster := []store.MemoryWithVector{memories[i]}
		used[i] = true

		for j := i + 1; j < len(memories); j++ {
			if used[j] {
				continue
			}
			if cosineSim(memories[i].Vector, memories[j].Vector) >= threshold {
				cluster = append(cluster, memories[j])
				used[j] = true
			}
		}
		if len(cluster) >= minSize {
			clusters = append(clusters, cluster)
		}
	}
	return clusters
}

// summarize calls the configured LLM to compress a cluster into a single dense summary.
func (w *Worker) summarize(ctx context.Context, cluster []store.MemoryWithVector) (summary, topic string, err error) {
	var sb strings.Builder
	for i, m := range cluster {
		content := m.Content
		if len(content) > 500 {
			content = content[:500] + "..."
		}
		fmt.Fprintf(&sb, "[%d] %s\n\n", i+1, content)
	}

	prompt := fmt.Sprintf(`Summarize these related memory chunks into one dense summary. Extract all unique key facts.

Chunks:
%s
Reply with valid JSON only, no markdown fences:
{"topic":"1-3 word label","summary":"concise unified summary max 400 chars"}`,
		sb.String())

	body, _ := json.Marshal(map[string]interface{}{
		"model":   w.cfg.Model,
		"prompt":  prompt,
		"stream":  false,
		"options": map[string]interface{}{"temperature": 0},
	})

	req, err := http.NewRequestWithContext(ctx, "POST", w.cfg.OllamaURL+"/api/generate", bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := w.http.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)

	var ollamaResp struct {
		Response string `json:"response"`
	}
	if err := json.Unmarshal(data, &ollamaResp); err != nil {
		return "", "", fmt.Errorf("parse ollama response: %w", err)
	}

	var parsed struct {
		Topic   string `json:"topic"`
		Summary string `json:"summary"`
	}
	raw := extractJSON(ollamaResp.Response)
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		// Fallback: use raw text as summary
		return strings.TrimSpace(ollamaResp.Response), "misc", nil
	}
	if parsed.Summary == "" {
		return "", "", nil
	}
	return parsed.Summary, parsed.Topic, nil
}

func cosineSim(a, b []float64) float64 {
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

func extractJSON(s string) string {
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}
