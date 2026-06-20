package bench

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type TestCase struct {
	Query          string `json:"query"`
	ExpectedTag    string `json:"expected_tag"`    // pass if any result has this tag
	ExpectedInTopK int    `json:"expected_in_top_k"` // 0 = expect gap/unknown
	Category       string `json:"category"`
}

type CaseResult struct {
	Case        TestCase
	HitAt       int     // 1-based position; 0 = not found
	TopScore    float32
	State       string
	LatencyMs   int64
	TokensUsed  int64
	Pass        bool
}

type Summary struct {
	Results     []CaseResult
	RecallAtK   map[int]float64 // recall@1, recall@3, recall@5
	AvgTokens   float64
	AvgLatencyMs float64
	GapAccuracy float64 // fraction of gap cases correctly identified
	RunAt       string
}

type recallResponse struct {
	Memories []struct {
		Content string  `json:"content"`
		Source  string  `json:"source"`
		Tags    string  `json:"tags"`
		Score   float32 `json:"score"`
	} `json:"memories"`
	ConfidenceState string  `json:"confidence_state"`
	TopScore        float32 `json:"top_score"`
}

func Run(apiURL string, topK int, verbose bool) (*Summary, error) {
	cases, err := loadCases()
	if err != nil {
		return nil, err
	}

	client := &http.Client{Timeout: 30 * time.Second}
	results := make([]CaseResult, 0, len(cases))

	for _, tc := range cases {
		start := time.Now()
		resp, err := queryRecall(client, apiURL, tc.Query, topK)
		latency := time.Since(start).Milliseconds()

		r := CaseResult{Case: tc, LatencyMs: latency}

		if err != nil {
			r.State = "error"
			results = append(results, r)
			continue
		}

		r.State = resp.ConfidenceState
		r.TopScore = resp.TopScore

		// estimate tokens from result content
		for _, m := range resp.Memories {
			r.TokensUsed += int64(len(m.Content) / 4)
		}

		if tc.ExpectedInTopK == 0 {
			// gap case: pass if state is gap or unknown
			r.Pass = resp.ConfidenceState == "gap" || resp.ConfidenceState == "unknown" || len(resp.Memories) == 0
			r.HitAt = 0
		} else {
			// find expected tag in results
			for i, m := range resp.Memories {
				if i >= tc.ExpectedInTopK {
					break
				}
				if tc.ExpectedTag == "" || strings.Contains(m.Tags, tc.ExpectedTag) {
					r.HitAt = i + 1
					r.Pass = true
					break
				}
			}
		}

		results = append(results, r)

		if verbose {
			status := "✅"
			if !r.Pass {
				status = "❌"
			}
			fmt.Printf("  %s [%s] %q → hit@%d state:%s score:%.3f (%dms)\n",
				status, tc.Category, tc.Query[:min(50, len(tc.Query))],
				r.HitAt, r.State, r.TopScore, r.LatencyMs)
		}
	}

	return summarise(results, topK), nil
}

func summarise(results []CaseResult, topK int) *Summary {
	s := &Summary{
		Results:   results,
		RecallAtK: map[int]float64{},
		RunAt:     time.Now().Format("2006-01-02 15:04:05"),
	}

	total := len(results)
	if total == 0 {
		return s
	}

	// recall@1, @3, @5
	for _, k := range []int{1, 3, 5} {
		hits := 0
		nonGap := 0
		for _, r := range results {
			if r.Case.ExpectedInTopK == 0 {
				continue // skip gap cases
			}
			nonGap++
			if r.HitAt > 0 && r.HitAt <= k {
				hits++
			}
		}
		if nonGap > 0 {
			s.RecallAtK[k] = float64(hits) / float64(nonGap) * 100
		}
	}

	// avg tokens + latency
	var totalTokens, totalLatency int64
	for _, r := range results {
		totalTokens += r.TokensUsed
		totalLatency += r.LatencyMs
	}
	s.AvgTokens = float64(totalTokens) / float64(total)
	s.AvgLatencyMs = float64(totalLatency) / float64(total)

	// gap accuracy
	gapTotal, gapHit := 0, 0
	for _, r := range results {
		if r.Case.ExpectedInTopK == 0 {
			gapTotal++
			if r.Pass {
				gapHit++
			}
		}
	}
	if gapTotal > 0 {
		s.GapAccuracy = float64(gapHit) / float64(gapTotal) * 100
	}

	return s
}

func Print(s *Summary, topK int) {
	total := len(s.Results)
	nonGap := 0
	passed := 0
	for _, r := range s.Results {
		if r.Case.ExpectedInTopK == 0 {
			continue
		}
		nonGap++
		if r.Pass {
			passed++
		}
	}

	fmt.Printf("\nBrain Benchmark — %d test cases  (%s)\n", total, s.RunAt)
	fmt.Println("────────────────────────────────────────────────────────")
	fmt.Printf("  Recall@1:      %5.1f%%  (%d/%d non-gap cases)\n", s.RecallAtK[1], int(s.RecallAtK[1]*float64(nonGap)/100), nonGap)
	fmt.Printf("  Recall@3:      %5.1f%%\n", s.RecallAtK[3])
	fmt.Printf("  Recall@5:      %5.1f%%\n", s.RecallAtK[5])
	fmt.Printf("  Gap detection: %5.1f%%  (confidence state accuracy)\n", s.GapAccuracy)
	fmt.Printf("  Avg tokens:    %5.0f   per query\n", s.AvgTokens)
	fmt.Printf("  Avg latency:   %5.0fms\n", s.AvgLatencyMs)

	// by category
	cats := map[string][2]int{}
	for _, r := range s.Results {
		if r.Case.ExpectedInTopK == 0 {
			continue
		}
		c := cats[r.Case.Category]
		c[1]++
		if r.Pass {
			c[0]++
		}
		cats[r.Case.Category] = c
	}
	fmt.Println("\nBy category:")
	for cat, c := range cats {
		pct := 0.0
		if c[1] > 0 {
			pct = float64(c[0]) / float64(c[1]) * 100
		}
		fmt.Printf("  %-12s %d/%d  (%.0f%%)\n", cat+":", c[0], c[1], pct)
	}
	fmt.Println()
}

func SaveBaseline(s *Summary, path string) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}

func LoadBaseline(path string) (*Summary, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Summary
	return &s, json.Unmarshal(data, &s)
}

func Compare(current, baseline *Summary) {
	fmt.Println("\nComparison vs baseline:")
	fmt.Println("────────────────────────────────────────────────────────")
	for _, k := range []int{1, 3, 5} {
		diff := current.RecallAtK[k] - baseline.RecallAtK[k]
		arrow := "→"
		if diff > 0 {
			arrow = "↑"
		} else if diff < 0 {
			arrow = "↓"
		}
		fmt.Printf("  Recall@%d: %.1f%% → %.1f%%  %s %.1f%%\n",
			k, baseline.RecallAtK[k], current.RecallAtK[k], arrow, diff)
	}
	tokenDiff := current.AvgTokens - baseline.AvgTokens
	fmt.Printf("  Tokens:   %.0f → %.0f  (Δ %.0f)\n",
		baseline.AvgTokens, current.AvgTokens, tokenDiff)
	fmt.Println()
}

// LoadCases exposes the benchmark test cases for external tools (e.g. the tuner).
func LoadCases() ([]TestCase, error) { return loadCases() }

func loadCases() ([]TestCase, error) {
	// BENCH_CASES env var allows brain-personal (or any instance) to use its own testcases
	paths := []string{
		os.Getenv("BENCH_CASES"),
		"internal/bench/testcases.json",
		"./testcases.json",
	}
	for _, p := range paths {
		if p == "" {
			continue
		}
		data, err := os.ReadFile(p)
		if err == nil {
			var cases []TestCase
			return cases, json.Unmarshal(data, &cases)
		}
	}
	return nil, fmt.Errorf("testcases.json not found — run from the brain/ directory or set BENCH_CASES=/path/to/testcases.json")
}

func queryRecall(client *http.Client, apiURL, query string, topK int) (*recallResponse, error) {
	u := fmt.Sprintf("%s/recall?q=%s&top_k=%d", apiURL, url.QueryEscape(query), topK)
	resp, err := client.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var r recallResponse
	return &r, json.Unmarshal(data, &r)
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
