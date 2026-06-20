package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"brain/internal/api"
	"brain/internal/bench"
	"brain/internal/config"
	"brain/internal/crawler"
	brainmcp "brain/internal/mcp"
	"brain/internal/scheduler"
	"brain/internal/store"
	"brain/internal/tune"
)

func main() {
	log.SetFlags(log.Ltime)

	cfgPath := "config.yaml"
	if v := os.Getenv("BRAIN_CONFIG"); v != "" {
		cfgPath = v
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Fatalf("config error: %v", err)
	}

	mode := "serve"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}

	switch mode {
	case "serve":
		serve(cfg)
	case "mcp":
		if err := brainmcp.New(cfg).Start(); err != nil {
			log.Fatalf("mcp: %v", err)
		}
	case "reindex":
		reindex(cfg)
	case "reembed":
		reembed(cfg)
	case "rechunk":
		rechunk(cfg)
	case "benchmark":
		runBenchmark(cfg)
	case "tune":
		runTune(cfg)
	default:
		log.Println("usage: brain [serve|mcp|reindex|reembed|rechunk|benchmark|tune]")
		log.Println("  serve      run the API server + scheduler")
		log.Println("  mcp        run MCP server for Claude Code CLI")
		log.Println("  reindex    rebuild TF-IDF + trigram indexes for all memories")
		log.Println("  reembed    generate vector embeddings for all memories (requires Ollama)")
		log.Println("  rechunk    re-split large memories by markdown sections (fix oversized chunks)")
		log.Println("  benchmark  run recall quality benchmark (requires brain serve running)")
		log.Println("             flags: --verbose  --baseline  --compare")
		log.Println("  tune       search boost weights against the benchmark, propose a config diff")
		os.Exit(1)
	}
}

// runTune searches for better retrieval boost weights and proposes a config diff.
// It reads the store directly and never modifies configuration.
func runTune(cfg *config.Config) {
	db, err := store.New(cfg.Database.Path)
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	defer db.Close()

	topK := cfg.Memory.TopK
	if topK <= 0 {
		topK = 5
	}
	if err := tune.Run(db, cfg, topK); err != nil {
		log.Fatalf("tune: %v", err)
	}
}

func runBenchmark(cfg *config.Config) {
	apiURL := fmt.Sprintf("http://localhost:%d", cfg.Server.Port)
	topK := cfg.Memory.TopK
	if topK <= 0 {
		topK = 5
	}

	verbose := false
	doBaseline := false
	doCompare := false
	baselinePath := "bench-baseline.json"

	for _, arg := range os.Args[2:] {
		switch arg {
		case "--verbose", "-v":
			verbose = true
		case "--baseline":
			doBaseline = true
		case "--compare":
			doCompare = true
		}
	}

	if doCompare {
		baseline, err := bench.LoadBaseline(baselinePath)
		if err != nil {
			log.Fatalf("no baseline found at %s — run with --baseline first", baselinePath)
		}
		current, err := bench.Run(apiURL, topK, verbose)
		if err != nil {
			log.Fatalf("benchmark: %v", err)
		}
		bench.Print(current, topK)
		bench.Compare(current, baseline)
		return
	}

	result, err := bench.Run(apiURL, topK, verbose)
	if err != nil {
		log.Fatalf("benchmark: %v", err)
	}
	bench.Print(result, topK)

	if doBaseline {
		if err := bench.SaveBaseline(result, baselinePath); err != nil {
			log.Fatalf("save baseline: %v", err)
		}
		fmt.Printf("Baseline saved to %s\n", baselinePath)
	}
}

func serve(cfg *config.Config) {
	log.Println("🧠 Brain starting...")

	db, err := store.New(cfg.Database.Path)
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	defer db.Close()

	cr := crawler.New(cfg.Crawler)
	sched := scheduler.New(cfg.Scheduler, cfg.Memory.TopK, cfg.Search, cfg.Vector, cfg.Session, cfg.Memory, cfg.Federation, cfg.Episode, cfg.Consolidation, cfg.Reconsolidation, cfg.Confidence, cfg.Engram, cfg.TokenTracking, cfg.Smart, cfg.KG, cfg.Auditor, cfg.Rerank, cfg.Trust, cfg.Cache, cfg.Groundedness, cfg.OfflineRerank, db, cr)
	sched.Start()
	defer sched.Stop()

	srv := api.New(cfg, db, sched)

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		if err := srv.Start(); err != nil {
			log.Printf("api: %v", err)
			quit <- syscall.SIGTERM
		}
	}()

	stats := db.Stats()
	log.Printf("✅ Ready — %v memories in brain", stats["total_memories"])
	log.Printf("   API:    http://localhost:%d", cfg.Server.Port)
	log.Printf("   Search: %s", config.SearchLabel(cfg.Vector.Enabled))

	<-quit
	log.Println("shutting down...")
}

// reembed generates vector embeddings for all memories that don't have one yet.
// Requires Ollama running with the configured embedding model.
func reembed(cfg *config.Config) {
	if !cfg.Vector.Enabled {
		log.Println("Vector search is disabled. Set vector.enabled: true in config.yaml first.")
		os.Exit(1)
	}

	log.Printf("🔢 Reembed: connecting to Ollama at %s (model: %s)", cfg.Vector.OllamaURL, cfg.Vector.Model)

	// Verify Ollama is reachable
	client := &http.Client{Timeout: 30 * time.Second}
	if _, err := client.Get(cfg.Vector.OllamaURL + "/api/tags"); err != nil {
		log.Fatalf("Cannot reach Ollama at %s: %v\nRun: ollama serve", cfg.Vector.OllamaURL, err)
	}

	db, err := store.New(cfg.Database.Path)
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	defer db.Close()

	memories, err := db.AllMemories()
	if err != nil {
		log.Fatalf("read memories: %v", err)
	}

	// Only embed memories that don't have an embedding yet
	toEmbed := make([]store.Memory, 0, len(memories))
	for _, m := range memories {
		already, _ := db.HasEmbedding(m.ID)
		if !already {
			toEmbed = append(toEmbed, m)
		}
	}

	log.Printf("Found %d memories — %d already embedded, %d to embed",
		len(memories), len(memories)-len(toEmbed), len(toEmbed))

	if len(toEmbed) == 0 {
		log.Println("✅ All memories already have embeddings.")
		return
	}

	ok, skipped := 0, 0
	for i, m := range toEmbed {
		vec, err := ollamaEmbed(client, cfg.Vector.OllamaURL, cfg.Vector.Model, m.Content)
		if err != nil {
			log.Printf("  ⚠️  [%d/%d] %s: %v", i+1, len(toEmbed), m.ID[:8], err)
			skipped++
			continue
		}
		if err := db.StoreEmbedding(m.ID, vec, cfg.Vector.Model); err != nil {
			log.Printf("  ⚠️  [%d/%d] store: %v", i+1, len(toEmbed), err)
			skipped++
			continue
		}
		ok++
		if ok%100 == 0 {
			log.Printf("  %d/%d embedded...", ok, len(toEmbed))
		}
	}
	log.Printf("✅ Reembed complete — %d embedded, %d skipped", ok, skipped)
}

func ollamaEmbed(client *http.Client, baseURL, model, text string) ([]float64, error) {
	body, _ := json.Marshal(map[string]string{"model": model, "prompt": text})
	resp, err := client.Post(baseURL+"/api/embeddings", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var result struct {
		Embedding []float64 `json:"embedding"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	if len(result.Embedding) == 0 {
		return nil, fmt.Errorf("empty embedding")
	}
	return result.Embedding, nil
}

// rechunk re-splits memories that are larger than the chunk threshold into
// smaller pieces using markdown section headers (##, ###) as split points.
// Fixes brain-personal where full .md files were stored as single memories.
func rechunk(cfg *config.Config) {
	threshold := cfg.Crawler.ChunkSize * 6 // ~2400 chars: anything bigger gets re-split
	if threshold < 2000 {
		threshold = 2000
	}

	log.Printf("🔪 Rechunk: splitting memories larger than %d chars by markdown sections", threshold)

	db, err := store.New(cfg.Database.Path)
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	defer db.Close()

	memories, err := db.AllMemories()
	if err != nil {
		log.Fatalf("read: %v", err)
	}

	oversized := 0
	for _, m := range memories {
		if len(m.Content) > threshold {
			oversized++
		}
	}
	log.Printf("Found %d memories — %d oversized (>%d chars)", len(memories), oversized, threshold)

	if oversized == 0 {
		log.Println("✅ Nothing to rechunk.")
		return
	}

	split, deleted, saved := 0, 0, 0
	for _, m := range memories {
		if len(m.Content) <= threshold {
			continue
		}

		sections := splitMarkdownSections(m.Content, threshold)
		if len(sections) <= 1 {
			// Can't split further by headers — skip
			continue
		}

		// Delete original
		if err := db.Delete(m.ID); err != nil {
			log.Printf("  ⚠️  delete %s: %v", m.ID[:8], err)
			continue
		}
		deleted++

		// Save each section as a new memory
		for _, sec := range sections {
			sec = strings.TrimSpace(sec)
			if len(sec) < 50 {
				continue
			}
			exists, _, _ := db.HashExists(sec)
			if exists {
				continue
			}
			newID := newUUID()
			if err := db.Save(newID, sec, m.Source, m.Tags); err != nil {
				log.Printf("  ⚠️  save section: %v", err)
				continue
			}
			db.IndexMemory(newID, sec)
			saved++
		}
		split++
		log.Printf("  ✂️  [%s] %d chars → %d sections", m.ID[:8], len(m.Content), len(sections))
	}

	log.Printf("✅ Rechunk complete — %d originals split → %d new chunks saved (%d deleted)",
		split, saved, deleted)
	log.Println("   Run './brain reindex' to rebuild TF-IDF+Trigram indexes")
	if cfg.Vector.Enabled {
		log.Println("   Run './brain reembed' to generate embeddings for new chunks")
	}
}

// splitMarkdownSections splits text at ## and ### headers.
// Sections smaller than minSize are merged with the next one.
func splitMarkdownSections(content string, minSize int) []string {
	lines := strings.Split(content, "\n")
	var sections []string
	var current strings.Builder

	flush := func() {
		s := strings.TrimSpace(current.String())
		if s != "" {
			sections = append(sections, s)
		}
		current.Reset()
	}

	for _, line := range lines {
		isHeader := strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "### ")
		if isHeader && current.Len() >= minSize/4 {
			flush()
		}
		current.WriteString(line)
		current.WriteByte('\n')
	}
	flush()

	// Merge tiny sections into the previous one
	merged := make([]string, 0, len(sections))
	for i, s := range sections {
		if i == 0 || len(s) >= minSize/4 {
			merged = append(merged, s)
		} else {
			merged[len(merged)-1] += "\n" + s
		}
	}
	return merged
}

func newUUID() string {
	f, err := os.Open("/dev/urandom")
	if err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	defer f.Close()
	b := make([]byte, 16)
	f.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// reindex rebuilds TF-IDF and trigram indexes for all existing memories.
// Run this once after upgrading from the old single-BM25 search.
func reindex(cfg *config.Config) {
	log.Println("🔄 Reindexing all memories...")

	db, err := store.New(cfg.Database.Path)
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	defer db.Close()

	memories, err := db.AllMemories()
	if err != nil {
		log.Fatalf("read memories: %v", err)
	}

	log.Printf("Found %d memories to index", len(memories))
	for i, m := range memories {
		if err := db.IndexMemory(m.ID, m.Content); err != nil {
			log.Printf("  ⚠️  [%d] %s: %v", i, m.ID[:8], err)
		}
		if (i+1)%100 == 0 {
			log.Printf("  %d/%d done", i+1, len(memories))
		}
	}
	log.Printf("✅ Reindex complete — %d memories indexed", len(memories))
}
