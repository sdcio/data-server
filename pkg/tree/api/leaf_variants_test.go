package api

import (
	"strings"
	"testing"

	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/pool"
	. "github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/types"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

type mockUpdateParent struct{}

func (m *mockUpdateParent) SdcpbPath() *sdcpb.Path {
	return &sdcpb.Path{}
}

func TestLeafVariants_remainsToExist(t *testing.T) {
	tests := []struct {
		name     string
		setup    func() *LeafVariants
		expected bool
	}{
		{
			name: "Empty LeafVariants",
			setup: func() *LeafVariants {
				return &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
			},
			expected: false,
		},
		{
			name: "Single entry, not deleted",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				le := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner1", 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				lv.Add(le)
				return lv
			},
			expected: true,
		},
		{
			name: "Single entry, deleted",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				le := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner1", 0),
					types.NewUpdateInsertFlags().SetDeleteFlag(),
					nil,
				)
				lv.Add(le)
				return lv
			},
			expected: false,
		},
		{
			name: "Multiple entries, all deleted",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				le1 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner1", 0),
					types.NewUpdateInsertFlags().SetDeleteFlag(),
					nil,
				)
				le2 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 20, "owner2", 0),
					types.NewUpdateInsertFlags().SetDeleteFlag(),
					nil,
				)
				lv.Add(le1)
				lv.Add(le2)
				return lv
			},
			expected: false,
		},
		{
			name: "Multiple entries, one remaining",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				le1 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner1", 0),
					types.NewUpdateInsertFlags().SetDeleteFlag(),
					nil,
				)
				le2 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 20, "owner2", 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				lv.Add(le1)
				lv.Add(le2)
				return lv
			},
			expected: true,
		},
		{
			name: "Explicit delete highest priority",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				// Explicit delete with priority 5 (lower is higher priority)
				le1 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 5, "owner1", 0),
					types.NewUpdateInsertFlags().SetExplicitDeleteFlag(),
					nil,
				)
				// Normal entry with priority 10
				le2 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner2", 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				lv.Add(le1)
				lv.Add(le2)
				return lv
			},
			expected: false,
		},
		{
			name: "Explicit delete lower priority",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				// Explicit delete with priority 20
				le1 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 20, "owner1", 0),
					types.NewUpdateInsertFlags().SetExplicitDeleteFlag(),
					nil,
				)
				// Normal entry with priority 10 (higher priority)
				le2 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner2", 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				lv.Add(le1)
				lv.Add(le2)
				return lv
			},
			expected: true,
		},

		{
			name: "Delete all, no running",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				// Explicit delete with priority 20
				le1 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 20, "owner1", 0),
					types.NewUpdateInsertFlags().SetDeleteFlag(),
					nil,
				)
				// Normal entry with priority 10 (higher priority)
				le2 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner2", 0),
					types.NewUpdateInsertFlags().SetDeleteFlag(),
					nil,
				)
				lv.Add(le1)
				lv.Add(le2)
				return lv
			},
			expected: false,
		},
		{
			name: "Delete all, with running",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				// Explicit delete with priority 20
				le1 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 20, "owner1", 0),
					types.NewUpdateInsertFlags().SetDeleteFlag(),
					nil,
				)
				// Normal entry with priority 10 (higher priority)
				le2 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner2", 0),
					types.NewUpdateInsertFlags().SetDeleteFlag(),
					nil,
				)
				lerun := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, RunningValuesPrio, RunningIntentName, 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				lv.Add(le1)
				lv.Add(le2)
				lv.Add(lerun)
				return lv
			},
			expected: false,
		},
		{
			name: "Only Running",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				lerun := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, RunningValuesPrio, RunningIntentName, 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				lv.Add(lerun)
				return lv
			},
			expected: true,
		},
		{
			name: "Only Running + default",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				lerun := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, RunningValuesPrio, RunningIntentName, 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				ledef := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, DefaultValuesPrio, DefaultsIntentName, 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				lv.Add(lerun)
				lv.Add(ledef)
				return lv
			},
			expected: true,
		},
		{
			name: "Running, default and delete",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				lerun := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, RunningValuesPrio, RunningIntentName, 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				ledef := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, DefaultValuesPrio, DefaultsIntentName, 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				ledel := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner1", 0),
					types.NewUpdateInsertFlags().SetDeleteFlag(),
					nil,
				)
				lv.Add(lerun)
				lv.Add(ledef)
				lv.Add(ledel)
				return lv
			},
			expected: false,
		},
		{
			// Orphan delete: the only owner is being removed from the intended
			// store but the device value stays. Running stays. The entry must
			// be reported as remaining so that mandatory/leafref validation
			// does not falsely fire on paths that the device will still keep.
			name: "Orphan delete with running",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				lerun := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, RunningValuesPrio, RunningIntentName, 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				ledel := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner1", 0),
					types.NewUpdateInsertFlags().SetDeleteFlag().SetDeleteOnlyUpdatedFlag(),
					nil,
				)
				lv.Add(lerun)
				lv.Add(ledel)
				return lv
			},
			expected: true,
		},
		{
			// Same as above but no running. The intent is being orphan-deleted
			// (only-intended), and there's no other variant to fall back to.
			// The device still has the value, so the entry remains.
			name: "Orphan delete without running",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				ledel := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner1", 0),
					types.NewUpdateInsertFlags().SetDeleteFlag().SetDeleteOnlyUpdatedFlag(),
					nil,
				)
				lv.Add(ledel)
				return lv
			},
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lv := tt.setup()
			if got := lv.RemainsToExist(); got != tt.expected {
				t.Errorf("LeafVariants.remainsToExist() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestLeafVariants_canDelete(t *testing.T) {
	tests := []struct {
		name     string
		setup    func() *LeafVariants
		expected bool
	}{
		{
			name: "Empty LeafVariants",
			setup: func() *LeafVariants {
				return &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
			},
			expected: true,
		},
		{
			name: "Only Running",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				lerun := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, RunningValuesPrio, RunningIntentName, 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				lv.Add(lerun)
				return lv
			},
			expected: false,
		},
		{
			name: "Only Default",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				ledef := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, DefaultValuesPrio, DefaultsIntentName, 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				lv.Add(ledef)
				return lv
			},
			expected: true,
		},
		{
			name: "Running + Default",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				lerun := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, RunningValuesPrio, RunningIntentName, 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				ledef := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, DefaultValuesPrio, DefaultsIntentName, 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				lv.Add(lerun)
				lv.Add(ledef)
				return lv
			},
			expected: false,
		},
		{
			name: "Highest is Explicit Delete",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				le1 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 5, "owner1", 0),
					types.NewUpdateInsertFlags().SetExplicitDeleteFlag(),
					nil,
				)
				lv.Add(le1)
				return lv
			},
			expected: true,
		},
		{
			name: "Intent not deleted",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				le1 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner1", 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				lv.Add(le1)
				return lv
			},
			expected: false,
		},
		{
			name: "Intent deleted",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				le1 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner1", 0),
					types.NewUpdateInsertFlags().SetDeleteFlag(),
					nil,
				)
				lv.Add(le1)
				return lv
			},
			expected: true,
		},
		{
			name: "Intent deleted but DeleteOnlyIntended",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				le1 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner1", 0),
					types.NewUpdateInsertFlags().SetDeleteFlag().SetDeleteOnlyUpdatedFlag(),
					nil,
				)
				lv.Add(le1)
				return lv
			},
			expected: false,
		},
		{
			name: "Running and Intent not deleted",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				lerun := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, RunningValuesPrio, RunningIntentName, 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				le1 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner1", 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				lv.Add(lerun)
				lv.Add(le1)
				return lv
			},
			expected: false,
		},
		{
			name: "Running and Intent deleted",
			setup: func() *LeafVariants {
				lv := &LeafVariants{
					les: make(LeafVariantSlice, 0),
				}
				lerun := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, RunningValuesPrio, RunningIntentName, 0),
					types.NewUpdateInsertFlags(),
					nil,
				)
				le1 := NewLeafEntry(
					types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner1", 0),
					types.NewUpdateInsertFlags().SetDeleteFlag(),
					nil,
				)
				lv.Add(lerun)
				lv.Add(le1)
				return lv
			},
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lv := tt.setup()
			if got := lv.CanDelete(); got != tt.expected {
				t.Errorf("LeafVariants.canDelete() = %v, want %v", got, tt.expected)
			}
		})
	}
}

type fakeTreeContext struct {
	nonRevertive NonRevertiveInfos
}

func (f *fakeTreeContext) PoolFactory() pool.VirtualPoolFactory         { return nil }
func (f *fakeTreeContext) SchemaClient() schemaClient.SchemaClientBound { return nil }
func (f *fakeTreeContext) DeepCopy() TreeContext                        { return f }
func (f *fakeTreeContext) ExplicitDeletes() *DeletePathSet              { return nil }
func (f *fakeTreeContext) NonRevertiveInfo() NonRevertiveInfos          { return f.nonRevertive }

type testVariant struct {
	owner string
	prio  int32
	value uint64
	flags func() *types.UpdateInsertFlags
}

func plainFlags() *types.UpdateInsertFlags { return types.NewUpdateInsertFlags() }
func deleteFlags() *types.UpdateInsertFlags {
	return types.NewUpdateInsertFlags().SetDeleteFlag()
}
func orphanDeleteFlags() *types.UpdateInsertFlags {
	return types.NewUpdateInsertFlags().SetDeleteOnlyUpdatedFlag()
}

func permutations(vs []testVariant) [][]testVariant {
	if len(vs) <= 1 {
		return [][]testVariant{vs}
	}
	var result [][]testVariant
	for i := range vs {
		rest := make([]testVariant, 0, len(vs)-1)
		rest = append(rest, vs[:i]...)
		rest = append(rest, vs[i+1:]...)
		for _, p := range permutations(rest) {
			result = append(result, append([]testVariant{vs[i]}, p...))
		}
	}
	return result
}

func TestLeafVariants_GetHighestPrecedence_onlyNewOrUpdated(t *testing.T) {
	running := testVariant{RunningIntentName, RunningValuesPrio, 1, plainFlags}

	tests := []struct {
		name         string
		variants     []testVariant
		nonRevertive []string
		wantOwner    string
		wantValue    uint64
	}{
		{
			name: "two deleted variants above the remaining one",
			variants: []testVariant{
				running,
				{"A", 10, 1, deleteFlags},
				{"B", 20, 2, deleteFlags},
				{"C", 30, 3, plainFlags},
			},
			wantOwner: "C",
			wantValue: 3,
		},
		{
			name: "deleted variants above the remaining one without running",
			variants: []testVariant{
				{"A", 10, 1, deleteFlags},
				{"B", 20, 2, deleteFlags},
				{"C", 30, 3, plainFlags},
			},
			wantOwner: "C",
			wantValue: 3,
		},
		{
			name: "non-revertive remaining variant replaces deleted ones",
			variants: []testVariant{
				running,
				{"A", 10, 1, deleteFlags},
				{"B", 20, 2, deleteFlags},
				{"C", 30, 3, plainFlags},
			},
			nonRevertive: []string{"C"},
			wantOwner:    "C",
			wantValue:    3,
		},
		{
			name: "unchanged non-revertive winner differing from running",
			variants: []testVariant{
				running,
				{"C", 30, 3, plainFlags},
			},
			nonRevertive: []string{"C"},
		},
		{
			name: "orphan-deleted variant above the remaining one",
			variants: []testVariant{
				running,
				{"A", 10, 1, orphanDeleteFlags},
				{"B", 20, 2, deleteFlags},
				{"C", 30, 3, plainFlags},
			},
			wantOwner: "C",
			wantValue: 3,
		},
		{
			name: "orphan-deleted variant with only running left",
			variants: []testVariant{
				running,
				{"A", 10, 1, orphanDeleteFlags},
			},
		},
		{
			name: "orphan-deleted variant without running",
			variants: []testVariant{
				{"A", 10, 1, orphanDeleteFlags},
			},
		},
		{
			name: "remaining variant equal to running",
			variants: []testVariant{
				running,
				{"A", 10, 2, deleteFlags},
				{"B", 20, 2, deleteFlags},
				{"C", 30, 1, plainFlags},
			},
		},
	}

	for _, tt := range tests {
		for _, order := range permutations(tt.variants) {
			owners := make([]string, 0, len(order))
			for _, v := range order {
				owners = append(owners, v.owner)
			}
			t.Run(tt.name+"/"+strings.Join(owners, ","), func(t *testing.T) {
				tc := &fakeTreeContext{nonRevertive: NewNonRevertiveInfos()}
				for _, owner := range tt.nonRevertive {
					tc.nonRevertive.Add(owner, true)
				}
				lv := NewLeafVariants(tc, nil)
				for _, v := range order {
					value := &sdcpb.TypedValue{Value: &sdcpb.TypedValue_UintVal{UintVal: v.value}}
					lv.Add(NewLeafEntry(types.NewUpdate(&mockUpdateParent{}, value, v.prio, v.owner, 0), v.flags(), nil))
				}

				got := lv.GetHighestPrecedence(true, false, false)

				if tt.wantOwner == "" {
					if got != nil {
						t.Fatalf("GetHighestPrecedence(true) = %s, want nil", got.Owner())
					}
					return
				}
				if got == nil {
					t.Fatalf("GetHighestPrecedence(true) = nil, want %s", tt.wantOwner)
				}
				if got.Owner() != tt.wantOwner || got.Value().GetUintVal() != tt.wantValue {
					t.Errorf("GetHighestPrecedence(true) = %s/%d, want %s/%d", got.Owner(), got.Value().GetUintVal(), tt.wantOwner, tt.wantValue)
				}
			})
		}
	}
}
