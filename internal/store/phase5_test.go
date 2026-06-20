package store

import (
	"strings"
	"testing"
)

// --- P28: dedup sanctity guard ---

func TestDedupProtected_HigherTrustAndSkills(t *testing.T) {
	st := newTestStore(t)
	st.SaveWithTier("owner", "owner confirmed fact about clickhouse", "", "", TierOwnerConfirmed)
	st.SaveWithTier("web", "scraped fact about clickhouse", "", "", TierAutoWeb)
	st.SaveWithTier("skill1", "how to upgrade clickhouse safely", "", "skill", TierDerived)

	// New owner-confirmed memory must NOT be dropped in favour of a lower-trust web dupe.
	if !st.DedupProtected("owner", "web") {
		t.Error("owner-confirmed should be protected against auto-web match")
	}
	// The reverse: a low-trust new memory against a higher-trust match is droppable.
	if st.DedupProtected("web", "owner") {
		t.Error("auto-web should NOT be protected against owner-confirmed match")
	}
	// A skill is always protected regardless of tiers.
	if !st.DedupProtected("skill1", "owner") {
		t.Error("skill should always be protected")
	}
	// Equal tier (no skill) → not protected (genuine dedup allowed).
	st.SaveWithTier("owner2", "another owner fact", "", "", TierOwnerConfirmed)
	if st.DedupProtected("owner2", "owner") {
		t.Error("equal-tier non-skill should be droppable")
	}
}

// --- P25: self-describing index ---

func TestBuildIndex_SurfacesTopicsSkillsRules(t *testing.T) {
	st := newTestStore(t)
	st.SaveWithTier("m1", "clickhouse mergetree notes", "", "clickhouse", TierOwnerConfirmed)
	st.SaveWithTier("m2", "more clickhouse stuff", "", "clickhouse", TierOwnerConfirmed)
	st.SaveWithTier("s1", "SOP: restart the brain = kill + ./brain serve", "", "skill", TierOwnerConfirmed)
	st.SaveWithTier("r1", "always verify before claiming", "", "rule", TierOwnerConfirmed)

	idx := st.BuildIndex()
	if !strings.Contains(idx, "clickhouse") {
		t.Errorf("index missing top topic 'clickhouse':\n%s", idx)
	}
	if !strings.Contains(idx, "Skills:") || !strings.Contains(strings.ToLower(idx), "restart the brain") {
		t.Errorf("index missing skills section:\n%s", idx)
	}
	if !strings.Contains(idx, "Rules:") || !strings.Contains(idx, "verify before claiming") {
		t.Errorf("index missing rules section:\n%s", idx)
	}
}

// --- P26: skill listing ---

func TestListSkills(t *testing.T) {
	st := newTestStore(t)
	st.SaveWithTier("sk1", "skill one", "", "skill", TierOwnerConfirmed)
	st.SaveWithTier("plain", "not a skill", "", "fact", TierOwnerConfirmed)

	skills := st.ListSkills(10)
	if len(skills) != 1 || skills[0].ID != "sk1" {
		t.Fatalf("expected exactly the skill memory, got %+v", skills)
	}
}
