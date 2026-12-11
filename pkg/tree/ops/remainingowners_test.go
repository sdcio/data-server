package ops_test

import (
	"context"
	"runtime"
	"testing"

	"github.com/google/go-cmp/cmp"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/pool"
	"github.com/sdcio/data-server/pkg/tree"
	"github.com/sdcio/data-server/pkg/tree/consts"
	jsonImporter "github.com/sdcio/data-server/pkg/tree/importer/json"
	"github.com/sdcio/data-server/pkg/tree/ops"
	"github.com/sdcio/data-server/pkg/tree/processors"
	"github.com/sdcio/data-server/pkg/utils/testhelper"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

func TestRemainingOwners(t *testing.T) {
	type step func(t *testing.T, ctx context.Context, root *tree.RootEntry, p pool.VirtualPoolFactory)
	importDoc := func(owner string, prio int32, doc map[string]any, isNew bool) step {
		return func(t *testing.T, ctx context.Context, root *tree.RootEntry, p pool.VirtualPoolFactory) {
			flags := testhelper.FlagsExisting
			if isNew {
				flags = testhelper.FlagsNew
			}
			if _, err := root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(doc, owner, prio, false), flags, p); err != nil {
				t.Fatal(err)
			}
		}
	}
	existing := func(owner string, prio int32, doc map[string]any) step { return importDoc(owner, prio, doc, false) }
	remove := func(owner string, onlyIntended bool) step {
		return func(t *testing.T, _ context.Context, root *tree.RootEntry, p pool.VirtualPoolFactory) {
			if err := processors.NewOwnerDeleteMarker(&processors.OwnerDeleteMarkerProcessorParams{Owner: owner, OnlyIntended: onlyIntended}).Run(root.Entry, p); err != nil {
				t.Fatal(err)
			}
		}
	}
	explicitDelete := func(owner string, prio int32, path *sdcpb.Path) step {
		return func(_ *testing.T, _ context.Context, root *tree.RootEntry, _ pool.VirtualPoolFactory) {
			root.GetTreeContext().ExplicitDeletes().Add(owner, prio, sdcpb.NewPathSet().AddPath(path))
		}
	}
	running := func(doc map[string]any) step {
		return existing(consts.RunningIntentName, consts.RunningValuesPrio, doc)
	}
	iface := func(name, description string) map[string]any {
		return map[string]any{"interface": []any{map[string]any{"name": name, "description": description}}}
	}
	ifacePath := &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"})}}
	descPath := &sdcpb.Path{Elem: []*sdcpb.PathElem{
		sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
		sdcpb.NewPathElem("description", nil),
	}}
	rangePath := &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("rangetestunsigned", nil)}}
	choicesPath := &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("choices", nil)}}

	tests := []struct {
		name  string
		steps []step
		path  *sdcpb.Path
		want  []string
	}{
		{
			name:  "intents and running below the path, defaults excluded",
			steps: []step{existing("B", 10, iface("ethernet-1/1", "b")), existing("A", 5, iface("ethernet-1/1", "a")), running(iface("ethernet-1/1", "run"))},
			path:  ifacePath,
			want:  []string{"A", "B", consts.RunningIntentName},
		},
		{
			name:  "replace counts like an intent",
			steps: []step{existing(consts.ReplaceIntentName, consts.ReplaceValuesPrio, iface("ethernet-1/1", "replaced")), running(iface("ethernet-1/1", "run"))},
			path:  ifacePath,
			want:  []string{consts.ReplaceIntentName, consts.RunningIntentName},
		},
		{
			name:  "deleted intent excluded",
			steps: []step{existing("A", 5, iface("ethernet-1/1", "a")), existing("B", 10, iface("ethernet-1/1", "b")), remove("A", false)},
			path:  ifacePath,
			want:  []string{"B"},
		},
		{
			name:  "orphan-deleted intent excluded",
			steps: []step{existing("A", 5, iface("ethernet-1/1", "a")), existing("B", 10, iface("ethernet-1/1", "b")), remove("A", true)},
			path:  ifacePath,
			want:  []string{"B"},
		},
		{
			name: "leaf dropped by a modified intent excluded",
			steps: []step{
				existing("A", 5, map[string]any{"rangetestunsigned": float64(30), "patterntest": "hallo 1"}),
				remove("A", false),
				importDoc("A", 5, map[string]any{"patterntest": "hallo 1"}, true),
			},
			path: rangePath,
			want: nil,
		},
		{
			name:  "explicit delete excluded",
			steps: []step{existing("A", 10, iface("ethernet-1/1", "a")), explicitDelete("E", 5, descPath)},
			path:  descPath,
			want:  []string{"A"},
		},
		{
			name:  "running whose value does not remain excluded",
			steps: []step{running(iface("ethernet-1/1", "a")), existing("A", 5, iface("ethernet-1/1", "a")), remove("A", false)},
			path:  descPath,
			want:  nil,
		},
		{
			name: "inactive choice case excluded",
			steps: []step{
				existing("A", 5, map[string]any{"choices": map[string]any{"case1": map[string]any{"log": true}}}),
				existing("B", 10, map[string]any{"choices": map[string]any{"case2": map[string]any{"log": true}}}),
			},
			path: choicesPath,
			want: []string{"A"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			sc, schema, err := testhelper.InitSDCIOSchema()
			if err != nil {
				t.Fatal(err)
			}
			p := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			root, err := tree.NewTreeRoot(ctx, tree.NewTreeContext(schemaClient.NewSchemaClientBound(schema, sc), p))
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range tt.steps {
				s(t, ctx, root, p)
			}
			if err := root.FinishInsertionPhase(ctx); err != nil {
				t.Fatal(err)
			}
			e, err := ops.NavigateSdcpbPath(ctx, root.Entry, tt.path)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tt.want, ops.RemainingOwners(e)); diff != "" {
				t.Errorf("owners below %s (-want +got)\n%s\ntree:\n%s", tt.path.ToXPath(false), diff, root.String())
			}
		})
	}
}
