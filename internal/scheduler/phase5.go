package scheduler

import (
	"regexp"

	"brain/internal/store"
)

// Phase 5 scheduler helpers: write-time volatile-state detection (P27) and
// passthroughs for the L1 index (P25) and skill listing (P26).

// volatilePatterns match content that is predominantly ephemeral state — the kind
// the "No Volatile State" axiom says never to store as memory.
var volatilePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bpid\b[:\s#]*\d+`),                // "PID 85843", "pid: 123"
	regexp.MustCompile(`(?i)session[_ -]?id`),                 // session ids
	regexp.MustCompile(`/tmp/`),                               // throwaway temp paths
	regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}\b`), // full timestamp (date + time)
	regexp.MustCompile(`(?i)\b(currently|right now|as of now)\b.{0,30}\d`),
}

// looksVolatile flags SHORT content that is predominantly ephemeral. It is
// deliberately conservative: only short memories are checked, so a long durable
// fact that merely mentions a number or time is never flagged.
func looksVolatile(content string) bool {
	if len(content) > 200 {
		return false
	}
	for _, re := range volatilePatterns {
		if re.MatchString(content) {
			return true
		}
	}
	return false
}

// BuildIndex (P25) returns the self-describing brain index.
func (s *Scheduler) BuildIndex() string { return s.store.BuildIndex() }

// ListSkills (P26) returns active skill memories.
func (s *Scheduler) ListSkills(limit int) []store.Memory { return s.store.ListSkills(limit) }
