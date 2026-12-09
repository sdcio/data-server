package tree

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/openconfig/ygot/ygot"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/pool"
	"github.com/sdcio/data-server/pkg/tree/api"
	"github.com/sdcio/data-server/pkg/tree/consts"
	jsonImporter "github.com/sdcio/data-server/pkg/tree/importer/json"
	"github.com/sdcio/data-server/pkg/tree/ops"
	"github.com/sdcio/data-server/pkg/tree/processors"
	"github.com/sdcio/data-server/pkg/tree/types"
	"github.com/sdcio/data-server/pkg/utils/testhelper"
	sdcio_schema "github.com/sdcio/data-server/tests/sdcioygot"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"github.com/sdcio/sdc-protos/tree_persist"
	"go.uber.org/mock/gomock"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestRootEntry_TreeExport(t *testing.T) {
	owner1 := "owner1"
	owner2 := "owner2"
	tc := NewTreeContext(nil, pool.NewSharedTaskPool(context.Background(), runtime.GOMAXPROCS(0)))

	type args struct {
		owner    string
		priority int32
	}
	tests := []struct {
		name                  string
		sharedEntryAttributes func() *sharedEntryAttributes
		args                  args
		want                  func(*testing.T) *tree_persist.Intent
		wantErr               bool
	}{
		{
			name: "Only LeafVariant at Root",
			sharedEntryAttributes: func() *sharedEntryAttributes {
				result := &sharedEntryAttributes{
					parent:       nil,
					pathElemName: "",
					childs:       api.NewChildMap(),
					schemaMutex:  sync.RWMutex{},
					cacheMutex:   sync.Mutex{},
					treeContext:  tc,
				}
				result.leafVariants = api.NewLeafVariants(tc, result)

				result.leafVariants.Add(
					api.NewLeafEntry(
						types.NewUpdate(nil,
							&sdcpb.TypedValue{
								Value: &sdcpb.TypedValue_StringVal{StringVal: "Value"},
							}, 500, owner1, 0,
						),
						types.NewUpdateInsertFlags(), result),
				)

				return result
			},
			args: args{
				owner:    owner1,
				priority: 500,
			},
			want: func(t *testing.T) *tree_persist.Intent {
				lv, err := proto.Marshal(&sdcpb.TypedValue{Value: &sdcpb.TypedValue_StringVal{StringVal: "Value"}})
				if err != nil {
					t.Fatal(err)
				}

				result := &tree_persist.Intent{
					IntentName: owner1,
					Priority:   500,
					Root: &tree_persist.TreeElement{
						Name:        "",
						Childs:      []*tree_persist.TreeElement{},
						LeafVariant: lv,
					},
				}
				return result
			},
		},
		{
			name: "LeafVariants at Childs",
			sharedEntryAttributes: func() *sharedEntryAttributes {
				// create root sharedEntryAttributes
				result := &sharedEntryAttributes{
					parent:       nil,
					pathElemName: "",
					childs:       api.NewChildMap(),
					schemaMutex:  sync.RWMutex{},
					cacheMutex:   sync.Mutex{},
					treeContext:  tc,
				}
				result.leafVariants = api.NewLeafVariants(tc, result)

				// create /interface sharedEntryAttributes
				interf := &sharedEntryAttributes{
					parent:       result,
					pathElemName: "interface",
					childs:       api.NewChildMap(),
					schemaMutex:  sync.RWMutex{},
					cacheMutex:   sync.Mutex{},
				}
				interf.leafVariants = api.NewLeafVariants(tc, interf)
				// add interf to result (root)
				_ = result.childs.AddOrGet(interf)

				// add interface LeafVariant
				interf.leafVariants.Add(
					api.NewLeafEntry(
						types.NewUpdate(nil,
							&sdcpb.TypedValue{
								Value: &sdcpb.TypedValue_StringVal{StringVal: "Value"},
							}, 500, owner1, 0,
						),
						types.NewUpdateInsertFlags(), result),
				)

				return result
			},
			args: args{
				owner:    owner1,
				priority: 500,
			},
			want: func(t *testing.T) *tree_persist.Intent {
				lv, err := proto.Marshal(&sdcpb.TypedValue{Value: &sdcpb.TypedValue_StringVal{StringVal: "Value"}})
				if err != nil {
					t.Fatal(err)
				}

				result := &tree_persist.Intent{
					IntentName: owner1,
					Priority:   500,
					Root: &tree_persist.TreeElement{
						Name: "",
						Childs: []*tree_persist.TreeElement{
							{
								Name:        "interface",
								LeafVariant: lv,
							},
						},
					},
				}
				return result
			},
		},
		{
			name: "LeafVariants at Childs including other owners",
			sharedEntryAttributes: func() *sharedEntryAttributes {
				// create root sharedEntryAttributes
				result := &sharedEntryAttributes{
					parent:       nil,
					pathElemName: "",
					childs:       api.NewChildMap(),
					schemaMutex:  sync.RWMutex{},
					cacheMutex:   sync.Mutex{},
					treeContext:  tc,
				}
				result.leafVariants = api.NewLeafVariants(tc, result)

				// create /interface sharedEntryAttributes
				interf := &sharedEntryAttributes{
					parent:       result,
					pathElemName: "interface",
					childs:       api.NewChildMap(),
					schemaMutex:  sync.RWMutex{},
					cacheMutex:   sync.Mutex{},
				}
				interf.leafVariants = api.NewLeafVariants(tc, interf)
				// add interf to result (root)
				_ = result.childs.AddOrGet(interf)

				// add interface LeafVariant
				interf.leafVariants.Add(
					api.NewLeafEntry(
						types.NewUpdate(nil,
							&sdcpb.TypedValue{
								Value: &sdcpb.TypedValue_StringVal{StringVal: "Value"},
							}, 500, owner1, 0,
						),
						types.NewUpdateInsertFlags(), result),
				)
				// add interface LeafVariant
				interf.leafVariants.Add(
					api.NewLeafEntry(
						types.NewUpdate(nil,
							&sdcpb.TypedValue{
								Value: &sdcpb.TypedValue_StringVal{StringVal: "OtherValue"},
							}, 50, owner2, 0,
						),
						types.NewUpdateInsertFlags(), result),
				)

				// create /system sharedEntryAttributes
				system := &sharedEntryAttributes{
					parent:       result,
					pathElemName: "system",
					childs:       api.NewChildMap(),
					schemaMutex:  sync.RWMutex{},
					cacheMutex:   sync.Mutex{},
				}
				system.leafVariants = api.NewLeafVariants(tc, system)
				// add system to result (root)
				_ = result.childs.AddOrGet(system)

				// add interface LeafVariant
				interf.leafVariants.Add(
					api.NewLeafEntry(
						types.NewUpdate(nil,
							&sdcpb.TypedValue{
								Value: &sdcpb.TypedValue_StringVal{StringVal: "Value"},
							}, 50, owner2, 0,
						),
						types.NewUpdateInsertFlags(), result),
				)

				return result
			},
			args: args{
				owner:    owner1,
				priority: 500,
			},
			want: func(t *testing.T) *tree_persist.Intent {
				lv, err := proto.Marshal(&sdcpb.TypedValue{Value: &sdcpb.TypedValue_StringVal{StringVal: "Value"}})
				if err != nil {
					t.Error(err)
				}

				result := &tree_persist.Intent{
					IntentName: owner1,
					Priority:   500,
					Root: &tree_persist.TreeElement{
						Name: "",
						Childs: []*tree_persist.TreeElement{
							{
								Name:        "interface",
								LeafVariant: lv,
							},
						},
					},
				}
				return result
			},
		},
		{
			name: "Export Non-Existing Owner",
			sharedEntryAttributes: func() *sharedEntryAttributes {
				// create root sharedEntryAttributes
				result := &sharedEntryAttributes{
					parent:       nil,
					pathElemName: "",
					childs:       api.NewChildMap(),
					schemaMutex:  sync.RWMutex{},
					cacheMutex:   sync.Mutex{},
					treeContext:  tc,
				}
				result.leafVariants = api.NewLeafVariants(tc, result)

				// create /interface sharedEntryAttributes
				interf := &sharedEntryAttributes{
					parent:       result,
					pathElemName: "interface",
					childs:       api.NewChildMap(),
					schemaMutex:  sync.RWMutex{},
					cacheMutex:   sync.Mutex{},
				}
				interf.leafVariants = api.NewLeafVariants(tc, interf)
				// add interf to result (root)
				_ = result.childs.AddOrGet(interf)

				// add interface LeafVariant
				interf.leafVariants.Add(
					api.NewLeafEntry(
						types.NewUpdate(nil,
							&sdcpb.TypedValue{
								Value: &sdcpb.TypedValue_StringVal{StringVal: "Value"},
							}, 500, owner1, 0,
						),
						types.NewUpdateInsertFlags(), result),
				)

				return result
			},
			args: args{
				owner:    owner2,
				priority: 50,
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &RootEntry{
				Entry: tt.sharedEntryAttributes(),
			}
			got, err := ops.TreeExport(r.Entry, tt.args.owner, tt.args.priority, false)
			if (err != nil) != tt.wantErr {
				t.Fatalf("RootEntry.TreeExport() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if !tt.wantErr && !proto.Equal(got, tt.want(t)) {
				t.Fatalf("RootEntry.TreeExport() = %v, want %v", got, tt.want(t))
			}
		})
	}
}

func TestRootEntry_DeleteSubtreePaths(t *testing.T) {
	owner1 := "owner1"

	type args struct {
		deletes    types.DeleteEntriesList
		intentName string
	}
	tests := []struct {
		name string
		re   func() ygot.GoStruct
		args args
	}{
		{
			name: "Delete one",
			args: args{
				deletes:    types.DeleteEntriesList{},
				intentName: owner1,
			},
			re: func() ygot.GoStruct {
				return &sdcio_schema.Device{
					Doublekey: map[sdcio_schema.SdcioModel_Doublekey_Key]*sdcio_schema.SdcioModel_Doublekey{
						{
							Key1: "k1.1",
							Key2: "k1.2",
						}: {
							Key1:    ygot.String("k1.1"),
							Key2:    ygot.String("k1.2"),
							Mandato: ygot.String("TheMandatoryValue1"),
							Cont: &sdcio_schema.SdcioModel_Doublekey_Cont{
								Value1: ygot.String("containerval1.1"),
								Value2: ygot.String("containerval1.2"),
							},
						},
						{
							Key1: "k2.1",
							Key2: "k2.2",
						}: {
							Key1:    ygot.String("k2.1"),
							Key2:    ygot.String("k2.2"),
							Mandato: ygot.String("TheMandatoryValue2"),
							Cont: &sdcio_schema.SdcioModel_Doublekey_Cont{
								Value1: ygot.String("containerval2.1"),
								Value2: ygot.String("containerval2.2"),
							},
						},
						{
							Key1: "k1.1",
							Key2: "k1.3",
						}: {
							Key1:    ygot.String("k1.1"),
							Key2:    ygot.String("k1.3"),
							Mandato: ygot.String("TheMandatoryValue1"),
							Cont: &sdcio_schema.SdcioModel_Doublekey_Cont{
								Value1: ygot.String("containerval1.1"),
								Value2: ygot.String("containerval1.2"),
							},
						},
					},
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {

			// create a gomock controller
			controller := gomock.NewController(t)
			defer controller.Finish()

			ctx := context.Background()

			sc, schema, err := testhelper.InitSDCIOSchema()
			if err != nil {
				t.Fatal(err)
			}
			scb := schemaClient.NewSchemaClientBound(schema, sc)
			tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))

			root, err := NewTreeRoot(ctx, tc)
			if err != nil {
				t.Fatal(err)
			}

			_, err = testhelper.LoadYgotStructIntoTreeRoot(ctx, tt.re(), root.Entry, owner1, 500, false, testhelper.FlagsNew)
			if err != nil {
				t.Fatal(err)
			}

			err = root.FinishInsertionPhase(ctx)
			if err != nil {
				t.Fatal(err)
			}

			fmt.Println(root.String())

			err = root.DeleteBranchPaths(ctx, tt.args.deletes, tt.args.intentName)
			if err != nil {
				t.Fatal(err)
			}

			fmt.Println(root.String())

		})
	}
}

func TestRootEntry_FinishInsertionPhase_ExplicitDeleteOfMissingPathIsSkipped(t *testing.T) {
	ctx := context.Background()
	mockCtrl := gomock.NewController(t)
	defer mockCtrl.Finish()

	scb, err := testhelper.GetSchemaClientBound(t, mockCtrl)
	if err != nil {
		t.Fatal(err)
	}
	p := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
	root, err := NewTreeRoot(ctx, NewTreeContext(scb, p))
	if err != nil {
		t.Fatal(err)
	}

	runningJSON := map[string]any{
		"doublekey": []any{
			map[string]any{"key1": "k1bar", "key2": "k2foo", "mandato": "val1"},
			map[string]any{"key1": "k1bar", "key2": "k2other", "mandato": "val2"},
		},
	}
	if _, err := root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(runningJSON, consts.RunningIntentName, consts.RunningValuesPrio, false), testhelper.FlagsExisting, p); err != nil {
		t.Fatal(err)
	}

	ps := sdcpb.NewPathSet().
		AddPath(&sdcpb.Path{Elem: []*sdcpb.PathElem{{Name: "doublekey", Key: map[string]string{"key1": "missing", "key2": "missing"}}, {Name: "mandato"}}}).
		AddPath(&sdcpb.Path{Elem: []*sdcpb.PathElem{{Name: "doublekey", Key: map[string]string{"key1": "k1bar", "key2": "k2foo"}}}})
	root.GetTreeContext().ExplicitDeletes().Add(consts.RevertRunningName, consts.RevertRunningPrio, ps)

	if err := root.FinishInsertionPhase(ctx); err != nil {
		t.Fatal(err)
	}

	dels, err := ops.GetDeletes(root.Entry)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/doublekey[key1=k1bar][key2=k2foo]"}
	if diff := cmp.Diff(want, dels.SdcpbPaths().ToXPathSlice()); diff != "" {
		t.Fatalf("GetDeletes() mismatch (-want +got):\n%s", diff)
	}
}

func TestRootEntry_AddUpdatesRecursive(t *testing.T) {
	ctx := context.Background()
	sc, schema, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatal(err)
	}
	scb := schemaClient.NewSchemaClientBound(schema, sc)
	tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))

	type fields struct {
		sharedEntryAttributes func(t *testing.T) *sharedEntryAttributes
	}
	type args struct {
		pau   []*types.PathAndUpdate
		flags *types.UpdateInsertFlags
	}
	tests := []struct {
		name    string
		fields  fields
		args    args
		wantErr bool
		want    func(t *testing.T) *RootEntry
	}{
		{
			name: "simple add",
			fields: fields{
				sharedEntryAttributes: func(t *testing.T) *sharedEntryAttributes {
					s, err := NewSharedEntryAttributes(ctx, nil, "", tc)
					if err != nil {
						t.Fatal(err)
					}
					schema, err := tc.schemaClient.GetSchemaSdcpbPath(ctx, nil)
					if err != nil {
						t.Fatal(err)
					}
					s.schema = schema.GetSchema()
					s.leafVariants = api.NewLeafVariants(tc, s)
					return s
				},
			},
			args: args{
				pau: []*types.PathAndUpdate{
					types.NewPathAndUpdate(
						&sdcpb.Path{
							Elem: []*sdcpb.PathElem{
								sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
								sdcpb.NewPathElem("description", nil),
							},
						},
						types.NewUpdate(nil, testhelper.GetStringTvProto("test"), *proto.Int32(5), "owner1", 0),
					),
					types.NewPathAndUpdate(
						&sdcpb.Path{
							Elem: []*sdcpb.PathElem{
								sdcpb.NewPathElem("network-instance", map[string]string{
									"name": "ni1",
								}),
								sdcpb.NewPathElem("protocol", nil),
								sdcpb.NewPathElem("bgp", nil),
							},
						},
						types.NewUpdate(nil, &sdcpb.TypedValue{Value: &sdcpb.TypedValue_EmptyVal{EmptyVal: &emptypb.Empty{}}}, *proto.Int32(5), "owner1", 0),
					),
				},
				flags: types.NewUpdateInsertFlags(),
			},
			want: func(t *testing.T) *RootEntry {
				s, err := NewSharedEntryAttributes(ctx, nil, "", tc)
				if err != nil {
					t.Fatal(err)
				}

				jsonByte := []byte(`{
	"interface": [
		{
			"name": "ethernet-1/1",
			"description": "test"
		}
	],
	"network-instance": [
		{
			"name": "ni1",
			"protocol":	{
					"bgp": {}
			}
		}
	]
}`)
				var jsonAny any
				err = json.Unmarshal(jsonByte, &jsonAny)
				if err != nil {
					t.Fatal(err)
				}

				vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
				ImportConfigProcessor := processors.NewImportConfigProcessor(jsonImporter.NewJsonTreeImporter(jsonAny, "owner1", 5, false), types.NewUpdateInsertFlags())
				err = ImportConfigProcessor.Run(ctx, s, vpf)
				if err != nil {
					t.Fatal(err)
				}

				return &RootEntry{Entry: s}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &RootEntry{
				Entry: tt.fields.sharedEntryAttributes(t),
			}
			if err := r.AddUpdatesRecursive(ctx, tt.args.pau, tt.args.flags); (err != nil) != tt.wantErr {
				t.Errorf("RootEntry.AddUpdatesRecursive() error = %v, wantErr %v", err, tt.wantErr)
			}

			if diff := cmp.Diff(tt.want(t).String(), r.String()); diff != "" {
				t.Fatalf("mismatch (-want +got)\n%s", diff)
			}
		})
	}
}

func TestRootEntry_GetUpdatesForOwner(t *testing.T) {
	ctx := context.Background()
	sc, schema, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatal(err)
	}
	scb := schemaClient.NewSchemaClientBound(schema, sc)

	owner1 := "owner1"
	owner2 := "owner2"

	tests := []struct {
		name      string
		rootEntry func(t *testing.T) *RootEntry
		owner     string
		want      func(t *testing.T) *RootEntry
	}{
		{
			name: "One",
			rootEntry: func(t *testing.T) *RootEntry {
				tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
				root, err := NewTreeRoot(ctx, tc)
				if err != nil {
					t.Fatal(err)
				}
				_, err = testhelper.LoadYgotStructIntoTreeRoot(ctx, testhelper.Config1(), root.Entry, owner1, 500, false, testhelper.FlagsNew)
				if err != nil {
					t.Fatal(err)
				}
				_, err = testhelper.LoadYgotStructIntoTreeRoot(ctx, testhelper.Config2(), root.Entry, owner2, 400, false, testhelper.FlagsNew)
				if err != nil {
					t.Fatal(err)
				}
				err = root.FinishInsertionPhase(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return root
			},
			owner: owner1,
			want: func(t *testing.T) *RootEntry {
				tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
				root, err := NewTreeRoot(ctx, tc)
				if err != nil {
					t.Fatal(err)
				}
				_, err = testhelper.LoadYgotStructIntoTreeRoot(ctx, testhelper.Config1(), root.Entry, owner1, 500, false, testhelper.FlagsNew)
				if err != nil {
					t.Fatal(err)
				}
				err = root.FinishInsertionPhase(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return root
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := tt.rootEntry(t)
			got := root.GetUpdatesForOwner(tt.owner).ToPathAndUpdateSlice()

			tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
			resultRoot, err := NewTreeRoot(ctx, tc)
			if err != nil {
				t.Fatal(err)
			}
			err = resultRoot.AddUpdatesRecursive(ctx, got, testhelper.FlagsNew)
			if err != nil {
				t.Fatal(err)
			}

			err = resultRoot.FinishInsertionPhase(ctx)
			if err != nil {
				t.Fatal(err)
			}

			wantStr := tt.want(t).String()

			if diff := cmp.Diff(wantStr, resultRoot.String()); diff != "" {
				t.Errorf("GetUpdatesForOwner mismatch (-want +got):\n%s", diff)

				t.Logf("Want:\n%s", wantStr)
				t.Logf("Got:\n%s", resultRoot.String())
			}
		})
	}
}

func TestRootEntry_ExplicitDeleteBelowDeletedIntentWins(t *testing.T) {
	type intent struct {
		name string
		prio int32
		val  string
	}
	intents := []intent{{name: "A", prio: 5, val: "hallo a"}, {name: "B", prio: 10, val: "hallo b"}}

	for _, onlyIntended := range []bool{false, true} {
		for _, order := range [][]intent{{intents[0], intents[1]}, {intents[1], intents[0]}} {
			t.Run(fmt.Sprintf("onlyIntended=%t/first=%s", onlyIntended, order[0].name), func(t *testing.T) {
				ctx := context.Background()
				mockCtrl := gomock.NewController(t)
				defer mockCtrl.Finish()

				scb, err := testhelper.GetSchemaClientBound(t, mockCtrl)
				if err != nil {
					t.Fatal(err)
				}
				p := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
				root, err := NewTreeRoot(ctx, NewTreeContext(scb, p))
				if err != nil {
					t.Fatal(err)
				}

				importJSON := func(owner string, prio int32, val string) {
					conf := map[string]any{"patterntest": val}
					if _, err := root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(conf, owner, prio, false), testhelper.FlagsExisting, p); err != nil {
						t.Fatal(err)
					}
				}
				importJSON(consts.RunningIntentName, consts.RunningValuesPrio, "hallo a")
				for _, i := range order {
					importJSON(i.name, i.prio, i.val)
				}

				ps := sdcpb.NewPathSet().AddPath(&sdcpb.Path{Elem: []*sdcpb.PathElem{{Name: "patterntest"}}})
				root.GetTreeContext().ExplicitDeletes().Add("E", 7, ps)

				marker := processors.NewOwnerDeleteMarker(&processors.OwnerDeleteMarkerProcessorParams{Owner: "A", OnlyIntended: onlyIntended})
				if err := marker.Run(root.Entry, p); err != nil {
					t.Fatal(err)
				}

				if err := root.FinishInsertionPhase(ctx); err != nil {
					t.Fatal(err)
				}

				if upds := root.GetHighestPrecedence(true); len(upds) != 0 {
					t.Errorf("GetHighestPrecedence(true) = %v, want no updates", upds)
				}
				dels, err := root.GetDeletes()
				if err != nil {
					t.Fatal(err)
				}
				if diff := cmp.Diff([]string{"/patterntest"}, dels.SdcpbPaths().ToXPathSlice()); diff != "" {
					t.Errorf("GetDeletes() mismatch (-want +got):\n%s", diff)
				}
			})
		}
	}
}
