package scheduler

import "testing"

func TestLooksVolatile(t *testing.T) {
	volatile := []string{
		"PID 85843 is the running server",
		"current session_id: abc-123",
		"output written to /tmp/scratch.log",
		"deployed at 2026-06-14 06:54 just now",
	}
	for _, c := range volatile {
		if !looksVolatile(c) {
			t.Errorf("expected volatile: %q", c)
		}
	}

	durable := []string{
		"ClickHouse 26.3 is the next LTS after 25.8",
		"the brain uses qwen3:8b via Ollama for embeddings",
		"ReplacingMergeTree dedupes on the sorting key during merges",
	}
	for _, c := range durable {
		if looksVolatile(c) {
			t.Errorf("did not expect volatile: %q", c)
		}
	}

	// A long fact that merely mentions a time is not flagged (length guard).
	long := "We decided on 2026-06-14 09:00 to adopt ReplacingMergeTree for the daily_customer pipeline because the Enum NULL trap was corrupting aggregates, and this remains the durable choice going forward across all zones and environments."
	if looksVolatile(long) {
		t.Error("long durable fact should not be flagged volatile")
	}
}
