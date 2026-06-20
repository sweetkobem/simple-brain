package store

import (
	"fmt"
	"sort"
	"strings"
)

// Phase 5 store methods: L1 self-describing index (P25), skill listing (P26),
// and dedup sanctity guard (P28). All pure-SQL / pure-Go — no LLM.

// ---- P25: L1 self-describing insight index --------------------------------

// BuildIndex returns an ultra-compact, self-describing map of what the brain knows:
// top topic tags (by frequency), available skills, and red-line rules/lessons.
// Keyword → pointer only; no how-to detail (the L1 discipline). Computed on demand
// from active memories — always fresh, cheap (one table scan).
func (s *Store) BuildIndex() string {
	// Topic tags by frequency.
	tagCounts := map[string]int{}
	rows, err := s.db.Query(`SELECT tags FROM memories WHERE valid_until IS NULL AND tags != ''`)
	if err == nil {
		for rows.Next() {
			var tags string
			if rows.Scan(&tags) != nil {
				continue
			}
			for _, t := range strings.Split(tags, ",") {
				t = strings.TrimSpace(strings.ToLower(t))
				if t == "" {
					continue
				}
				tagCounts[t]++
			}
		}
		rows.Close()
	}
	type tc struct {
		tag string
		n   int
	}
	tags := make([]tc, 0, len(tagCounts))
	for t, n := range tagCounts {
		tags = append(tags, tc{t, n})
	}
	sort.Slice(tags, func(i, j int) bool {
		if tags[i].n != tags[j].n {
			return tags[i].n > tags[j].n
		}
		return tags[i].tag < tags[j].tag
	})
	if len(tags) > 25 {
		tags = tags[:25]
	}

	var b strings.Builder
	b.WriteString("🧠 Brain Index — what I know (recall for specifics)\n\n")

	b.WriteString("Topics: ")
	parts := make([]string, len(tags))
	for i, t := range tags {
		parts[i] = fmt.Sprintf("%s(%d)", t.tag, t.n)
	}
	b.WriteString(strings.Join(parts, " "))
	b.WriteString("\n")

	// Skills (P26): trigger-keyword-bearing procedures.
	if skills := s.ListSkills(15); len(skills) > 0 {
		b.WriteString("\nSkills:\n")
		for _, m := range skills {
			b.WriteString("  - " + shortID(m.ID) + " — " + firstLine(m.Content, 80) + "\n")
		}
	}

	// Red-line rules / lessons.
	rules := s.queryStrings(`SELECT content FROM memories
		WHERE valid_until IS NULL AND (tags LIKE '%rule%' OR tags LIKE '%lesson%')
		ORDER BY times_hit DESC LIMIT 8`)
	if len(rules) > 0 {
		b.WriteString("\nRules:\n")
		for _, r := range rules {
			b.WriteString("  • " + firstLine(r, 100) + "\n")
		}
	}

	return strings.TrimRight(b.String(), "\n")
}

// shortID returns the first 8 chars of an id (UUIDs), or the whole id if shorter.
func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// firstLine returns the first line of s, capped at max chars.
func firstLine(s string, max int) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if len(s) > max {
		return s[:max] + "…"
	}
	return s
}

// ---- P26: skill / SOP layer ------------------------------------------------

// ListSkills returns active memories tagged "skill", newest first.
func (s *Store) ListSkills(limit int) []Memory {
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	rows, err := s.db.Query(`SELECT id, content, source, tags, created_at, times_hit, confidence_state, confidence_score
		FROM memories WHERE valid_until IS NULL AND tags LIKE '%skill%'
		ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		var m Memory
		if rows.Scan(&m.ID, &m.Content, &m.Source, &m.Tags, &m.CreatedAt, &m.TimesHit, &m.ConfidenceState, &m.ConfidenceScore) == nil {
			out = append(out, m)
		}
	}
	return out
}

// ---- P28: dedup sanctity guard ---------------------------------------------

// DedupProtected reports whether the NEW memory must NOT be dropped by semantic
// dedup against an existing match — true when the new memory is a skill or carries
// strictly higher source-trust than the match. Enforces "Sanctity of Verified Data":
// a just-confirmed fact is never silently discarded in favour of a lower-trust dupe.
func (s *Store) DedupProtected(newID, matchID string) bool {
	newTier, newTags := s.tierTags(newID)
	matchTier, _ := s.tierTags(matchID)
	if strings.Contains(strings.ToLower(newTags), "skill") {
		return true
	}
	return TrustMultiplierFor(newTier) > TrustMultiplierFor(matchTier)
}

// tierTags fetches the source_tier and tags for a memory id.
func (s *Store) tierTags(id string) (tier, tags string) {
	_ = s.db.QueryRow(`SELECT source_tier, tags FROM memories WHERE id = ?`, id).Scan(&tier, &tags)
	return tier, tags
}
