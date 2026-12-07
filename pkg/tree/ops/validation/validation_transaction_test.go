package validation_test

import (
	"context"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/sdcio/data-server/pkg/config"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/pool"
	"github.com/sdcio/data-server/pkg/tree"
	"github.com/sdcio/data-server/pkg/tree/consts"
	jsonImporter "github.com/sdcio/data-server/pkg/tree/importer/json"
	"github.com/sdcio/data-server/pkg/tree/ops/validation"
	"github.com/sdcio/data-server/pkg/tree/processors"
	"github.com/sdcio/data-server/pkg/tree/types"
	"github.com/sdcio/data-server/pkg/utils/testhelper"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

// txTree builds a transaction tree on the sdcio test schema the way the
// datastore does: running and stored intents first, then each request intent
// marked for deletion and its new content re-added.
type txTree struct {
	t    *testing.T
	ctx  context.Context
	pool pool.VirtualPoolFactory
	root *tree.RootEntry
}

func newTxTree(t *testing.T) *txTree {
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
	return &txTree{t: t, ctx: ctx, pool: p, root: root}
}

// existing adds content already applied before the transaction.
func (x *txTree) existing(owner string, prio int32, doc map[string]any) *txTree {
	return x.importDoc(owner, prio, doc, testhelper.FlagsExisting)
}

// running adds content of the target not owned by any intent.
func (x *txTree) running(doc map[string]any) *txTree {
	return x.existing(consts.RunningIntentName, consts.RunningValuesPrio, doc)
}

// readd adds the new content of an intent of the transaction.
func (x *txTree) readd(owner string, prio int32, doc map[string]any) *txTree {
	return x.importDoc(owner, prio, doc, testhelper.FlagsNew)
}

func (x *txTree) importDoc(owner string, prio int32, doc map[string]any, flags *types.UpdateInsertFlags) *txTree {
	x.t.Helper()
	if _, err := x.root.ImportConfig(x.ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(doc, owner, prio, false), flags, x.pool); err != nil {
		x.t.Fatal(err)
	}
	return x
}

// remove marks the content of owner as removed by the transaction; with
// onlyIntended it is an orphan delete.
func (x *txTree) remove(owner string, onlyIntended bool) *txTree {
	x.t.Helper()
	if err := processors.NewOwnerDeleteMarker(&processors.OwnerDeleteMarkerProcessorParams{Owner: owner, OnlyIntended: onlyIntended}).Run(x.root.Entry, x.pool); err != nil {
		x.t.Fatal(err)
	}
	return x
}

func (x *txTree) explicitDelete(owner string, prio int32, paths ...*sdcpb.Path) *txTree {
	x.root.GetTreeContext().ExplicitDeletes().Add(owner, prio, sdcpb.NewPathSet().AddPaths(paths))
	return x
}

// validate finishes the insertion phase and runs the validators enabled by enable.
func (x *txTree) validate(enable func(*config.Validators)) types.ValidationResults {
	x.t.Helper()
	if err := x.root.FinishInsertionPhase(x.ctx); err != nil {
		x.t.Fatal(err)
	}
	valConf := config.NewValidationConfig()
	valConf.DisabledValidators.DisableAll()
	enable(valConf.DisabledValidators)
	valConf.DisableConcurrency = true
	result, _ := validation.Validate(x.ctx, x.root.Entry, valConf, x.pool)
	return result
}

// errorCounts counts, per owner, the errors containing focus.
func errorCounts(res types.ValidationResults, focus string) map[string]int {
	counts := map[string]int{}
	for owner, r := range res {
		for _, e := range r.ErrorsString() {
			if strings.Contains(e, focus) {
				counts[owner]++
			}
		}
	}
	return counts
}

func enableRange(d *config.Validators)         { d.Range = false }
func enablePatternLength(d *config.Validators) { d.Pattern = false; d.Length = false }
func enableLeafref(d *config.Validators)       { d.Leafref = false }
func enableMust(d *config.Validators)          { d.MustStatement = false }
func enableLeafListMinMax(d *config.Validators) {
	d.LeafrefMinMaxAttributes = false
}

func niInterfaceRef(niType string, ifName string) map[string]any {
	ni := map[string]any{
		"name": "ni1",
		"interface": []any{map[string]any{
			"name": "ethernet-1/1",
			"interface-ref": map[string]any{
				"interface":    ifName,
				"subinterface": float64(5),
			},
		}},
	}
	if niType != "" {
		ni["type"] = niType
	}
	return map[string]any{"network-instance": []any{ni}}
}

func niWithType(niType string, withInterface bool) map[string]any {
	ni := map[string]any{"name": "ni1"}
	if niType != "" {
		ni["type"] = niType
	}
	if withInterface {
		ni["interface"] = []any{map[string]any{"name": "ethernet-1/1"}}
	}
	return map[string]any{"network-instance": []any{ni}}
}

var interfaceWithSubinterface5 = map[string]any{
	"interface": []any{map[string]any{
		"name":         "ethernet-1/1",
		"subinterface": []any{map[string]any{"index": float64(5)}},
	}},
}

// Validators check the value that remains after the transaction: a value
// being removed is not validated, the value taking over is, and a leaf that
// does not remain reads as its schema default.
func TestValidate_ChecksTheValueRemainingAfterTheTransaction(t *testing.T) {
	const (
		outOfRange = float64(4000)
		inRange    = float64(30)
	)
	tests := []findingCase{
		{
			name: "range: deleted invalid value above a valid one",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, map[string]any{"rangetestunsigned": outOfRange}).
					existing("B", 10, map[string]any{"rangetestunsigned": inRange}).
					remove("A", false)
			},
			enable: enableRange, focus: "rangetestunsigned", want: map[string]int{},
		},
		{
			name: "range: deleted valid value above an invalid one",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, map[string]any{"rangetestunsigned": inRange}).
					existing("B", 10, map[string]any{"rangetestunsigned": outOfRange}).
					remove("A", false)
			},
			enable: enableRange, focus: "rangetestunsigned", want: map[string]int{"B": 1},
		},
		{
			name: "range: invalid value dropped by a modified intent",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, map[string]any{"rangetestunsigned": outOfRange, "patterntest": "hallo 1"}).
					existing("B", 10, map[string]any{"rangetestunsigned": inRange}).
					remove("A", false).
					readd("A", 5, map[string]any{"patterntest": "hallo 1"})
			},
			enable: enableRange, focus: "rangetestunsigned", want: map[string]int{},
		},
		{
			name: "range: orphan delete validates the lower intent the device receives",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, map[string]any{"rangetestunsigned": outOfRange}).
					existing("B", 10, map[string]any{"rangetestunsigned": inRange}).
					remove("A", true)
			},
			enable: enableRange, focus: "rangetestunsigned", want: map[string]int{},
		},
		{
			name: "pattern and length: deleted invalid value above a valid one",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, map[string]any{"patterntest": "nope-way-too-long"}).
					existing("B", 10, map[string]any{"patterntest": "hallo 12"}).
					remove("A", false)
			},
			enable: enablePatternLength, focus: "patterntest", want: map[string]int{},
		},
		{
			name: "pattern and length: deleted valid value above an invalid one",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, map[string]any{"patterntest": "hallo 12"}).
					existing("B", 10, map[string]any{"patterntest": "nope-way-too-long"}).
					remove("A", false)
			},
			enable: enablePatternLength, focus: "patterntest", want: map[string]int{"B": 2},
		},
		{
			name: "leaf-list min-elements: deleted short list above a valid one",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, map[string]any{"leaflist": map[string]any{"entry": []any{"a"}}}).
					existing("B", 10, map[string]any{"leaflist": map[string]any{"entry": []any{"a", "b"}}}).
					remove("A", false)
			},
			enable: enableLeafListMinMax, focus: "leaflist", want: map[string]int{},
		},
		{
			name: "leafref: deleted dangling reference above a resolving one",
			build: func(x *txTree) *txTree {
				return x.running(interfaceWithSubinterface5).
					existing("A", 5, niInterfaceRef("", "ethernet-1/9")).
					existing("B", 10, niInterfaceRef("", "ethernet-1/1")).
					remove("A", false)
			},
			enable: enableLeafref, focus: "missing leaf reference", want: map[string]int{},
		},
		{
			name: "leafref: deleted resolving reference above a dangling one",
			build: func(x *txTree) *txTree {
				return x.running(interfaceWithSubinterface5).
					existing("A", 5, niInterfaceRef("", "ethernet-1/1")).
					existing("B", 10, niInterfaceRef("", "ethernet-1/9")).
					remove("A", false)
			},
			enable: enableLeafref, focus: "missing leaf reference", want: map[string]int{"B": 2},
		},
		{
			name: "must: reads the remaining value, not the deleted one",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, niWithType("host", false)).
					existing("B", 10, niWithType("default", true)).
					remove("A", false)
			},
			enable: enableMust, focus: "type host", want: map[string]int{},
		},
		{
			name: "must: fails on the remaining value under a deleted valid one",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, niWithType("default", false)).
					existing("B", 10, niWithType("host", true)).
					remove("A", false)
			},
			enable: enableMust, focus: "type host", want: map[string]int{"B": 1},
		},
		{
			name: "must: a leaf that does not remain reads as its default",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, niWithType("host", false)).
					existing("B", 10, niWithType("", true)).
					remove("A", false)
			},
			enable: enableMust, focus: "type host", want: map[string]int{},
		},
	}
	runFindingCases(t, tests)
}

// findingCase validates the tree built by build with the validators enabled by
// enable and expects, per owner, want errors containing focus.
type findingCase struct {
	name   string
	build  func(*txTree) *txTree
	enable func(*config.Validators)
	focus  string
	want   map[string]int
}

func runFindingCases(t *testing.T, tests []findingCase) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := tt.build(newTxTree(t)).validate(tt.enable)
			if diff := cmp.Diff(tt.want, errorCounts(res, tt.focus)); diff != "" {
				t.Errorf("errors containing %q per owner (-want +got)\n%s\nall findings:\n%s", tt.focus, diff, res)
			}
		})
	}
}

func enableMandatory(d *config.Validators)      { d.Mandatory = false }
func enableMinMaxElements(d *config.Validators) { d.MaxElements = false }

func doublekeyEntry(cont map[string]any, mandato string) map[string]any {
	entry := map[string]any{"key1": "k1a", "key2": "k2a", "cont": cont}
	if mandato != "" {
		entry["mandato"] = mandato
	}
	return map[string]any{"doublekey": []any{entry}}
}

func listMinMaxEntries(keys ...string) map[string]any {
	entries := make([]any, 0, len(keys))
	for _, k := range keys {
		entries = append(entries, map[string]any{"keyAttr": k})
	}
	return map[string]any{"list-minmax": map[string]any{"entries": entries}}
}

func niInterfaces(niType string, names ...string) map[string]any {
	ifs := make([]any, 0, len(names))
	for _, n := range names {
		ifs = append(ifs, map[string]any{"name": n})
	}
	ni := map[string]any{"name": "ni1", "interface": ifs}
	if niType != "" {
		ni["type"] = niType
	}
	return map[string]any{"network-instance": []any{ni}}
}

// subinterface0 is subinterface 0 of an interface whose name no subinterface type supports.
func subinterface0(attrs map[string]any) map[string]any {
	sub := map[string]any{"index": float64(0)}
	for k, v := range attrs {
		sub[k] = v
	}
	return map[string]any{"interface": []any{map[string]any{
		"name":         "mgmt0",
		"subinterface": []any{sub},
	}}}
}

// A finding on a container, list or list entry belongs to every intent whose
// values remain below it; without such an intent it goes to running when only
// running content remains, else to the unattributed placeholder.
func TestValidate_AttributesFindingsToTheOwnersOfTheRemainingContent(t *testing.T) {
	mandatoPath := &sdcpb.Path{Elem: []*sdcpb.PathElem{
		sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k1a", "key2": "k2a"}),
		sdcpb.NewPathElem("mandato", nil),
	}}
	runFindingCases(t, []findingCase{
		{
			name: "mandatory child: every intent below the list entry",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, doublekeyEntry(map[string]any{"value1": "a"}, "")).
					existing("B", 10, doublekeyEntry(map[string]any{"value2": "b"}, ""))
			},
			enable: enableMandatory, focus: "mandato", want: map[string]int{"A": 1, "B": 1},
		},
		{
			name: "mandatory child: a deleted intent is not blamed",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, doublekeyEntry(map[string]any{"value1": "a"}, "m")).
					existing("B", 10, doublekeyEntry(map[string]any{"value2": "b"}, "")).
					remove("A", false)
			},
			enable: enableMandatory, focus: "mandato", want: map[string]int{"B": 1},
		},
		{
			name: "mandatory child: an explicit delete is not blamed",
			build: func(x *txTree) *txTree {
				return x.existing("A", 10, doublekeyEntry(map[string]any{"value1": "a"}, "m")).
					explicitDelete("E", 5, mandatoPath)
			},
			enable: enableMandatory, focus: "mandato", want: map[string]int{"A": 1},
		},
		{
			name: "mandatory child: running only is brownfield",
			build: func(x *txTree) *txTree {
				return x.running(doublekeyEntry(map[string]any{"value1": "run"}, "")).
					existing("A", 5, map[string]any{"patterntest": "hallo 1"})
			},
			enable: enableMandatory, focus: "mandato", want: map[string]int{consts.RunningIntentName: 1},
		},
		{
			name: "mandatory child: intents below are blamed, not running",
			build: func(x *txTree) *txTree {
				return x.running(doublekeyEntry(map[string]any{"value1": "run"}, "")).
					existing("A", 5, doublekeyEntry(map[string]any{"value2": "a"}, ""))
			},
			enable: enableMandatory, focus: "mandato", want: map[string]int{"A": 1},
		},
		{
			name: "mandatory child: content kept only by an orphan delete without running is unattributed",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, doublekeyEntry(map[string]any{"value1": "a"}, "")).
					remove("A", true)
			},
			enable: enableMandatory, focus: "mandato", want: map[string]int{consts.UnattributedOwnerName: 1},
		},
		{
			name: "mandatory child: content kept by an orphan delete with running is brownfield",
			build: func(x *txTree) *txTree {
				return x.running(doublekeyEntry(map[string]any{"value1": "a"}, "")).
					existing("A", 5, doublekeyEntry(map[string]any{"value1": "a"}, "")).
					remove("A", true)
			},
			enable: enableMandatory, focus: "mandato", want: map[string]int{consts.RunningIntentName: 1},
		},
		{
			name: "must on a list: every intent owning an entry",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, niInterfaces("host", "ethernet-1/1")).
					existing("B", 10, niInterfaces("", "ethernet-1/2"))
			},
			enable: enableMust, focus: "type host", want: map[string]int{"A": 1, "B": 1},
		},
		{
			name: "must on a leaf: the owner of its value only",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, subinterface0(map[string]any{"type": "routed"})).
					existing("B", 10, subinterface0(map[string]any{"description": "b"}))
			},
			enable: enableMust, focus: "type not supported", want: map[string]int{"A": 1},
		},
		{
			name: "list min-elements: every intent owning an entry",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, listMinMaxEntries("e1")).
					existing("B", 10, listMinMaxEntries("e1"))
			},
			enable: enableMinMaxElements, focus: "Min-Elements", want: map[string]int{"A": 1, "B": 1},
		},
		{
			name: "list max-elements: every intent owning an entry",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, listMinMaxEntries("e1", "e2")).
					existing("B", 10, listMinMaxEntries("e3", "e4"))
			},
			enable: enableMinMaxElements, focus: "Max-Elements", want: map[string]int{"A": 1, "B": 1},
		},
		{
			name: "list min-elements: reported unattributed when no owner remains",
			build: func(x *txTree) *txTree {
				return x.existing("A", 5, listMinMaxEntries("e1")).
					remove("A", true)
			},
			enable: enableMinMaxElements, focus: "Min-Elements", want: map[string]int{consts.UnattributedOwnerName: 1},
		},
		{
			name: "list min-elements: running only is brownfield",
			build: func(x *txTree) *txTree {
				return x.running(listMinMaxEntries("e1"))
			},
			enable: enableMinMaxElements, focus: "Min-Elements", want: map[string]int{consts.RunningIntentName: 1},
		},
	})
}
