package store

// Source-trust tiers (Phase 16). Each memory carries a source_tier that reflects
// how much the brain should trust its origin. The tier is applied as a final
// multiplier on the RRF score inside SearchHybrid — but only when trust is
// enabled (BoostConfig.TrustEnabled), so the default ranking is unchanged.
const (
	TierOwnerConfirmed = "owner-confirmed" // user/agent saved it deliberately via remember()
	TierPrimary        = "primary"         // arXiv, official docs, source code
	TierDerived        = "derived"         // consolidation/abstraction/extraction output (neutral)
	TierAutoWeb        = "auto-web"         // gap-filler / web scrape
	TierUnverified     = "unverified"       // flagged by the consistency auditor
)

// trustMultiplier maps a source tier to its score multiplier. An unknown or
// empty tier falls back to the neutral derived weight (1.0).
var trustMultiplier = map[string]float64{
	TierOwnerConfirmed: 1.30,
	TierPrimary:        1.15,
	TierDerived:        1.00,
	TierAutoWeb:        0.80,
	TierUnverified:     0.60,
}

// TrustMultiplierFor returns the multiplier for a tier, defaulting to 1.0.
func TrustMultiplierFor(tier string) float64 {
	if m, ok := trustMultiplier[tier]; ok {
		return m
	}
	return 1.0
}
