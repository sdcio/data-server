package api

import (
	"testing"

	. "github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/types"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

func TestLeafVariants_GetHighestPrecedence_OrphanDelete(t *testing.T) {
	val := func(v uint64) *sdcpb.TypedValue {
		return &sdcpb.TypedValue{Value: &sdcpb.TypedValue_UintVal{UintVal: v}}
	}
	intent := func(owner string, prio int32, flags *types.UpdateInsertFlags) *LeafEntry {
		return NewLeafEntry(types.NewUpdate(&mockUpdateParent{}, val(2), prio, owner, 0), flags, nil)
	}
	orphan := func(owner string, prio int32) *LeafEntry {
		return intent(owner, prio, types.NewUpdateInsertFlags().SetDeleteOnlyUpdatedFlag())
	}
	def := func() *LeafEntry {
		return intent(DefaultsIntentName, DefaultValuesPrio, types.NewUpdateInsertFlags())
	}
	// running holds a deleted intent's value, so it differs from the remaining intents
	running := func() *LeafEntry {
		return NewLeafEntry(types.NewUpdate(&mockUpdateParent{}, val(1), RunningValuesPrio, RunningIntentName, 0), types.NewUpdateInsertFlags(), nil)
	}

	tests := []struct {
		name            string
		variants        []*LeafEntry
		includeDefaults bool
		wantOwner       string
	}{
		{
			name:     "orphan delete over default without running yields no device change",
			variants: []*LeafEntry{orphan("owner1", 10), def()},
		},
		{
			name:     "orphan delete over default without running, default first",
			variants: []*LeafEntry{def(), orphan("owner1", 10)},
		},
		{
			name:     "orphan delete over running and default yields no device change",
			variants: []*LeafEntry{orphan("owner1", 10), running(), def()},
		},
		{
			name:            "orphan delete over default with defaults included yields the default",
			variants:        []*LeafEntry{orphan("owner1", 10), def()},
			includeDefaults: true,
			wantOwner:       DefaultsIntentName,
		},
		{
			name:      "orphan delete over a remaining intent yields the remaining intent",
			variants:  []*LeafEntry{orphan("owner1", 10), intent("owner2", 20, types.NewUpdateInsertFlags()), def()},
			wantOwner: "owner2",
		},
		{
			name:      "two orphan deletes over a remaining intent yield the remaining intent",
			variants:  []*LeafEntry{orphan("owner1", 10), orphan("owner2", 20), intent("owner3", 30, types.NewUpdateInsertFlags()), running(), def()},
			wantOwner: "owner3",
		},
		{
			name:      "two orphan deletes over a remaining intent, remaining first",
			variants:  []*LeafEntry{intent("owner3", 30, types.NewUpdateInsertFlags()), orphan("owner2", 20), orphan("owner1", 10), running(), def()},
			wantOwner: "owner3",
		},
		{
			name:      "two orphan deletes over a remaining intent, lower orphan first",
			variants:  []*LeafEntry{orphan("owner2", 20), orphan("owner1", 10), intent("owner3", 30, types.NewUpdateInsertFlags()), running(), def()},
			wantOwner: "owner3",
		},
		{
			name: "delete and orphan delete over a remaining intent yield the remaining intent",
			variants: []*LeafEntry{
				intent("owner1", 10, types.NewUpdateInsertFlags().SetDeleteFlag()),
				orphan("owner2", 20),
				intent("owner3", 30, types.NewUpdateInsertFlags()),
				running(), def(),
			},
			wantOwner: "owner3",
		},
		{
			name: "two deletes over a remaining intent yield the remaining intent",
			variants: []*LeafEntry{
				intent("owner1", 10, types.NewUpdateInsertFlags().SetDeleteFlag()),
				intent("owner2", 20, types.NewUpdateInsertFlags().SetDeleteFlag()),
				intent("owner3", 30, types.NewUpdateInsertFlags()),
				running(), def(),
			},
			wantOwner: "owner3",
		},
		{
			name:     "two orphan deletes over running yield no device change",
			variants: []*LeafEntry{orphan("owner1", 10), orphan("owner2", 20), running(), def()},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lv := &LeafVariants{les: make(LeafVariantSlice, 0)}
			for _, v := range tt.variants {
				lv.Add(v)
			}
			got := lv.GetHighestPrecedence(true, tt.includeDefaults, false)
			gotOwner := ""
			if got != nil {
				gotOwner = got.Owner()
			}
			if gotOwner != tt.wantOwner {
				t.Errorf("GetHighestPrecedence() owner = %q, want %q", gotOwner, tt.wantOwner)
			}
		})
	}
}
