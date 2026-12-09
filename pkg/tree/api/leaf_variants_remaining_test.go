package api

import (
	"fmt"
	"testing"

	"github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/types"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

// revertiveTreeContext provides empty non-revertive info; any other TreeContext method panics.
type revertiveTreeContext struct{ TreeContext }

func (revertiveTreeContext) NonRevertiveInfo() NonRevertiveInfos { return NewNonRevertiveInfos() }

func newRemainingLeafEntry(owner string, prio int32, flags *types.UpdateInsertFlags) *LeafEntry {
	tv := &sdcpb.TypedValue{Value: &sdcpb.TypedValue_StringVal{StringVal: "value " + owner}}
	return NewLeafEntry(types.NewUpdate(&mockUpdateParent{}, tv, prio, owner, 0), flags, nil)
}

func permutations(les []*LeafEntry) [][]*LeafEntry {
	if len(les) <= 1 {
		return [][]*LeafEntry{les}
	}
	var result [][]*LeafEntry
	for i := range les {
		rest := make([]*LeafEntry, 0, len(les)-1)
		rest = append(rest, les[:i]...)
		rest = append(rest, les[i+1:]...)
		for _, p := range permutations(rest) {
			result = append(result, append([]*LeafEntry{les[i]}, p...))
		}
	}
	return result
}

func leafEntryOwners(les []*LeafEntry) string {
	result := ""
	for _, le := range les {
		result += le.Owner() + ","
	}
	return result
}

type remainingExpectation struct {
	canDelete       bool
	canDeleteBranch bool
	shouldDelete    bool
	remainsToExist  bool
	// update is the owner expected from GetHighestPrecedence(true, false, false), "" for nil
	update string
}

func TestLeafVariants_HighestRemaining(t *testing.T) {
	tests := []struct {
		name    string
		entries func() []*LeafEntry
		want    remainingExpectation
	}{
		{
			name: "explicit delete below a deleted variant wins over a lower intent",
			entries: func() []*LeafEntry {
				return []*LeafEntry{
					newRemainingLeafEntry(consts.RunningIntentName, consts.RunningValuesPrio, types.NewUpdateInsertFlags()),
					newRemainingLeafEntry("A", 5, types.NewUpdateInsertFlags().SetDeleteFlag()),
					newRemainingLeafEntry("E", 7, types.NewUpdateInsertFlags().SetExplicitDeleteFlag()),
					newRemainingLeafEntry("B", 10, types.NewUpdateInsertFlags()),
				}
			},
			want: remainingExpectation{canDelete: true, canDeleteBranch: true, shouldDelete: true, remainsToExist: false},
		},
		{
			name: "explicit delete below an orphan-deleted variant wins over a lower intent",
			entries: func() []*LeafEntry {
				return []*LeafEntry{
					newRemainingLeafEntry(consts.RunningIntentName, consts.RunningValuesPrio, types.NewUpdateInsertFlags()),
					newRemainingLeafEntry("A", 5, types.NewUpdateInsertFlags().SetDeleteOnlyUpdatedFlag()),
					newRemainingLeafEntry("E", 7, types.NewUpdateInsertFlags().SetExplicitDeleteFlag()),
					newRemainingLeafEntry("B", 10, types.NewUpdateInsertFlags()),
				}
			},
			want: remainingExpectation{canDelete: true, canDeleteBranch: true, shouldDelete: true, remainsToExist: false},
		},
		{
			name: "explicit delete below a remaining intent is overruled",
			entries: func() []*LeafEntry {
				return []*LeafEntry{
					newRemainingLeafEntry(consts.RunningIntentName, consts.RunningValuesPrio, types.NewUpdateInsertFlags()),
					newRemainingLeafEntry("A", 5, types.NewUpdateInsertFlags()),
					newRemainingLeafEntry("E", 7, types.NewUpdateInsertFlags().SetExplicitDeleteFlag()),
				}
			},
			want: remainingExpectation{canDelete: false, canDeleteBranch: false, shouldDelete: false, remainsToExist: true, update: "A"},
		},
		{
			name: "fallback skips deleted candidates to reach the next remaining intent",
			entries: func() []*LeafEntry {
				return []*LeafEntry{
					newRemainingLeafEntry(consts.RunningIntentName, consts.RunningValuesPrio, types.NewUpdateInsertFlags()),
					newRemainingLeafEntry("A", 5, types.NewUpdateInsertFlags().SetDeleteFlag()),
					newRemainingLeafEntry("C", 7, types.NewUpdateInsertFlags().SetDeleteFlag()),
					newRemainingLeafEntry("B", 10, types.NewUpdateInsertFlags()),
				}
			},
			want: remainingExpectation{canDelete: false, canDeleteBranch: false, shouldDelete: false, remainsToExist: true, update: "B"},
		},
	}
	for _, tt := range tests {
		for _, order := range permutations(tt.entries()) {
			t.Run(fmt.Sprintf("%s/%s", tt.name, leafEntryOwners(order)), func(t *testing.T) {
				lv := &LeafVariants{les: make(LeafVariantSlice, 0), tc: revertiveTreeContext{}}
				for _, le := range order {
					lv.Add(le)
				}
				if got := lv.CanDelete(); got != tt.want.canDelete {
					t.Errorf("CanDelete() = %t, want %t", got, tt.want.canDelete)
				}
				if got := lv.CanDeleteBranch(false); got != tt.want.canDeleteBranch {
					t.Errorf("CanDeleteBranch(false) = %t, want %t", got, tt.want.canDeleteBranch)
				}
				if got := lv.ShouldDelete(); got != tt.want.shouldDelete {
					t.Errorf("ShouldDelete() = %t, want %t", got, tt.want.shouldDelete)
				}
				if got := lv.RemainsToExist(); got != tt.want.remainsToExist {
					t.Errorf("RemainsToExist() = %t, want %t", got, tt.want.remainsToExist)
				}
				gotUpdate := ""
				if le := lv.GetHighestPrecedence(true, false, false); le != nil {
					gotUpdate = le.Owner()
				}
				if gotUpdate != tt.want.update {
					t.Errorf("GetHighestPrecedence(true) owner = %q, want %q", gotUpdate, tt.want.update)
				}
			})
		}
	}
}
