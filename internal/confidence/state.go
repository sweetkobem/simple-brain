// Package confidence implements the SMART confidence state machine for brain memories.
//
// States (in ascending confidence order):
//
//	new         (0.25) — freshly ingested, never recalled
//	tentative   (0.50) — recalled at least once, no contradiction found
//	established (0.75) — recalled 3+ times and at least 3 days old
//	authoritative (1.0) — recalled 10+ times and at least 14 days old
//	deprecated  (0.00) — superseded by a reconsolidation update; excluded from recall
//
// Transitions are triggered by:
//   - IncrementHit  → new→tentative, tentative→established (age permitting)
//   - Nightly sweep → established→authoritative, tentative→established (age permitting)
//   - Reconsolidation update → old memory → deprecated
package confidence

const (
	StateNew           = "new"
	StateTentative     = "tentative"
	StateEstablished   = "established"
	StateAuthoritative = "authoritative"
	StateDeprecated    = "deprecated"

	ScoreNew           = 0.25
	ScoreTentative     = 0.50
	ScoreEstablished   = 0.75
	ScoreAuthoritative = 1.00
	ScoreDeprecated    = 0.00
)

// Multiplier is applied to the RRF score inside SearchHybrid.
// deprecated → 0.0 effectively excludes the memory from results.
var Multiplier = map[string]float64{
	StateNew:           0.85,
	StateTentative:     1.00,
	StateEstablished:   1.10,
	StateAuthoritative: 1.30,
	StateDeprecated:    0.00,
}

// Thresholds controls when each state transition fires.
type Thresholds struct {
	TentativeMinHits     int     // hits to leave new         (default 1)
	EstablishedMinHits   int     // hits to leave tentative    (default 3)
	EstablishedMinDays   float64 // age  to leave tentative    (default 3)
	AuthoritativeMinHits int     // hits to leave established  (default 10)
	AuthoritativeMinDays float64 // age  to leave established  (default 14)
}

// Default thresholds used when no config overrides are supplied.
var Default = Thresholds{
	TentativeMinHits:     1,
	EstablishedMinHits:   3,
	EstablishedMinDays:   3,
	AuthoritativeMinHits: 10,
	AuthoritativeMinDays: 14,
}

// ScoreFor returns the numeric confidence score for a state string.
func ScoreFor(state string) float64 {
	switch state {
	case StateNew:
		return ScoreNew
	case StateTentative:
		return ScoreTentative
	case StateEstablished:
		return ScoreEstablished
	case StateAuthoritative:
		return ScoreAuthoritative
	case StateDeprecated:
		return ScoreDeprecated
	default:
		return ScoreNew
	}
}

// Transition returns the next state and score given the current state, hit count,
// and age in days. Returns the unchanged state if no transition applies.
// deprecated memories never transition forward.
func Transition(current string, hits int, ageDays float64, t Thresholds) (state string, score float64) {
	switch current {
	case StateNew:
		if hits >= t.TentativeMinHits {
			return StateTentative, ScoreTentative
		}
	case StateTentative:
		if hits >= t.EstablishedMinHits && ageDays >= t.EstablishedMinDays {
			return StateEstablished, ScoreEstablished
		}
	case StateEstablished:
		if hits >= t.AuthoritativeMinHits && ageDays >= t.AuthoritativeMinDays {
			return StateAuthoritative, ScoreAuthoritative
		}
	}
	return current, ScoreFor(current)
}
