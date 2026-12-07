package validation

import (
	"slices"

	"github.com/sdcio/data-server/pkg/tree/api"
	"github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/ops"
	"github.com/sdcio/data-server/pkg/tree/types"
)

// findingOwners returns the owners a finding on the container, list or list
// entry e is reported under: every intent whose values remain below e, since
// that content makes e exist; else running when only running content remains;
// else the unattributed placeholder.
func findingOwners(e api.Entry) []string {
	owners := ops.RemainingOwners(e)
	intents := slices.DeleteFunc(slices.Clone(owners), func(o string) bool { return o == consts.RunningIntentName })
	switch {
	case len(intents) > 0:
		return intents
	case len(owners) > 0:
		return owners
	}
	return []string{consts.UnattributedOwnerName}
}

// leafOwners returns the owners a finding on the value lv of the leaf e is
// reported under: the owner of lv, or for a schema default the owners of the
// parent entry the default belongs to.
func leafOwners(e api.Entry, lv *api.LeafEntry) []string {
	if lv == nil || lv.Owner() == consts.DefaultsIntentName {
		return findingOwners(e.GetParent())
	}
	return []string{lv.Owner()}
}

// schemaDefectOwner returns the single owner of a schema defect found on e,
// such as an uncompilable expression: the owner of e's remaining value, or the
// unattributed placeholder for a default or an entry without a value.
func schemaDefectOwner(e api.Entry) string {
	lv := e.GetLeafVariants().GetRemaining()
	if lv == nil || lv.Owner() == consts.DefaultsIntentName {
		return consts.UnattributedOwnerName
	}
	return lv.Owner()
}

func sendToOwners(resultChan chan<- *types.ValidationResultEntry, owners []string, err error, typ types.ValidationResultEntryType) {
	for _, owner := range owners {
		resultChan <- types.NewValidationResultEntry(owner, err, typ)
	}
}
