package jev

import (
	"fmt"
	"math"
)

// ValidateChoice enforces strict probability distribution and choice invariants
// matching jev-ultrafast's validate_choice contract.
func ValidateChoice(ans Answer, validIDs map[string]struct{}) error {
	if len(validIDs) == 0 {
		return fmt.Errorf("invalid decision response: no valid candidate IDs")
	}
	if _, ok := validIDs[ans.Choice]; !ok {
		return fmt.Errorf("invalid decision response: choice %q not in valid set", ans.Choice)
	}
	if len(ans.Probabilities) != len(validIDs) {
		return fmt.Errorf("invalid decision response: probability key count %d != %d", len(ans.Probabilities), len(validIDs))
	}
	if math.IsNaN(ans.Confidence) || math.IsInf(ans.Confidence, 0) || ans.Confidence < 0 || ans.Confidence > 1 {
		return fmt.Errorf("invalid decision response: invalid confidence %v", ans.Confidence)
	}

	var sum, maxProb float64
	for id, prob := range ans.Probabilities {
		if _, ok := validIDs[id]; !ok {
			return fmt.Errorf("invalid decision response: unexpected probability key %q", id)
		}
		if math.IsNaN(prob) || math.IsInf(prob, 0) || prob < 0 || prob > 1 {
			return fmt.Errorf("invalid decision response: invalid probability %v for %q", prob, id)
		}
		sum += prob
		if prob > maxProb {
			maxProb = prob
		}
	}
	if math.Abs(sum-1.0) >= 0.02 {
		return fmt.Errorf("invalid decision response: probabilities sum to %v (expected ~1.0)", sum)
	}
	chosenProb := ans.Probabilities[ans.Choice]
	if chosenProb < maxProb-1e-6 {
		return fmt.Errorf("invalid decision response: chosen %q probability %v < max %v", ans.Choice, chosenProb, maxProb)
	}
	return nil
}
