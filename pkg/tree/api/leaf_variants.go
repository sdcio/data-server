package api

import (
	"context"
	"iter"
	"sync"

	treeconsts "github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/types"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

type LeafVariants struct {
	les         LeafVariantSlice
	lesMutex    sync.RWMutex
	tc          TreeContext
	parentEntry Entry
}

func NewLeafVariants(tc TreeContext, parentEnty Entry) *LeafVariants {
	return &LeafVariants{
		les:         make(LeafVariantSlice, 0, 2),
		tc:          tc,
		parentEntry: parentEnty,
	}
}

func (lv *LeafVariants) AddWithStats(le *LeafEntry, stats *types.ImportStats) {
	if leafVariant := lv.GetByOwner(le.Owner()); leafVariant != nil {
		if leafVariant.Update.Equal(le.Update) {
			// it seems like the element was not deleted, so drop the delete flag
			leafVariant.DropDeleteFlag()
		} else {
			// if a leafentry of the same owner exists with different value, mark it for update
			leafVariant.MarkUpdate(le.Update)
			stats.IncrementUpdated()

		}
	} else {
		lv.lesMutex.Lock()
		defer lv.lesMutex.Unlock()
		// if LeafVaraint with same owner does not exist, add the new entry
		lv.les = append(lv.les, le)
		stats.IncrementNew()
	}
}

func (lv *LeafVariants) Add(le *LeafEntry) {
	lv.AddWithStats(le, nil)
}

// Items iterator for the LeafVariants
func (lv *LeafVariants) Items() iter.Seq[*LeafEntry] {
	return func(yield func(*LeafEntry) bool) {
		lv.lesMutex.RLock()
		defer lv.lesMutex.RUnlock()
		for _, v := range lv.les {
			if !yield(v) {
				return
			}
		}
	}
}

func (lv *LeafVariants) Length() int {
	lv.lesMutex.RLock()
	defer lv.lesMutex.RUnlock()
	return len(lv.les)
}

func (lv *LeafVariants) CanDeleteBranch(keepDefault bool) bool {
	lv.lesMutex.RLock()
	defer lv.lesMutex.RUnlock()

	// only procede if we have leave variants
	if len(lv.les) == 0 {
		return true
	}

	if lv.explicitDeleteWins() {
		return true
	}

	// go through all variants
	for _, l := range lv.les {
		// if the LeafVariant is not owned by running or default
		if l.Owner() != treeconsts.DefaultsIntentName || keepDefault {
			// then we need to check that it remains, so not Delete Flag set or DeleteOnylIntended Flags set [which results in not doing a delete towards the device]
			if l.GetDeleteOnlyIntendedFlag() || !l.GetDeleteFlag() {
				// then this entry should not be deleted
				return false
			}
		}
	}
	return true
}

// RemoveDeletedByOwner removes and returns the LeafEntry owned by the given owner if it is marked for deletion.
func (lv *LeafVariants) RemoveDeletedByOwner(owner string) *LeafEntry {
	lv.lesMutex.Lock()
	defer lv.lesMutex.Unlock()
	for i, l := range lv.les {
		if l.Owner() == owner && l.GetDeleteFlag() {
			// Remove element from slice
			lv.les = append(lv.les[:i], lv.les[i+1:]...)
			return l
		}
	}
	return nil
}

// explicitDeleteWins reports whether an explicit delete ranks highest among the
// non-default variants that remain once pending deletes are applied.
// Variants marked for deletion, including orphan deletes, do not remain.
// Expects the caller to hold the read lock on lesMutex.
func (lv *LeafVariants) explicitDeleteWins() bool {
	var highest *LeafEntry
	for _, l := range lv.les {
		if l.Owner() == treeconsts.DefaultsIntentName || l.GetDeleteFlag() && !l.GetExplicitDeleteFlag() {
			continue
		}
		if highest == nil || l.Precedence().Wins(highest.Precedence()) {
			highest = l
		}
	}
	return highest != nil && highest.GetExplicitDeleteFlag()
}

// checkOnlyRunningAndMaybeDefault checks if only running and maybe default LeafVariants exist
// Expects the caller to hold the read lock on lesMutex.
func (lv *LeafVariants) checkOnlyRunningAndMaybeDefault() bool {
	if len(lv.les) == 1 && lv.les[0].Owner() == treeconsts.RunningIntentName {
		return true
	}

	// check if only running and default exist
	hasRunning := false
	hasDefault := false
	if len(lv.les) == 2 {
		for _, l := range lv.les {
			switch l.Owner() {
			case treeconsts.RunningIntentName:
				hasRunning = true
			case treeconsts.DefaultsIntentName:
				hasDefault = true
			}
		}
	}
	return hasRunning && hasDefault
}

// CanDelete returns true if leafValues exist that are not owned by default or running that do not have the DeleteFlag set [or if delete is set, also the DeleteOnlyIntendedFlag set]
func (lv *LeafVariants) CanDelete() bool {
	lv.lesMutex.RLock()
	defer lv.lesMutex.RUnlock()
	return lv.canDelete()
}

// canDelete expects the caller to hold the read lock on lesMutex.
func (lv *LeafVariants) canDelete() bool {
	// only procede if we have leave variants
	if len(lv.les) == 0 {
		return true
	}

	// if we have runnig and only running (or default in addition) we should not delete
	if lv.checkOnlyRunningAndMaybeDefault() {
		return false
	}

	if lv.explicitDeleteWins() {
		return true
	}

	// go through all variants
	for _, l := range lv.les {
		// if the LeafVariant is not owned by running or default
		if l.Owner() != treeconsts.RunningIntentName && l.Owner() != treeconsts.DefaultsIntentName && !l.GetExplicitDeleteFlag() {
			// then we need to check that it remains, so not Delete Flag set or DeleteOnylIntended Flags set [which results in not doing a delete towards the device]
			if l.GetDeleteOnlyIntendedFlag() || !l.GetDeleteFlag() {
				// then this entry should not be deleted
				return false
			}
		}
	}
	return true
}

// ShouldDelete evaluates the LeafVariants and indicates if the overall result is, that the Entry referencing these
// LeafVariants is explicitly to be deleted. Meaning there are no other LeafVariants remaining after the pending action, that
// any LeafVariant other then Running or Defaults exist.
func (lv *LeafVariants) ShouldDelete() bool {
	lv.lesMutex.RLock()
	defer lv.lesMutex.RUnlock()
	// only procede if we have leave variants
	if len(lv.les) == 0 {
		return false
	}

	// if there is no running, no need to delete
	if lv.getRunning() == nil {
		return false
	}

	if lv.explicitDeleteWins() {
		return true
	}

	foundOtherThenRunningAndDefault := false
	// go through all variants
	for _, l := range lv.les {
		// if an entry exists that is not owned by running or default,
		if l.Owner() == treeconsts.RunningIntentName || l.Owner() == treeconsts.DefaultsIntentName {
			continue
		}
		foundOtherThenRunningAndDefault = true

		// if an entry exists that has
		// the only intended flag set or not the Delete Flag and is not owned by default and not owned by running
		if l.GetDeleteOnlyIntendedFlag() || !l.GetDeleteFlag() {
			// then this entry should not be deleted
			return false
		}
	}
	return foundOtherThenRunningAndDefault
}

func (lv *LeafVariants) RemainsToExist() bool {
	lv.lesMutex.RLock()
	defer lv.lesMutex.RUnlock()
	// only procede if we have leave variants
	if len(lv.les) == 0 {
		return false
	}

	if lv.explicitDeleteWins() {
		return false
	}

	runningExists := false
	deleteExists := false
	// go through all variants
	for _, l := range lv.les {
		switch l.Owner() {
		case treeconsts.RunningIntentName:
			runningExists = true
			continue
		case treeconsts.DefaultsIntentName:
			continue
		}
		// If an entry exists that does not have the delete flag set, OR is
		// only being removed from the intended store (orphan delete: the
		// device value stays unchanged), then a remaining LeafVariant exists.
		// This keeps RemainsToExist() consistent with CanDelete()/ShouldDelete()
		// which already treat DeleteOnlyIntended as "stays on device".
		if !l.GetDeleteFlag() || l.GetDeleteOnlyIntendedFlag() {
			return true
		}
		deleteExists = true
	}

	if deleteExists {
		return false
	}
	// defaults alone do not make the leaf exist
	return runningExists
}

// GetHighestPrecedenceValue returns the Precedence of the winning non-default
// LeafEntry accepted by filter, or types.LowestPrecedence if there is none.
func (lv *LeafVariants) GetHighestPrecedenceValue(filter HighestPrecedenceFilter) types.Precedence {
	lv.lesMutex.RLock()
	defer lv.lesMutex.RUnlock()
	result := types.LowestPrecedence
	for _, e := range lv.les {
		if filter(e) && e.Owner() != treeconsts.DefaultsIntentName && e.Precedence().Wins(result) {
			result = e.Precedence()
		}
	}
	return result
}

func (lv *LeafVariants) DeepCopy(tc TreeContext, parent Entry) *LeafVariants {
	result := &LeafVariants{
		lesMutex:    sync.RWMutex{},
		tc:          tc,
		les:         make([]*LeafEntry, 0, len(lv.les)),
		parentEntry: parent,
	}

	lv.lesMutex.RLock()
	defer lv.lesMutex.RUnlock()
	for _, x := range lv.les {
		result.Add(x.DeepCopy(parent))
	}

	return result
}

// checkReturnDefault checks if defaults are allowed and if the given LeafEntry is owned by default
func checkNotDefaultAllowedButIsDefaultOwner(le *LeafEntry, includeDefaults bool) bool {
	return !includeDefaults && le.Owner() == treeconsts.DefaultsIntentName
}

func checkExistsAndDeleteFlagSet(le *LeafEntry) bool {
	return le != nil && le.GetDeleteFlag()
}

func checkNewOrUpdateFlagSet(le *LeafEntry) bool {
	return le.GetNewFlag() || le.GetUpdateFlag()
}

func (lv *LeafVariants) GetRunning() *LeafEntry {
	lv.lesMutex.RLock()
	defer lv.lesMutex.RUnlock()
	return lv.getRunning()
}

// getRunning expects the caller to hold the read lock on lesMutex.
func (lv *LeafVariants) getRunning() *LeafEntry {
	for _, e := range lv.les {
		if e.Owner() == treeconsts.RunningIntentName {
			return e
		}
	}
	return nil
}

// GetHighesNewUpdated returns the LeafEntry with the highes priority
// nil if no leaf entry exists.
func (lv *LeafVariants) GetHighestPrecedence(onlyNewOrUpdated bool, includeDefaults bool, includeExplicitDelete bool) *LeafEntry {
	lv.lesMutex.RLock()
	defer lv.lesMutex.RUnlock()
	if len(lv.les) == 0 {
		return nil
	}
	if onlyNewOrUpdated && lv.canDelete() {
		return nil
	}

	// highest is the overall winner; remaining is the winner among the
	// variants that stay once pending deletes are applied, used when
	// highest is marked for deletion
	var highest, remaining *LeafEntry
	for _, e := range lv.les {
		if highest == nil || e.Precedence().Wins(highest.Precedence()) {
			highest = e
		}
		if e.GetDeleteFlag() || e.Owner() == treeconsts.RunningIntentName || checkNotDefaultAllowedButIsDefaultOwner(e, includeDefaults) {
			continue
		}
		if remaining == nil || e.Precedence().Wins(remaining.Precedence()) {
			remaining = e
		}
	}

	if highest == nil || highest.GetExplicitDeleteFlag() && !includeExplicitDelete {
		return nil
	}

	// do not include defaults loaded at validation time
	if checkNotDefaultAllowedButIsDefaultOwner(highest, includeDefaults) {
		return nil
	}

	// if it does not matter if the highes update is also
	// New or Updated return it
	if !onlyNewOrUpdated {
		return highest
	}

	// if the highes is not marked for deletion and new or updated (=PrioChanged) return it
	if !checkExistsAndDeleteFlagSet(highest) {
		if checkNewOrUpdateFlagSet(highest) || lv.highestIsUnequalRunning(highest) {
			return highest
		}
		return nil
	}
	// otherwise the next remaining intent takes over, nil if there is none
	return remaining
}

// GetRemaining returns the variant whose value the leaf holds after the pending
// transaction, skipping variants being removed. A leaf that does not remain
// yields its schema default, or nil. Otherwise it is the highest-precedence
// variant without the delete flag (a remaining intent, else running), or, when
// only orphan deletes keep the leaf, the highest orphan-deleted variant.
func (lv *LeafVariants) GetRemaining() *LeafEntry {
	if !lv.RemainsToExist() {
		return lv.GetByOwner(treeconsts.DefaultsIntentName)
	}
	lv.lesMutex.RLock()
	defer lv.lesMutex.RUnlock()
	var remaining, orphaned *LeafEntry
	for _, l := range lv.les {
		switch {
		case !l.GetDeleteFlag():
			if remaining == nil || l.Precedence().Wins(remaining.Precedence()) {
				remaining = l
			}
		case l.GetDeleteOnlyIntendedFlag():
			if orphaned == nil || l.Precedence().Wins(orphaned.Precedence()) {
				orphaned = l
			}
		}
	}
	if remaining == nil || (remaining.Owner() == treeconsts.DefaultsIntentName && orphaned != nil) {
		return orphaned
	}
	return remaining
}

// highestIsUnequalRunning checks if the highest precedence LeafEntry is unequal to the running LeafEntry
// Expects the caller to hold the read lock on lesMutex.
func (lv *LeafVariants) highestIsUnequalRunning(highest *LeafEntry) bool {
	// if highes is already running or even default, return false
	if highest.Owner() == treeconsts.RunningIntentName {
		return false
	}

	// if highest is not new or updated and highest is non-revertive
	if !highest.IsNew && !highest.IsUpdated && lv.tc.NonRevertiveInfo().IsNonRevertive(highest.Owner(), lv.parentEntry) {
		return false
	}

	runVal := lv.getRunning()
	if runVal == nil {
		return true
	}

	// ignore errors, they should not happen :-P I know... should...
	rval := runVal.Value()
	hval := highest.Value()
	return !rval.Equal(hval)
}

// GetByOwner returns the entry that is owned by the given owner,
// returns nil if no entry exists.
func (lv *LeafVariants) GetByOwner(owner string) *LeafEntry {
	lv.lesMutex.RLock()
	defer lv.lesMutex.RUnlock()
	for _, e := range lv.les {
		if e.Owner() == owner {
			return e
		}
	}
	return nil
}

// MarkOwnerForDeletion searches for a LefVariant of given owner, if it exists
// the entry is marked for deletion.
// returning the leafentry if an owner entry was found, nil if not.
func (lv *LeafVariants) MarkOwnerForDeletion(owner string, onlyIntended bool) *LeafEntry {
	le := lv.GetByOwner(owner)
	if le != nil {
		le.MarkDelete(onlyIntended)
		return le
	}
	return nil
}

func (lv *LeafVariants) ResetFlags(deleteFlag bool, newFlag bool, updatedFlag bool) int {
	lv.lesMutex.Lock()
	defer lv.lesMutex.Unlock()
	count := 0

	for _, le := range lv.les {
		if le.ResetFlags(deleteFlag, newFlag, updatedFlag) {
			count++
		}
	}
	return count
}

func (lv *LeafVariants) DeleteByOwner(owner string) *LeafEntry {
	lv.lesMutex.Lock()
	defer lv.lesMutex.Unlock()
	for i, l := range lv.les {
		if l.Owner() == owner {
			// Remove element from slice
			lv.les = append(lv.les[:i], lv.les[i+1:]...)
			return l
		}
	}
	return nil
}

func (lv *LeafVariants) GetDeviations(ctx context.Context, ch chan<- *types.DeviationEntry, isActiveCase bool) {
	lv.lesMutex.RLock()
	defer lv.lesMutex.RUnlock()

	if len(lv.les) == 0 {
		return
	}

	// get the path via the first LeafEntry
	// is valid for all entries
	sdcpbPath := lv.parentEntry.SdcpbPath()

	// we are part of an inactive case of a choice
	if !isActiveCase {
		for _, le := range lv.les {
			ch <- types.NewDeviationEntry(le.Owner(), types.DeviationReasonOverruled, sdcpbPath).SetExpectedValue(le.Value())
		}
		return
	}

	var running *LeafEntry
	var highest *LeafEntry

	overruled := make([]*types.DeviationEntry, 0, len(lv.les))
	for _, le := range lv.les {
		// Defaults should be skipped
		if le.Owner() == treeconsts.DefaultsIntentName {
			continue
		}
		// running is stored in running var
		if le.Owner() == treeconsts.RunningIntentName {
			running = le
			continue
		}
		// if no highest exists yet, set it
		if highest == nil {
			highest = le
			continue
		}
		// if actual (le) wins over highest, replace highest with it
		if le.Precedence().Wins(highest.Precedence()) {
			de := types.NewDeviationEntry(highest.Owner(), types.DeviationReasonOverruled, sdcpbPath).SetExpectedValue(highest.Value())
			overruled = append(overruled, de)
			highest = le
		} else {
			// otherwise le is overruled
			de := types.NewDeviationEntry(le.Owner(), types.DeviationReasonOverruled, sdcpbPath).SetExpectedValue(le.Value())
			overruled = append(overruled, de)
		}
	}

	// send all the overruleds
	for _, de := range overruled {
		if de.ExpectedValue().Equal(highest.Value()) {
			// skip if higher prio equals the overruled
			continue
		}
		ch <- de.SetCurrentValue(highest.Value())
	}

	// if there is no running and no highest (probably a default), skip
	if running == nil && highest == nil {
		return
	}

	// unhandled -> running but no intent data
	if running != nil && highest == nil {
		ch <- types.NewDeviationEntry(running.Owner(), types.DeviationReasonUnhandled, sdcpbPath).SetCurrentValue(running.Value())
		return
	}

	// if highest exists but not running  OR   running != highest
	if (running == nil && highest != nil) || !running.Value().Equal(highest.Value()) {
		de := types.NewDeviationEntry(highest.Owner(), types.DeviationReasonNotApplied, sdcpbPath).SetExpectedValue(highest.Value())
		if running != nil {
			de.SetCurrentValue(running.Value())
		}
		ch <- de
	}

}

func (lv *LeafVariants) AddExplicitDeleteEntry(intentName string, priority int32) *LeafEntry {
	le := NewLeafEntry(types.NewUpdate(lv.parentEntry, &sdcpb.TypedValue{}, priority, intentName, 0), types.NewUpdateInsertFlags().SetExplicitDeleteFlag(), lv.parentEntry)
	lv.Add(le)
	return le
}
