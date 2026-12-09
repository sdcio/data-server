package api

import (
	"context"
	"testing"

	"github.com/sdcio/data-server/pkg/tree/types"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

// pathOnlyEntry implements only SdcpbPath; any other Entry method panics.
type pathOnlyEntry struct{ Entry }

func (pathOnlyEntry) SdcpbPath() *sdcpb.Path { return &sdcpb.Path{} }

func newTieLeafEntry(owner string, prio int32, ts int64, val string) *LeafEntry {
	tv := &sdcpb.TypedValue{Value: &sdcpb.TypedValue_StringVal{StringVal: val}}
	return NewLeafEntry(types.NewUpdate(&mockUpdateParent{}, tv, prio, owner, ts), types.NewUpdateInsertFlags(), nil)
}

func TestLeafVariants_GetHighestPrecedence_TieBreak(t *testing.T) {
	tests := []struct {
		name      string
		entries   []*LeafEntry
		wantOwner string
	}{
		{
			name:      "older timestamp wins when inserted first",
			entries:   []*LeafEntry{newTieLeafEntry("zeta", 10, 100, "old"), newTieLeafEntry("alpha", 10, 200, "new")},
			wantOwner: "zeta",
		},
		{
			name:      "older timestamp wins when inserted last",
			entries:   []*LeafEntry{newTieLeafEntry("alpha", 10, 200, "new"), newTieLeafEntry("zeta", 10, 100, "old")},
			wantOwner: "zeta",
		},
		{
			name:      "equal timestamps fall back to owner name",
			entries:   []*LeafEntry{newTieLeafEntry("zeta", 10, 0, "z"), newTieLeafEntry("alpha", 10, 0, "a")},
			wantOwner: "alpha",
		},
		{
			name:      "priority still dominates timestamp",
			entries:   []*LeafEntry{newTieLeafEntry("old", 20, 1, "o"), newTieLeafEntry("new", 10, 999, "n")},
			wantOwner: "new",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lv := &LeafVariants{les: make(LeafVariantSlice, 0)}
			for _, le := range tt.entries {
				lv.Add(le)
			}
			got := lv.GetHighestPrecedence(false, false, false)
			if got == nil || got.Owner() != tt.wantOwner {
				t.Fatalf("GetHighestPrecedence() = %v, want owner %q", got, tt.wantOwner)
			}
			if p := lv.GetHighestPrecedenceValue(HighestPrecedenceFilterAll); p != got.Precedence() {
				t.Errorf("GetHighestPrecedenceValue() = %+v, want %+v", p, got.Precedence())
			}
		})
	}
}

func TestLeafVariants_GetDeviations_TieBreak(t *testing.T) {
	lv := &LeafVariants{les: make(LeafVariantSlice, 0), parentEntry: pathOnlyEntry{}}
	lv.Add(newTieLeafEntry("alpha", 10, 200, "new"))
	lv.Add(newTieLeafEntry("zeta", 10, 100, "old"))

	ch := make(chan *types.DeviationEntry, 10)
	lv.GetDeviations(context.Background(), ch, true)
	close(ch)

	var overruled, notApplied []string
	for de := range ch {
		switch de.Reason() {
		case types.DeviationReasonOverruled:
			overruled = append(overruled, de.IntentName())
		case types.DeviationReasonNotApplied:
			notApplied = append(notApplied, de.IntentName())
		}
	}
	if len(overruled) != 1 || overruled[0] != "alpha" {
		t.Errorf("overruled = %v, want [alpha]", overruled)
	}
	if len(notApplied) != 1 || notApplied[0] != "zeta" {
		t.Errorf("not applied = %v, want [zeta]", notApplied)
	}
}

func TestLeafEntry_MarkUpdate_KeepsOlderTimestamp(t *testing.T) {
	le := newTieLeafEntry("owner", 10, 100, "v1")
	le.MarkUpdate(types.NewUpdate(&mockUpdateParent{}, &sdcpb.TypedValue{}, 10, "owner", 200))
	if got := le.Timestamp(); got != 100 {
		t.Errorf("Timestamp() after MarkUpdate = %d, want 100", got)
	}
}

func TestChoiceResolver_TieBreak(t *testing.T) {
	older := types.Precedence{Priority: 10, Timestamp: 100, Owner: "zeta"}
	newer := types.Precedence{Priority: 10, Timestamp: 200, Owner: "alpha"}

	// map iteration order varies, so repeat to catch order-dependent selection
	for range 50 {
		cr := ChoiceResolvers{}
		r := cr.AddChoice("choice")
		r.AddCase("case-new", []string{"elem-new"})
		r.AddCase("case-old", []string{"elem-old"})
		r.SetValue("elem-new", newer, newer, newer, false)
		r.SetValue("elem-old", older, older, older, false)

		if got := r.GetBestCaseNow(); got == nil || got.name != "case-old" {
			t.Fatalf("GetBestCaseNow() = %v, want case-old", got)
		}
		skip := cr.GetSkipElements()
		if len(skip) != 1 || skip[0] != "elem-new" {
			t.Fatalf("GetSkipElements() = %v, want [elem-new]", skip)
		}
	}
}
