package ops

import (
	"maps"
	"slices"

	"github.com/sdcio/data-server/pkg/tree/api"
	"github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/types"
)

// RemainingOwners returns, sorted, the owners whose values remain below e
// (e included) after the pending transaction, descending active choice cases
// only. An intent counts with any variant without the delete flag, so deleted
// intents, dropped leaves, orphan deletes and explicit deletes do not.
// Running counts only on leaves that remain; default and replace never count.
func RemainingOwners(e api.Entry) []string {
	set := map[string]struct{}{}
	collectRemainingOwners(e, set)
	return slices.Sorted(maps.Keys(set))
}

func collectRemainingOwners(e api.Entry, set map[string]struct{}) {
	lvs := e.GetLeafVariants()
	runningRemains := false
	for le := range lvs.Items() {
		switch le.Owner() {
		case consts.DefaultsIntentName, consts.ReplaceIntentName:
		case consts.RunningIntentName:
			runningRemains = true
		default:
			if !le.GetDeleteFlag() {
				set[le.Owner()] = struct{}{}
			}
		}
	}
	if runningRemains && lvs.RemainsToExist() {
		set[consts.RunningIntentName] = struct{}{}
	}
	for _, c := range e.GetChilds(types.DescendMethodActiveChilds) {
		collectRemainingOwners(c, set)
	}
}
