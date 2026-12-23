package validation

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sdcio/data-server/pkg/config"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/pool"
	"github.com/sdcio/data-server/pkg/tree"
	jsonImporter "github.com/sdcio/data-server/pkg/tree/importer/json"
	"github.com/sdcio/data-server/pkg/tree/ops"
	"github.com/sdcio/data-server/pkg/tree/processors"
	"github.com/sdcio/data-server/pkg/utils/testhelper"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

const deletedOwner = "deleted-owner"

// intf returns a list entry. A nil description leaves the node out.
func intf(name string, description any, subinterfaces ...any) map[string]any {
	e := map[string]any{"name": name}
	if description != nil {
		e["description"] = description
	}
	if len(subinterfaces) > 0 {
		e["subinterface"] = subinterfaces
	}
	return e
}

func subintf(index int, description any) map[string]any {
	e := map[string]any{"index": float64(index)}
	if description != nil {
		e["description"] = description
	}
	return e
}

// leafrefTree returns a tree with the given interfaces. The ones in deleted
// belong to an intent that is being deleted.
func leafrefTree(t *testing.T, interfaces, deleted []any, extra map[string]any) *tree.RootEntry {
	t.Helper()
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

	conf := map[string]any{}
	for k, v := range extra {
		conf[k] = v
	}
	if len(interfaces) > 0 {
		conf["interface"] = interfaces
	}
	if _, err := root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(conf, "owner1", 10, false), testhelper.FlagsNew, p); err != nil {
		t.Fatal(err)
	}
	if len(deleted) > 0 {
		imp := jsonImporter.NewJsonTreeImporter(map[string]any{"interface": deleted}, deletedOwner, 20, false)
		if _, err := root.ImportConfig(ctx, &sdcpb.Path{}, imp, testhelper.FlagsExisting, p); err != nil {
			t.Fatal(err)
		}
		if err := processors.NewOwnerDeleteMarker(&processors.OwnerDeleteMarkerProcessorParams{Owner: deletedOwner}).Run(root.Entry, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := root.FinishInsertionPhase(ctx); err != nil {
		t.Fatal(err)
	}
	return root
}

func Test_breadthSearch_missingNodes(t *testing.T) {
	const (
		descr    = "/interface/description"
		subDescr = "/interface/subinterface/description"
	)
	tests := []struct {
		name       string
		interfaces []any
		deleted    []any
		path       string
		want       []string
		notFound   bool
	}{
		{name: "node in the first entry", path: descr,
			interfaces: []any{intf("lo1", "lo7"), intf("lo2", nil), intf("lo3", nil)}, want: []string{"lo7"}},
		{name: "node in a middle entry", path: descr,
			interfaces: []any{intf("lo1", nil), intf("lo2", "lo7"), intf("lo3", nil)}, want: []string{"lo7"}},
		{name: "node in the last entry", path: descr,
			interfaces: []any{intf("lo1", nil), intf("lo2", nil), intf("lo3", "lo7")}, want: []string{"lo7"}},
		{name: "node in two of three entries", path: descr,
			interfaces: []any{intf("lo1", "lo7"), intf("lo2", nil), intf("lo3", "lo8")}, want: []string{"lo7", "lo8"}},
		{name: "node in no entry", path: descr,
			interfaces: []any{intf("lo1", nil), intf("lo2", nil)}, notFound: true},
		{name: "list does not exist", path: descr, notFound: true},
		{name: "entry with the node is being deleted", path: descr,
			interfaces: []any{intf("lo1", nil)}, deleted: []any{intf("lo2", "lo7")}, notFound: true},
		{name: "all entries are being deleted", path: descr,
			deleted: []any{intf("lo1", "lo7")}},
		{name: "entry without the node is being deleted", path: descr,
			interfaces: []any{intf("lo1", "lo7")}, deleted: []any{intf("lo2", nil)}, want: []string{"lo7"}},
		{name: "nested list in one entry", path: subDescr,
			interfaces: []any{intf("lo1", "a"), intf("lo2", nil, subintf(1, nil), subintf(2, "lo7")), intf("lo3", nil, subintf(1, nil))},
			want:       []string{"lo7"}},
		{name: "nested list without the node", path: subDescr,
			interfaces: []any{intf("lo1", nil), intf("lo2", nil, subintf(1, nil))}, notFound: true},
		{name: "no nested list", path: subDescr,
			interfaces: []any{intf("lo1", nil), intf("lo2", nil)}, notFound: true},
		{name: "key predicate, entry has the node", path: "/interface[name=lo2]/subinterface/index",
			interfaces: []any{intf("lo1", nil), intf("lo2", nil, subintf(1, nil))}, want: []string{"1"}},
		{name: "key predicate, entry lacks the node", path: "/interface[name=lo1]/subinterface/index",
			interfaces: []any{intf("lo1", nil), intf("lo2", nil, subintf(1, nil))}, notFound: true},
		{name: "key predicate, no such entry", path: "/interface[name=lo9]/description",
			interfaces: []any{intf("lo1", "lo7")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			root := leafrefTree(t, tt.interfaces, tt.deleted, map[string]any{"leafref-optional": "lo1"})
			path, err := sdcpb.ParsePath(tt.path)
			if err != nil {
				t.Fatal(err)
			}

			entries, err := breadthSearch(ctx, root.Entry, path)
			if got := errors.Is(err, ops.ErrNavigateSdcpbPathNotFound); got != tt.notFound || (err != nil && !got) {
				t.Fatalf("not found = %t, want %t (error: %v)", got, tt.notFound, err)
			}
			var got []string
			for _, e := range entries {
				got = append(got, e.GetLeafVariants().GetRemaining().Value().ToString())
			}
			slices.Sort(got)
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_breadthSearch_messageNamesTheMissingNode(t *testing.T) {
	root := leafrefTree(t, []any{intf("lo1", nil), intf("lo2", nil)}, nil, nil)
	path, err := sdcpb.ParsePath("/interface/description")
	if err != nil {
		t.Fatal(err)
	}
	_, err = breadthSearch(context.Background(), root.Entry, path)
	if err == nil || !strings.Contains(err.Error(), "description") || !strings.Contains(err.Error(), "in all 2 entries") {
		t.Errorf("the message does not name the node and the number of entries: %v", err)
	}
}

// The leafref of the test goes to a node that not every list entry has. No
// model in tests/schema has one, so the test changes its own copy of the schema.
func Test_validateLeafRefs_missingNodes(t *testing.T) {
	tests := []struct {
		name       string
		interfaces []any
		optional   bool
		errors     int
		warnings   int
	}{
		{name: "reference found", interfaces: []any{intf("lo1", nil), intf("lo2", "lo7"), intf("lo3", nil)}},
		{name: "other value", interfaces: []any{intf("lo1", nil), intf("lo2", "lo8")}, errors: 1},
		{name: "node in no entry", interfaces: []any{intf("lo1", nil), intf("lo2", nil)}, errors: 1},
		{name: "optional, reference found", optional: true, interfaces: []any{intf("lo1", nil), intf("lo2", "lo7")}},
		{name: "optional, other value", optional: true, interfaces: []any{intf("lo1", nil), intf("lo2", "lo8")}, warnings: 1},
		{name: "optional, node in no entry", optional: true, interfaces: []any{intf("lo1", nil)}, warnings: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			root := leafrefTree(t, tt.interfaces, nil, map[string]any{"leafref-optional": "lo7"})
			e, err := ops.NavigateSdcpbPath(ctx, root.Entry, &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("leafref-optional", nil)}})
			if err != nil {
				t.Fatal(err)
			}
			typ := e.GetSchema().GetField().GetType()
			typ.Leafref = "/interface/description"
			typ.OptionalInstance = tt.optional

			valConf := config.NewValidationConfig()
			valConf.DisabledValidators.DisableAll()
			valConf.DisabledValidators.Leafref = false
			valConf.DisableConcurrency = true
			result, _ := Validate(ctx, e, valConf, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))

			if got := len(result.ErrorsStr()); got != tt.errors {
				t.Errorf("got %d errors, want %d: %v", got, tt.errors, result.ErrorsStr())
			}
			if got := len(result.WarningsStr()); got != tt.warnings {
				t.Errorf("got %d warnings, want %d: %v", got, tt.warnings, result.WarningsStr())
			}
		})
	}
}
