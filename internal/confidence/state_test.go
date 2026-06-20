package confidence

import (
	"testing"
)

// --- ScoreFor ---

func TestScoreFor_KnownStates(t *testing.T) {
	cases := []struct {
		state string
		want  float64
	}{
		{StateNew, ScoreNew},
		{StateTentative, ScoreTentative},
		{StateEstablished, ScoreEstablished},
		{StateAuthoritative, ScoreAuthoritative},
		{StateDeprecated, ScoreDeprecated},
	}
	for _, c := range cases {
		got := ScoreFor(c.state)
		if got != c.want {
			t.Errorf("ScoreFor(%q) = %v, want %v", c.state, got, c.want)
		}
	}
}

func TestScoreFor_UnknownState_ReturnsNew(t *testing.T) {
	if got := ScoreFor("unknown"); got != ScoreNew {
		t.Errorf("ScoreFor(unknown) = %v, want %v", got, ScoreNew)
	}
}

// --- Multiplier map ---

func TestMultiplier_DeprecatedIsZero(t *testing.T) {
	if Multiplier[StateDeprecated] != 0.0 {
		t.Errorf("deprecated multiplier must be 0, got %v", Multiplier[StateDeprecated])
	}
}

func TestMultiplier_AuthoritativeHighest(t *testing.T) {
	if Multiplier[StateAuthoritative] <= Multiplier[StateEstablished] {
		t.Error("authoritative multiplier must be > established")
	}
	if Multiplier[StateEstablished] <= Multiplier[StateTentative] {
		t.Error("established multiplier must be > tentative")
	}
	if Multiplier[StateTentative] <= Multiplier[StateNew] {
		t.Error("tentative multiplier must be > new")
	}
}

// --- Transition ---

func TestTransition_NewToTentative_OnFirstHit(t *testing.T) {
	state, score := Transition(StateNew, 1, 0, Default)
	if state != StateTentative {
		t.Errorf("expected tentative, got %q", state)
	}
	if score != ScoreTentative {
		t.Errorf("expected score %v, got %v", ScoreTentative, score)
	}
}

func TestTransition_NewStaysNew_ZeroHits(t *testing.T) {
	state, _ := Transition(StateNew, 0, 100, Default)
	if state != StateNew {
		t.Errorf("new with 0 hits should stay new, got %q", state)
	}
}

func TestTransition_TentativeToEstablished_HitsAndAge(t *testing.T) {
	state, score := Transition(StateTentative, 3, 3, Default)
	if state != StateEstablished {
		t.Errorf("expected established, got %q", state)
	}
	if score != ScoreEstablished {
		t.Errorf("expected score %v, got %v", ScoreEstablished, score)
	}
}

func TestTransition_TentativeStays_InsufficientHits(t *testing.T) {
	state, _ := Transition(StateTentative, 2, 10, Default)
	if state != StateTentative {
		t.Errorf("tentative with 2 hits should stay tentative, got %q", state)
	}
}

func TestTransition_TentativeStays_InsufficientAge(t *testing.T) {
	state, _ := Transition(StateTentative, 5, 1, Default)
	if state != StateTentative {
		t.Errorf("tentative with age=1 should stay tentative, got %q", state)
	}
}

func TestTransition_EstablishedToAuthoritative(t *testing.T) {
	state, score := Transition(StateEstablished, 10, 14, Default)
	if state != StateAuthoritative {
		t.Errorf("expected authoritative, got %q", state)
	}
	if score != ScoreAuthoritative {
		t.Errorf("expected score %v, got %v", ScoreAuthoritative, score)
	}
}

func TestTransition_EstablishedStays_InsufficientHits(t *testing.T) {
	state, _ := Transition(StateEstablished, 9, 30, Default)
	if state != StateEstablished {
		t.Errorf("established with 9 hits should stay established, got %q", state)
	}
}

func TestTransition_EstablishedStays_InsufficientAge(t *testing.T) {
	state, _ := Transition(StateEstablished, 20, 13, Default)
	if state != StateEstablished {
		t.Errorf("established with age=13 should stay established, got %q", state)
	}
}

func TestTransition_AuthoritativeNeverAdvances(t *testing.T) {
	state, _ := Transition(StateAuthoritative, 1000, 9999, Default)
	if state != StateAuthoritative {
		t.Errorf("authoritative should not advance, got %q", state)
	}
}

func TestTransition_DeprecatedNeverAdvances(t *testing.T) {
	state, _ := Transition(StateDeprecated, 1000, 9999, Default)
	if state != StateDeprecated {
		t.Errorf("deprecated should never advance, got %q", state)
	}
}

func TestTransition_CustomThresholds(t *testing.T) {
	custom := Thresholds{
		TentativeMinHits:     2,
		EstablishedMinHits:   5,
		EstablishedMinDays:   7,
		AuthoritativeMinHits: 20,
		AuthoritativeMinDays: 30,
	}
	// Should NOT promote with 1 hit under custom thresholds
	state, _ := Transition(StateNew, 1, 0, custom)
	if state != StateNew {
		t.Errorf("1 hit should not reach tentative with custom min=2, got %q", state)
	}
	// Should promote at 2 hits
	state, _ = Transition(StateNew, 2, 0, custom)
	if state != StateTentative {
		t.Errorf("2 hits should reach tentative with custom min=2, got %q", state)
	}
}
