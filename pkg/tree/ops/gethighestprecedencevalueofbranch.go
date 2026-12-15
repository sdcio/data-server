package ops

import (
	"github.com/sdcio/data-server/pkg/tree/api"
	"github.com/sdcio/data-server/pkg/tree/types"
)

// GetHighestPrecedenceValueOfBranch goes through all the child branches to find the
// winning precedence for the entire branch and returns it.
// types.LowestPrecedence is returned if the branch holds no matching values.
func GetHighestPrecedenceValueOfBranch(e api.Entry, filter api.HighestPrecedenceFilter) types.Precedence {
	highestPrecedence := types.LowestPrecedence

	// Check all child branches (zero-allocation iteration)
	e.GetChildMap().ForEach(func(_ string, child api.Entry) {
		if childPrecedence := GetHighestPrecedenceValueOfBranch(child, filter); childPrecedence.Wins(highestPrecedence) {
			highestPrecedence = childPrecedence
		}
	})

	// Check leaf variants
	if val := e.GetLeafVariants().GetHighestPrecedenceValue(filter); val.Wins(highestPrecedence) {
		highestPrecedence = val
	}

	return highestPrecedence
}
