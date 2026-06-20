// Package tune implements Phase 17 self-tuning of retrieval boost weights.
// It treats the recall benchmark as a fitness function and searches the weight
// space by coordinate descent, then PROPOSES a config change — it never writes
// config itself. Tuning runs SearchHybrid directly (text-only, no embeddings,
// no hit increments) so it has no side effects on the store.
package tune

import (
	"fmt"
	"strings"

	"brain/internal/bench"
	"brain/internal/config"
	"brain/internal/store"
)

type weights struct {
	Recency            float64
	Popularity         float64
	TagBoost           float64
	DecayLambda        float64
	DecayLambdaBoosted float64
}

func (w weights) boost(tags []string) store.BoostConfig {
	return store.BoostConfig{
		RecencyWeight:      w.Recency,
		PopularityWeight:   w.Popularity,
		TagBoostFactor:     w.TagBoost,
		BoostedTags:        tags,
		DecayLambda:        w.DecayLambda,
		DecayLambdaBoosted: w.DecayLambdaBoosted,
	}
}

// Run searches for boost weights that improve Recall@K on the benchmark and
// prints a proposed config diff. It does not modify any configuration.
func Run(st *store.Store, cfg *config.Config, topK int) error {
	cases, err := bench.LoadCases()
	if err != nil {
		return err
	}
	scored := make([]bench.TestCase, 0, len(cases))
	for _, c := range cases {
		if c.ExpectedInTopK > 0 { // skip gap cases — they have no positive target
			scored = append(scored, c)
		}
	}
	if len(scored) == 0 {
		return fmt.Errorf("no non-gap benchmark cases to tune against")
	}

	tags := cfg.Search.BoostedTags
	base := weights{
		Recency:            cfg.Search.RecencyWeight,
		Popularity:         cfg.Search.PopularityWeight,
		TagBoost:           cfg.Search.TagBoostFactor,
		DecayLambda:        cfg.Search.DecayLambda,
		DecayLambdaBoosted: cfg.Search.DecayLambdaBoosted,
	}
	score := func(w weights) float64 { return recallAtK(st, scored, w.boost(tags), topK) }

	baseScore := score(base)
	best, bestScore := base, baseScore

	axes := []struct {
		name string
		set  func(*weights, float64)
		cand []float64
	}{
		{"recency_weight", func(w *weights, v float64) { w.Recency = v }, []float64{0, 0.15, 0.3, 0.45, 0.6}},
		{"popularity_weight", func(w *weights, v float64) { w.Popularity = v }, []float64{0, 0.1, 0.2, 0.3, 0.4}},
		{"tag_boost_factor", func(w *weights, v float64) { w.TagBoost = v }, []float64{1.0, 1.25, 1.5, 1.75, 2.0}},
		{"decay_lambda", func(w *weights, v float64) { w.DecayLambda = v }, []float64{0, 0.001, 0.003, 0.006, 0.01}},
	}

	for _, ax := range axes {
		localBest, localScore := best, bestScore
		for _, v := range ax.cand {
			trial := best
			ax.set(&trial, v)
			if sc := score(trial); sc > localScore {
				localScore, localBest = sc, trial
			}
		}
		best, bestScore = localBest, localScore
	}

	printProposal(base, best, baseScore, bestScore, len(scored), topK)
	return nil
}

// recallAtK measures the fraction of non-gap cases whose expected tag appears
// within the top expected_in_top_k results.
func recallAtK(st *store.Store, cases []bench.TestCase, boost store.BoostConfig, topK int) float64 {
	hits := 0
	for _, c := range cases {
		res, err := st.SearchHybrid(c.Query, topK, boost, nil)
		if err != nil {
			continue
		}
		k := c.ExpectedInTopK
		if k > topK {
			k = topK
		}
		for i, m := range res {
			if i >= k {
				break
			}
			if c.ExpectedTag == "" || strings.Contains(m.Tags, c.ExpectedTag) {
				hits++
				break
			}
		}
	}
	if len(cases) == 0 {
		return 0
	}
	return float64(hits) / float64(len(cases)) * 100
}

func printProposal(base, best weights, baseScore, bestScore float64, nCases, topK int) {
	fmt.Printf("\nBrain Weight Tuner — Recall@%d over %d non-gap cases\n", topK, nCases)
	fmt.Println("────────────────────────────────────────────────────────")
	fmt.Printf("  Current weights → %.1f%%\n", baseScore)
	fmt.Printf("  Tuned weights   → %.1f%%   (Δ %+.1f%%)\n\n", bestScore, bestScore-baseScore)

	if bestScore <= baseScore {
		fmt.Println("  No improvement found — current weights are already best on this benchmark.")
		fmt.Println("  (Grow internal/bench/testcases.json for a more reliable signal.)")
		fmt.Println()
		return
	}

	fmt.Println("  Proposed config (review before applying — the tuner does NOT write config):")
	fmt.Println()
	fmt.Println("  search:")
	line := func(name string, cur, prop float64) {
		marker := ""
		if cur != prop {
			marker = fmt.Sprintf("   # was %.3g", cur)
		}
		fmt.Printf("    %-20s %.3g%s\n", name+":", prop, marker)
	}
	line("recency_weight", base.Recency, best.Recency)
	line("popularity_weight", base.Popularity, best.Popularity)
	line("tag_boost_factor", base.TagBoost, best.TagBoost)
	line("decay_lambda", base.DecayLambda, best.DecayLambda)
	fmt.Println()
}
