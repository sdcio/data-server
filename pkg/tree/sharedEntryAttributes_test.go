package tree

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/openconfig/ygot/ygot"
	"github.com/sdcio/data-server/pkg/config"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/pool"
	"github.com/sdcio/data-server/pkg/tree/api"
	"github.com/sdcio/data-server/pkg/tree/consts"
	jsonImporter "github.com/sdcio/data-server/pkg/tree/importer/json"
	"github.com/sdcio/data-server/pkg/tree/importer/proto"
	"github.com/sdcio/data-server/pkg/tree/ops"
	"github.com/sdcio/data-server/pkg/tree/ops/validation"
	"github.com/sdcio/data-server/pkg/tree/processors"
	"github.com/sdcio/data-server/pkg/tree/types"
	"github.com/sdcio/data-server/pkg/utils/testhelper"
	sdcio_schema "github.com/sdcio/data-server/tests/sdcioygot"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"go.uber.org/mock/gomock"
	"google.golang.org/protobuf/encoding/protojson"
)

func Test_sharedEntryAttributes_checkAndCreateKeysAsLeafs(t *testing.T) {
	controller := gomock.NewController(t)
	defer controller.Finish()

	sc, schema, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	scb := schemaClient.NewSchemaClientBound(schema, sc)

	tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))

	root, err := NewTreeRoot(ctx, tc)
	if err != nil {
		t.Error(err)
	}

	flags := types.NewUpdateInsertFlags()
	flags.SetNewFlag()

	prio := int32(5)
	intentName := "intent1"

	p := &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}}

	_, err = ops.AddUpdateRecursive(ctx, root.Entry, p, types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio, intentName, 0), flags)
	if err != nil {
		t.Error(err)
	}

	p = &sdcpb.Path{
		Elem: []*sdcpb.PathElem{
			sdcpb.NewPathElem("doublekey", map[string]string{
				"key1": "k11.1",
				"key2": "k21.3",
			}),
			sdcpb.NewPathElem("mandato", nil),
		},
	}

	_, err = ops.AddUpdateRecursive(ctx, root.Entry, p, types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValue1"), prio, intentName, 0), flags)
	if err != nil {
		t.Error(err)
	}

	t.Log(root.String())

	fmt.Println(root.String())
	err = root.FinishInsertionPhase(ctx)
	if err != nil {
		t.Error(err)
	}
	fmt.Println(root.String())

	// TODO: check the result
}

func Test_sharedEntryAttributes_DeepCopy(t *testing.T) {
	owner1 := "owner1"
	tests := []struct {
		name string
		root func() *RootEntry
	}{
		{
			name: "just rootEntry",
			root: func() *RootEntry {
				tc := NewTreeContext(nil, pool.NewSharedTaskPool(context.Background(), runtime.GOMAXPROCS(0)))

				var e api.Entry
				e = &sharedEntryAttributes{
					identity:         api.LocalIdentity("__root__"),
					childs:           api.NewChildMap(),
					choicesResolvers: api.ChoiceResolvers{},
					parent:           nil,
					treeContext:      tc,
					leafVariants:     api.NewLeafVariants(tc, e),
				}
				r := &RootEntry{
					Entry: e,
				}

				return r
			},
		},
		{
			name: "more complex tree",
			root: func() *RootEntry {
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
					t.Error(err)
				}

				jconfStr, err := ygot.EmitJSON(testhelper.Config1(), &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: true,
				})
				if err != nil {
					t.Error(err)
				}

				var jsonConfAny any
				err = json.Unmarshal([]byte(jconfStr), &jsonConfAny)
				if err != nil {
					t.Error(err)
				}

				newFlag := types.NewUpdateInsertFlags()

				vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
				_, err = root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(jsonConfAny, owner1, 500, false), newFlag, vpf)
				if err != nil {
					t.Error(err)
				}

				err = root.FinishInsertionPhase(ctx)
				if err != nil {
					t.Error(err)
				}
				return root
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := tt.root()

			ctx := context.Background()

			newRoot, err := root.DeepCopy(ctx)
			if err != nil {
				return
			}

			if diff := cmp.Diff(root.String(), newRoot.String()); diff != "" {
				t.Errorf("mismatching trees (-want +got)\n%s", diff)
				return
			}
		})
	}
}

func Test_sharedEntryAttributes_DeleteSubtree(t *testing.T) {
	owner1 := "owner1"
	owner2 := "owner2"
	ctx := context.TODO()
	type args struct {
		relativePath *sdcpb.Path
		owner        string
	}
	tests := []struct {
		name                  string
		sharedEntryAttributes func(t *testing.T) api.Entry
		args                  args
		wantErr               bool
		// skipLeafCheck: path may not exist; idempotent DeleteBranch returns nil without deleting anything.
		skipLeafCheck bool
	}{
		{
			name: "one",
			sharedEntryAttributes: func(t *testing.T) api.Entry {
				mockCtrl := gomock.NewController(t)
				defer mockCtrl.Finish()

				scb, err := testhelper.GetSchemaClientBound(t, mockCtrl)
				if err != nil {
					t.Fatal(err)
				}

				tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
				root, err := NewTreeRoot(ctx, tc)
				if err != nil {
					t.Fatal(err)
				}
				_, err = testhelper.LoadYgotStructIntoTreeRoot(ctx, testhelper.Config1(), root.Entry, owner1, 5, false, testhelper.FlagsNew)
				if err != nil {
					t.Fatal(err)
				}
				_, err = testhelper.LoadYgotStructIntoTreeRoot(ctx, testhelper.Config2(), root.Entry, owner2, 10, false, testhelper.FlagsNew)
				if err != nil {
					t.Fatal(err)
				}

				err = root.FinishInsertionPhase(ctx)
				if err != nil {
					t.Fatal(err)
				}

				return root.Entry
			},
			args: args{
				relativePath: &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", nil)}},
				owner:        owner1,
			},
			wantErr: false,
		},
		{
			name: "wrong path",
			sharedEntryAttributes: func(t *testing.T) api.Entry {
				mockCtrl := gomock.NewController(t)
				defer mockCtrl.Finish()

				scb, err := testhelper.GetSchemaClientBound(t, mockCtrl)
				if err != nil {
					t.Fatal(err)
				}

				tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
				root, err := NewTreeRoot(ctx, tc)
				if err != nil {
					t.Fatal(err)
				}
				_, err = testhelper.LoadYgotStructIntoTreeRoot(ctx, testhelper.Config1(), root.Entry, owner1, 5, false, testhelper.FlagsNew)
				if err != nil {
					t.Fatal(err)
				}
				_, err = testhelper.LoadYgotStructIntoTreeRoot(ctx, testhelper.Config2(), root.Entry, owner2, 10, false, testhelper.FlagsNew)
				if err != nil {
					t.Fatal(err)
				}

				err = root.FinishInsertionPhase(ctx)
				if err != nil {
					t.Fatal(err)
				}

				return root.Entry
			},
			args: args{
				relativePath: &sdcpb.Path{
					Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/27"})},
				},
				owner: owner1,
			},
			wantErr:       false,
			skipLeafCheck: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := tt.sharedEntryAttributes(t)
			err := ops.DeleteBranch(ctx, s, tt.args.relativePath, tt.args.owner)
			if (err != nil) != tt.wantErr {
				t.Errorf("sharedEntryAttributes.DeleteSubtree() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr {
				return
			}
			if tt.skipLeafCheck {
				return
			}
			e, err := ops.NavigateSdcpbPath(ctx, s, tt.args.relativePath)
			if err != nil {
				t.Error(err)
				return
			}
			result := ops.LeafsOfOwner(e, tt.args.owner)
			if len(result) > 0 {
				t.Errorf("expected all elements under %s to be deleted for owner %s but got %d elements", tt.args.relativePath.ToXPath(false), tt.args.owner, len(result))
				return
			}
		})
	}
}

func Test_sharedEntryAttributes_GetListChilds(t *testing.T) {
	owner1 := "owner1"
	ctx := context.TODO()
	device := func(t *testing.T) *RootEntry {
		d := &sdcio_schema.Device{
			Doublekey: map[sdcio_schema.SdcioModel_Doublekey_Key]*sdcio_schema.SdcioModel_Doublekey{
				{
					Key1: "k11.1",
					Key2: "k21.2",
				}: {
					Key1:    ygot.String("k11.1"),
					Key2:    ygot.String("k21.2"),
					Mandato: ygot.String("TheMandatoryValueOther"),
					Cont: &sdcio_schema.SdcioModel_Doublekey_Cont{
						Value1: ygot.String("containerval1.1"),
						Value2: ygot.String("containerval1.2"),
					},
				},
				{
					Key1: "k12.1",
					Key2: "k22.2",
				}: {
					Key1:    ygot.String("k12.1"),
					Key2:    ygot.String("k22.2"),
					Mandato: ygot.String("TheMandatoryValue2"),
					Cont: &sdcio_schema.SdcioModel_Doublekey_Cont{
						Value1: ygot.String("containerval2.1"),
						Value2: ygot.String("containerval2.2"),
					},
				},
			},
		}

		mockCtrl := gomock.NewController(t)
		defer mockCtrl.Finish()

		scb, err := testhelper.GetSchemaClientBound(t, mockCtrl)
		if err != nil {
			t.Fatal(err)
		}

		tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
		root, err := NewTreeRoot(ctx, tc)
		if err != nil {
			t.Fatal(err)
		}

		_, err = testhelper.LoadYgotStructIntoTreeRoot(ctx, d, root.Entry, owner1, 5, false, testhelper.FlagsNew)
		if err != nil {
			t.Fatal(err)
		}
		return root
	}

	tests := []struct {
		name      string
		path      *sdcpb.Path
		wantKeys  []string
		wantNames []string
		wantErr   bool
	}{
		{
			name:      "Double Key - pass",
			wantNames: []string{"k22.2", "k21.2"},
			wantKeys:  []string{"key1", "key2", "cont", "mandato"},
			path:      &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("doublekey", nil)}, IsRootBased: true},
		},
		{
			name:    "nil schema",
			path:    &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1"})}, IsRootBased: true},
			wantErr: true,
		},
		{
			name:    "non container",
			path:    &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}), sdcpb.NewPathElem("mandato", nil)}, IsRootBased: true},
			wantErr: true,
		},
		{
			name:    "container not a list",
			path:    &sdcpb.Path{Elem: []*sdcpb.PathElem{}, IsRootBased: true},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			controller := gomock.NewController(t)
			defer controller.Finish()

			ctx := context.Background()

			e, err := ops.NavigateSdcpbPath(ctx, device(t).Entry, tt.path)
			if err != nil {
				t.Error(err)
				return
			}
			got, err := ops.GetListChilds(e)
			if (err != nil) != tt.wantErr {
				t.Errorf("sharedEntryAttributes.GetListChilds() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr {
				return
			}

			elemNames := []string{}
			elemChilds := map[string][]string{}
			for _, elem := range got {
				elemNames = append(elemNames, elem.PathName())
				elemChilds[elem.PathName()] = []string{}
				for k := range elem.GetChilds(types.DescendMethodAll) {
					elemChilds[elem.PathName()] = append(elemChilds[elem.PathName()], k)
				}
			}
			slices.Sort(elemNames)
			slices.Sort(tt.wantNames)

			if diff := cmp.Diff(tt.wantNames, elemNames); diff != "" {
				t.Errorf("mismatch (-want +got)\n%s", diff)
				return
			}

			slices.Sort(tt.wantKeys)
			for k, v := range elemChilds {
				slices.Sort(v)
				if diff := cmp.Diff(tt.wantKeys, v); diff != "" {
					t.Errorf("key %s mismatch (-want +got)\n%s", k, diff)
					return
				}
			}

		})
	}
}

func Test_sharedEntryAttributes_GetDeviations(t *testing.T) {
	owner1 := "owner1"
	ctx := context.TODO()

	tests := []struct {
		name string
		s    func(t *testing.T) *RootEntry
		want []*types.DeviationEntry
	}{
		{
			name: "one",
			s: func(t *testing.T) *RootEntry {

				mockCtrl := gomock.NewController(t)
				defer mockCtrl.Finish()

				scb, err := testhelper.GetSchemaClientBound(t, mockCtrl)
				if err != nil {
					t.Fatal(err)
				}

				tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
				root, err := NewTreeRoot(ctx, tc)
				if err != nil {
					t.Fatal(err)
				}

				conf1 := testhelper.Config1()
				_, err = testhelper.LoadYgotStructIntoTreeRoot(ctx, conf1, root.Entry, owner1, 5, false, testhelper.FlagsNew)
				if err != nil {
					t.Fatal(err)
				}

				running := testhelper.Config1()

				running.Interface["ethernet-1/1"].Description = ygot.String("Changed Description")
				running.Interface["ethernet-1/3"] = &sdcio_schema.SdcioModel_Interface{
					Name:        ygot.String("ethernet-1/3"),
					Description: ygot.String("ethernet-1/3 description"),
				}

				running.Patterntest = ygot.String("hallo 0")

				_, err = testhelper.LoadYgotStructIntoTreeRoot(ctx, running, root.Entry, consts.RunningIntentName, consts.RunningValuesPrio, false, testhelper.FlagsExisting)
				if err != nil {
					t.Fatal(err)
				}

				err = root.FinishInsertionPhase(ctx)
				if err != nil {
					t.Fatal(err)
				}

				return root
			},
			want: []*types.DeviationEntry{
				// one
				types.NewDeviationEntry(
					owner1,
					types.DeviationReasonNotApplied,
					&sdcpb.Path{
						Elem: []*sdcpb.PathElem{
							{Name: "interface", Key: map[string]string{"name": "ethernet-1/1"}},
							{Name: "description"}},
						IsRootBased: true,
					},
				).SetCurrentValue(testhelper.GetStringTvProto("Changed Description")).SetExpectedValue(testhelper.GetStringTvProto("Foo")),
				// two
				types.NewDeviationEntry(
					owner1,
					types.DeviationReasonNotApplied,
					&sdcpb.Path{
						Elem: []*sdcpb.PathElem{
							{Name: "patterntest"},
						},
						IsRootBased: true,
					},
				).SetCurrentValue(testhelper.GetStringTvProto("hallo 0")).SetExpectedValue(testhelper.GetStringTvProto("hallo 00")),
				// three
				types.NewDeviationEntry(
					consts.RunningIntentName,
					types.DeviationReasonUnhandled,
					&sdcpb.Path{
						Elem: []*sdcpb.PathElem{
							{Name: "interface", Key: map[string]string{"name": "ethernet-1/3"}},
							{Name: "description"},
						},
						IsRootBased: true,
					},
				).SetCurrentValue(testhelper.GetStringTvProto("ethernet-1/3 description")).SetExpectedValue(nil),
				// four
				types.NewDeviationEntry(
					consts.RunningIntentName,
					types.DeviationReasonUnhandled,
					&sdcpb.Path{
						Elem: []*sdcpb.PathElem{
							{Name: "interface", Key: map[string]string{"name": "ethernet-1/3"}},
							{Name: "name"},
						},
						IsRootBased: true,
					},
				).SetCurrentValue(testhelper.GetStringTvProto("ethernet-1/3")).SetExpectedValue(nil),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := tt.s(t)
			ch := make(chan *types.DeviationEntry, 100)

			sharedPool := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			err := ops.GetDeviations(ctx, root.Entry, &ops.GetDeviationParams{Ch: ch}, sharedPool)
			if err != nil {
				t.Error(err)
				return
			}
			close(ch)

			result := []string{}
			for entry := range ch {
				result = append(result, entry.String())
			}

			expected := []string{}
			for _, entry := range tt.want {
				expected = append(expected, entry.String())
			}
			// sort slices
			slices.Sort(result)
			slices.Sort(expected)

			// combine into single string
			expectedString := strings.Join(expected, "\n")
			resultString := strings.Join(result, "\n")

			// diff the expected and result Strings
			if diff := cmp.Diff(expectedString, resultString); diff != "" {
				t.Errorf("mismatch (-want +got)\n%s", diff)
				return
			}

		})
	}
}

func Test_sharedEntryAttributes_MustCount(t *testing.T) {
	tests := []struct {
		name           string
		ygotDevice     func() ygot.GoStruct
		expectedErrors int
	}{
		{
			name: "Pass - Count == 2",
			ygotDevice: func() ygot.GoStruct {
				d := &sdcio_schema.Device{
					Count: &sdcio_schema.SdcioModel_Count{
						Server: map[string]*sdcio_schema.SdcioModel_Count_Server{
							"one": {
								KeyAttr: ygot.String("one"),
								Attr:    ygot.String("foo"),
							},
							"two": {
								KeyAttr: ygot.String("two"),
								Attr:    ygot.String("bar"),
							},
						},
					},
				}
				return d
			},
			expectedErrors: 0,
		},
		{
			name: "Fail - Count != 2",
			ygotDevice: func() ygot.GoStruct {
				d := &sdcio_schema.Device{
					Count: &sdcio_schema.SdcioModel_Count{
						Server: map[string]*sdcio_schema.SdcioModel_Count_Server{
							"one": {
								KeyAttr: ygot.String("one"),
								Attr:    ygot.String("foo"),
							},
						},
					},
				}
				return d
			},
			expectedErrors: 2,
		},
	}
	for _, tt := range tests {

		owner1 := "owner1"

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

			jconfStr, err := ygot.EmitJSON(tt.ygotDevice(), &ygot.EmitJSONConfig{
				Format:         ygot.RFC7951,
				SkipValidation: true,
			})
			if err != nil {
				t.Fatal(err)
			}

			var jsonConfAny any
			err = json.Unmarshal([]byte(jconfStr), &jsonConfAny)
			if err != nil {
				t.Fatal(err)
			}

			newFlag := types.NewUpdateInsertFlags()

			vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			_, err = root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(jsonConfAny, owner1, 500, false), newFlag, vpf)
			if err != nil {
				t.Fatal(err)
			}

			err = root.FinishInsertionPhase(ctx)
			if err != nil {
				t.Fatal(err)
			}

			fmt.Println(root.String())

			valConfig := validationConfig.DeepCopy()
			valConfig.DisabledValidators.DisableAll()
			valConfig.DisabledValidators.MustStatement = false

			sharedPool := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))

			result, _ := validation.Validate(ctx, root.Entry, valConfig, sharedPool)

			t.Log(strings.Join(result.ErrorsStr(), "\n"))

			if len(result.ErrorsStr()) != tt.expectedErrors {
				t.Fatalf("expected %d, got %d errors on Must-Count check", tt.expectedErrors, len(result.ErrorsStr()))
			}
		})
	}
}

func Test_sharedEntryAttributes_MustCountDoubleKey(t *testing.T) {
	tests := []struct {
		name           string
		ygotDevice     func() ygot.GoStruct
		expectedErrors int
	}{
		{
			name: "Pass - Count == 2",
			ygotDevice: func() ygot.GoStruct {
				d := &sdcio_schema.Device{
					CountDoublekey: &sdcio_schema.SdcioModel_CountDoublekey{
						Server: map[sdcio_schema.SdcioModel_CountDoublekey_Server_Key]*sdcio_schema.SdcioModel_CountDoublekey_Server{
							{
								KeyAttr1: "one", KeyAttr2: "two",
							}: {
								KeyAttr1: ygot.String("one"),
								KeyAttr2: ygot.String("two"),
								Attr:     ygot.String("foo"),
							},
							{
								KeyAttr1: "two", KeyAttr2: "three",
							}: {
								KeyAttr1: ygot.String("two"),
								KeyAttr2: ygot.String("three"),
								Attr:     ygot.String("bar"),
							},
						},
					},
				}
				return d
			},
			expectedErrors: 0,
		},
		{
			name: "Fail - Count != 2",
			ygotDevice: func() ygot.GoStruct {
				d := &sdcio_schema.Device{
					CountDoublekey: &sdcio_schema.SdcioModel_CountDoublekey{
						Server: map[sdcio_schema.SdcioModel_CountDoublekey_Server_Key]*sdcio_schema.SdcioModel_CountDoublekey_Server{
							{
								KeyAttr1: "one", KeyAttr2: "two",
							}: {
								KeyAttr1: ygot.String("one"),
								KeyAttr2: ygot.String("two"),
								Attr:     ygot.String("foo"),
							},
						},
					},
				}
				return d
			},
			expectedErrors: 2,
		},
	}
	for _, tt := range tests {

		owner1 := "owner1"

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

			jconfStr, err := ygot.EmitJSON(tt.ygotDevice(), &ygot.EmitJSONConfig{
				Format:         ygot.RFC7951,
				SkipValidation: true,
			})
			if err != nil {
				t.Fatal(err)
			}

			var jsonConfAny any
			err = json.Unmarshal([]byte(jconfStr), &jsonConfAny)
			if err != nil {
				t.Fatal(err)
			}

			newFlag := types.NewUpdateInsertFlags()

			vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			_, err = root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(jsonConfAny, owner1, 500, false), newFlag, vpf)
			if err != nil {
				t.Fatal(err)
			}

			err = root.FinishInsertionPhase(ctx)
			if err != nil {
				t.Fatal(err)
			}

			fmt.Println(root.String())

			valConfig := validationConfig.DeepCopy()
			valConfig.DisabledValidators.DisableAll()
			valConfig.DisabledValidators.MustStatement = false
			sharedPool := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))

			result, _ := validation.Validate(ctx, root.Entry, valConfig, sharedPool)

			t.Log(strings.Join(result.ErrorsStr(), "\n"))

			if len(result.ErrorsStr()) != tt.expectedErrors {
				t.Fatalf("expected %d, got %d errors on Must-Count DoubleKey check", tt.expectedErrors, len(result.ErrorsStr()))
			}
		})
	}
}

// Test_sharedEntryAttributes_MustSiblingFields covers a must-statement declared directly on a
// list, referencing sibling leaf fields of the same instance (as opposed to a count()-style
// must referencing the list as a whole). Such a must-statement must only be evaluated once per
// list instance, never against the list's key-level node itself (which has no sibling leaves as
// children, since its children are the keyed instances).
func Test_sharedEntryAttributes_MustSiblingFields(t *testing.T) {
	tests := []struct {
		name           string
		ygotDevice     func() ygot.GoStruct
		expectedErrors int
	}{
		{
			name: "Pass - val1 + val2 <= 128",
			ygotDevice: func() ygot.GoStruct {
				d := &sdcio_schema.Device{
					MustSibling: &sdcio_schema.SdcioModel_MustSibling{
						Server: map[string]*sdcio_schema.SdcioModel_MustSibling_Server{
							"one": {
								KeyAttr: ygot.String("one"),
								Val1:    ygot.Uint8(32),
								Val2:    ygot.Uint8(16),
							},
						},
					},
				}
				return d
			},
			expectedErrors: 0,
		},
		{
			name: "Fail - val1 + val2 > 128",
			ygotDevice: func() ygot.GoStruct {
				d := &sdcio_schema.Device{
					MustSibling: &sdcio_schema.SdcioModel_MustSibling{
						Server: map[string]*sdcio_schema.SdcioModel_MustSibling_Server{
							"one": {
								KeyAttr: ygot.String("one"),
								Val1:    ygot.Uint8(200),
								Val2:    ygot.Uint8(100),
							},
						},
					},
				}
				return d
			},
			expectedErrors: 1,
		},
	}
	for _, tt := range tests {

		owner1 := "owner1"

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

			jconfStr, err := ygot.EmitJSON(tt.ygotDevice(), &ygot.EmitJSONConfig{
				Format:         ygot.RFC7951,
				SkipValidation: true,
			})
			if err != nil {
				t.Fatal(err)
			}

			var jsonConfAny any
			err = json.Unmarshal([]byte(jconfStr), &jsonConfAny)
			if err != nil {
				t.Fatal(err)
			}

			newFlag := types.NewUpdateInsertFlags()

			vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			_, err = root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(jsonConfAny, owner1, 500, false), newFlag, vpf)
			if err != nil {
				t.Fatal(err)
			}

			err = root.FinishInsertionPhase(ctx)
			if err != nil {
				t.Fatal(err)
			}

			fmt.Println(root.String())

			valConfig := validationConfig.DeepCopy()
			valConfig.DisabledValidators.DisableAll()
			valConfig.DisabledValidators.MustStatement = false
			sharedPool := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))

			result, _ := validation.Validate(ctx, root.Entry, valConfig, sharedPool)

			t.Log(strings.Join(result.ErrorsStr(), "\n"))

			if len(result.ErrorsStr()) != tt.expectedErrors {
				t.Fatalf("expected %d, got %d errors on Must-Sibling-Fields check", tt.expectedErrors, len(result.ErrorsStr()))
			}
		})
	}
}

func Test_sharedEntryAttributes_getOrCreateChilds(t *testing.T) {
	ctx := context.TODO()

	tests := []struct {
		name        string
		path        *sdcpb.Path
		wantErr     bool
		errContains string
	}{
		{
			name: "one",
			path: &sdcpb.Path{
				Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("description", nil),
				},
				IsRootBased: true,
			},
		},
		{
			name: "doublekey",
			path: &sdcpb.Path{
				Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{
						"key1": "k11.1",
						"key2": "k21.2",
					}),
					sdcpb.NewPathElem("mandato", nil),
				},
				IsRootBased: true,
			},
		},
		{
			name: "non existing attribute",
			path: &sdcpb.Path{
				Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("network-instance", map[string]string{
						"name": "ni1",
					}),
					sdcpb.NewPathElem("protocol", nil),
					sdcpb.NewPathElem("osgp", nil),
				},
				IsRootBased: true,
			},
			wantErr:     true,
			errContains: "schema entry \"network-instance/protocol/osgp\" not found",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {

			mockCtrl := gomock.NewController(t)
			defer mockCtrl.Finish()

			scb, err := testhelper.GetSchemaClientBound(t, mockCtrl)
			if err != nil {
				t.Fatal(err)
			}

			tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
			root, err := NewTreeRoot(ctx, tc)
			if err != nil {
				t.Fatal(err)
			}

			x, err := ops.GetOrCreateChilds(ctx, root.Entry, tt.path)
			if (err != nil) != tt.wantErr {
				t.Errorf("sharedEntryAttributes.getOrCreateChilds() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr {
				if !strings.Contains(err.Error(), tt.errContains) {
					t.Errorf("expected error: %s, got error %s", tt.errContains, err.Error())
				}
				return
			}

			if x.SdcpbPath().ToXPath(false) != tt.path.ToXPath(false) {
				t.Errorf("%s != %s", x.SdcpbPath().ToXPath(false), tt.path.ToXPath(false))
			}
		})
	}
}

func Test_sharedEntryAttributes_validateMandatory(t *testing.T) {
	ctx := context.TODO()
	owner1 := "owner1"

	tests := []struct {
		name string
		r    func(t *testing.T) *RootEntry
		want []*types.ValidationResultEntry
	}{
		{
			name: "no containers with mandatories",
			r: func(t *testing.T) *RootEntry {

				mockCtrl := gomock.NewController(t)
				defer mockCtrl.Finish()

				scb, err := testhelper.GetSchemaClientBound(t, mockCtrl)
				if err != nil {
					t.Fatal(err)
				}

				tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
				root, err := NewTreeRoot(ctx, tc)
				if err != nil {
					t.Fatal(err)
				}

				conf1 := testhelper.Config1()
				_, err = testhelper.LoadYgotStructIntoTreeRoot(ctx, conf1, root.Entry, owner1, 5, false, testhelper.FlagsNew)
				if err != nil {
					t.Fatal(err)
				}

				err = root.FinishInsertionPhase(ctx)
				if err != nil {
					t.Fatal(err)
				}

				return root
			},
			want: []*types.ValidationResultEntry{},
		},
		{
			name: "mandatories missing",
			r: func(t *testing.T) *RootEntry {
				mockCtrl := gomock.NewController(t)
				defer mockCtrl.Finish()

				scb, err := testhelper.GetSchemaClientBound(t, mockCtrl)
				if err != nil {
					t.Fatal(err)
				}

				tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
				root, err := NewTreeRoot(ctx, tc)
				if err != nil {
					t.Fatal(err)
				}

				conf1 := &sdcio_schema.Device{
					Doublekey: map[sdcio_schema.SdcioModel_Doublekey_Key]*sdcio_schema.SdcioModel_Doublekey{
						{
							Key1: "k11.1",
							Key2: "k21.2",
						}: {
							Key1: ygot.String("k11.1"),
							Key2: ygot.String("k21.2"),
							Cont: &sdcio_schema.SdcioModel_Doublekey_Cont{
								Value1: ygot.String("containerval1.1"),
								Value2: ygot.String("containerval1.2"),
							},
						},
					},
					NetworkInstance: map[string]*sdcio_schema.SdcioModel_NetworkInstance{
						"ni1": {
							Name:        ygot.String("ni1"),
							Description: ygot.String("ni1 Description"),
							Protocol: &sdcio_schema.SdcioModel_NetworkInstance_Protocol{
								Bgp: &sdcio_schema.SdcioModel_NetworkInstance_Protocol_Bgp{
									AdminState: sdcio_schema.SdcioModelNi_AdminState_enable,
								},
							},
						},
					},
				}
				_, err = testhelper.LoadYgotStructIntoTreeRoot(ctx, conf1, root.Entry, owner1, 5, false, testhelper.FlagsNew)
				if err != nil {
					t.Fatal(err)
				}

				err = root.FinishInsertionPhase(ctx)
				if err != nil {
					t.Fatal(err)
				}

				return root
			},
			want: []*types.ValidationResultEntry{
				types.NewValidationResultEntry(owner1, fmt.Errorf("error mandatory child [mandato] does not exist, path: /doublekey[key1=k11.1][key2=k21.2]"), types.ValidationResultEntryTypeError),
				types.NewValidationResultEntry(owner1, fmt.Errorf("error mandatory child [autonomous-system] does not exist, path: /network-instance[name=ni1]/protocol/bgp"), types.ValidationResultEntryTypeError),
				types.NewValidationResultEntry(owner1, fmt.Errorf("error mandatory child [router-id] does not exist, path: /network-instance[name=ni1]/protocol/bgp"), types.ValidationResultEntryTypeError),
			},
		},
		{
			name: "mandatory key present",
			r: func(t *testing.T) *RootEntry {
				mockCtrl := gomock.NewController(t)
				defer mockCtrl.Finish()

				scb, err := testhelper.GetSchemaClientBound(t, mockCtrl)
				if err != nil {
					t.Fatal(err)
				}

				tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
				root, err := NewTreeRoot(ctx, tc)
				if err != nil {
					t.Fatal(err)
				}

				conf1 := &sdcio_schema.Device{
					Mandatorykey: map[string]*sdcio_schema.SdcioModel_Mandatorykey{
						"mk1": {
							Key1:    ygot.String("k11"),
							Mandato: ygot.String("k2asdf"),
						},
					},
				}
				_, err = testhelper.LoadYgotStructIntoTreeRoot(ctx, conf1, root.Entry, owner1, 5, false, testhelper.FlagsNew)
				if err != nil {
					t.Fatal(err)
				}

				err = root.FinishInsertionPhase(ctx)
				if err != nil {
					t.Fatal(err)
				}

				return root
			},
			want: []*types.ValidationResultEntry{},
		},
		{
			name: "deleted list entry with unmanaged child skips mandatory check",
			r: func(t *testing.T) *RootEntry {
				mockCtrl := gomock.NewController(t)
				defer mockCtrl.Finish()

				scb, err := testhelper.GetSchemaClientBound(t, mockCtrl)
				if err != nil {
					t.Fatal(err)
				}

				p := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
				tc := NewTreeContext(scb, p)
				root, err := NewTreeRoot(ctx, tc)
				if err != nil {
					t.Fatal(err)
				}

				intentCfg := &sdcio_schema.Device{
					Doublekey: map[sdcio_schema.SdcioModel_Doublekey_Key]*sdcio_schema.SdcioModel_Doublekey{
						{Key1: "k11.1", Key2: "k21.2"}: {
							Key1:    ygot.String("k11.1"),
							Key2:    ygot.String("k21.2"),
							Mandato: ygot.String("val1"),
						},
					},
				}
				runningCfg := &sdcio_schema.Device{
					Doublekey: map[sdcio_schema.SdcioModel_Doublekey_Key]*sdcio_schema.SdcioModel_Doublekey{
						{Key1: "k11.1", Key2: "k21.2"}: {
							Key1:    ygot.String("k11.1"),
							Key2:    ygot.String("k21.2"),
							Mandato: ygot.String("val1"),
							Cont: &sdcio_schema.SdcioModel_Doublekey_Cont{
								Value1: ygot.String("unmanaged"),
							},
						},
					},
				}
				if _, err := testhelper.LoadYgotStructIntoTreeRoot(ctx, intentCfg, root.Entry, owner1, 5, false, testhelper.FlagsExisting); err != nil {
					t.Fatal(err)
				}
				if _, err := testhelper.LoadYgotStructIntoTreeRoot(ctx, runningCfg, root.Entry, consts.RunningIntentName, consts.RunningValuesPrio, false, testhelper.FlagsExisting); err != nil {
					t.Fatal(err)
				}
				if err := processors.NewOwnerDeleteMarker(&processors.OwnerDeleteMarkerProcessorParams{Owner: owner1, OnlyIntended: false}).Run(root.Entry, p); err != nil {
					t.Fatal(err)
				}
				if err := root.FinishInsertionPhase(ctx); err != nil {
					t.Fatal(err)
				}

				return root
			},
			want: []*types.ValidationResultEntry{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := tt.r(t)

			validationConfig := config.NewValidationConfig()
			validationConfig.SetDisableConcurrency(true)
			validationConfig.DisabledValidators.DisableAll()
			validationConfig.DisabledValidators.Mandatory = false

			sharedPool := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))

			validationResults, _ := validation.Validate(ctx, root.Entry, validationConfig, sharedPool)

			results := []string{}
			for _, e := range validationResults {
				results = append(results, e.ErrorsString()...)
				results = append(results, e.WarningsString()...)
			}

			expected := types.ValidationResults{}
			for _, e := range tt.want {
				err := expected.AddEntry(e)
				if err != nil {
					t.Error(err)
					return
				}
			}

			expectedStrArr := []string{}
			for _, e := range expected {
				expectedStrArr = append(expectedStrArr, e.ErrorsString()...)
				expectedStrArr = append(expectedStrArr, e.WarningsString()...)
			}

			slices.Sort(results)
			slices.Sort(expectedStrArr)

			if diff := cmp.Diff(expectedStrArr, results); diff != "" {
				t.Errorf("mismatching validation messages (-want +got)\n%s", diff)
				return
			}

		})
	}
}

func Test_sharedEntryAttributes_ReApply(t *testing.T) {
	ctx := context.TODO()
	owner1 := "owner1"
	owner1Prio := int32(50)

	tests := []struct {
		name      string
		r         func(t *testing.T) *sdcio_schema.Device
		numDelete int
	}{
		{
			name: "multiple keys",
			r: func(t *testing.T) *sdcio_schema.Device {
				conf1 := &sdcio_schema.Device{
					Doublekey: map[sdcio_schema.SdcioModel_Doublekey_Key]*sdcio_schema.SdcioModel_Doublekey{
						{
							Key1: "k11.1",
							Key2: "k21.2",
						}: {
							Key1: ygot.String("k11.1"),
							Key2: ygot.String("k21.2"),
							Cont: &sdcio_schema.SdcioModel_Doublekey_Cont{
								Value1: ygot.String("containerval1.1"),
								Value2: ygot.String("containerval1.2"),
							},
							Mandato: ygot.String("foo"),
						},
					},
				}
				return conf1
			},
			numDelete: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockCtrl := gomock.NewController(t)
			defer mockCtrl.Finish()

			scb, err := testhelper.GetSchemaClientBound(t, mockCtrl)
			if err != nil {
				t.Fatal(err)
			}

			tc := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
			root, err := NewTreeRoot(ctx, tc)
			if err != nil {
				t.Fatal(err)
			}
			updSlice := []*types.PathAndUpdate{
				types.NewPathAndUpdate(
					&sdcpb.Path{
						Elem: []*sdcpb.PathElem{
							sdcpb.NewPathElem("doublekey", map[string]string{
								"key1": "k11.1",
								"key2": "k21.2",
							}),
							sdcpb.NewPathElem("mandato", nil),
						}, IsRootBased: true,
					},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValue1"), owner1Prio, owner1, 0),
				),
			}

			err = root.AddUpdatesRecursive(ctx, updSlice, testhelper.FlagsNew)
			if err != nil {
				t.Error(err)
			}

			fmt.Println(root.String())

			treepersist, err := ops.TreeExport(root.Entry, owner1, owner1Prio, false)
			if err != nil {
				t.Error(err)
				return
			}

			persistByte, err := protojson.Marshal(treepersist)
			if err != nil {
				t.Error(err)
				return
			}
			fmt.Println("\nTreeExport:")
			fmt.Println(string(persistByte))

			tcNew := NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
			newRoot, err := NewTreeRoot(ctx, tcNew)
			if err != nil {
				t.Fatal(err)
			}

			vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			_, err = newRoot.ImportConfig(ctx, &sdcpb.Path{}, proto.NewProtoTreeImporter(treepersist), testhelper.FlagsExisting, vpf)
			if err != nil {
				t.Error(err)
				return
			}

			// mark owner delete
			sharedTaskPool := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			ownerDeleteMarker := processors.NewOwnerDeleteMarker(&processors.OwnerDeleteMarkerProcessorParams{Owner: owner1, OnlyIntended: false})

			err = ownerDeleteMarker.Run(root.Entry, sharedTaskPool)
			if err != nil {
				t.Error(err)
				return
			}

			err = newRoot.AddUpdatesRecursive(ctx, updSlice, testhelper.FlagsNew)
			if err != nil {
				t.Error(err)
			}

			err = newRoot.FinishInsertionPhase(ctx)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Println(newRoot.String())

			deleteList, err := newRoot.GetDeletes()
			if err != nil {
				t.Error(err)
			}
			if len(deleteList) != tt.numDelete {
				t.Errorf("%d deletes expected, got %d\n%s", tt.numDelete, len(deleteList), strings.Join(deleteList.SdcpbPaths().ToXPathSlice(), ", "))
			}
		})
	}
}

func Test_sharedEntryAttributes_validateMinMaxElements(t *testing.T) {
	tests := []struct {
		name           string
		ygotDevice     func() ygot.GoStruct
		expectedErrors int
	}{
		{
			name: "Within MinMax",
			ygotDevice: func() ygot.GoStruct {
				d := &sdcio_schema.Device{
					ListMinmax: &sdcio_schema.SdcioModel_ListMinmax{
						Entries: map[string]*sdcio_schema.SdcioModel_ListMinmax_Entries{
							"one": {
								KeyAttr: ygot.String("one"),
								Attr1:   ygot.String("attr1"),
							},
							"two": {
								KeyAttr: ygot.String("two"),
								Attr2:   ygot.String("attr2"),
							},
						},
					},
				}
				return d
			},
			expectedErrors: 0,
		},
		{
			name: "Below Min",
			ygotDevice: func() ygot.GoStruct {
				d := &sdcio_schema.Device{
					ListMinmax: &sdcio_schema.SdcioModel_ListMinmax{
						Entries: map[string]*sdcio_schema.SdcioModel_ListMinmax_Entries{
							"one": {
								KeyAttr: ygot.String("one"),
								Attr1:   ygot.String("attr1"),
							},
						},
					},
				}
				return d
			},
			expectedErrors: 1,
		},
		{
			name: "Above Max",
			ygotDevice: func() ygot.GoStruct {
				d := &sdcio_schema.Device{
					ListMinmax: &sdcio_schema.SdcioModel_ListMinmax{
						Entries: map[string]*sdcio_schema.SdcioModel_ListMinmax_Entries{
							"one": {
								KeyAttr: ygot.String("one"),
								Attr1:   ygot.String("attr1"),
							},
							"two": {
								KeyAttr: ygot.String("two"),
								Attr1:   ygot.String("attr1"),
							},
							"three": {
								KeyAttr: ygot.String("three"),
								Attr1:   ygot.String("attr1"),
							},
							"four": {
								KeyAttr: ygot.String("four"),
								Attr1:   ygot.String("attr1"),
							},
						},
					},
				}
				return d
			},
			expectedErrors: 1,
		},
	}
	for _, tt := range tests {

		owner1 := "owner1"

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

			jconfStr, err := ygot.EmitJSON(tt.ygotDevice(), &ygot.EmitJSONConfig{
				Format:         ygot.RFC7951,
				SkipValidation: true,
			})
			if err != nil {
				t.Fatal(err)
			}

			var jsonConfAny any
			err = json.Unmarshal([]byte(jconfStr), &jsonConfAny)
			if err != nil {
				t.Fatal(err)
			}

			newFlag := types.NewUpdateInsertFlags()

			vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			_, err = root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(jsonConfAny, owner1, 500, false), newFlag, vpf)
			if err != nil {
				t.Fatal(err)
			}

			err = root.FinishInsertionPhase(ctx)
			if err != nil {
				t.Fatal(err)
			}

			fmt.Println(root.String())

			valConfig := validationConfig.DeepCopy()
			valConfig.DisabledValidators.DisableAll()
			valConfig.DisabledValidators.MaxElements = false

			sharedPool := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			result, _ := validation.Validate(ctx, root.Entry, valConfig, sharedPool)

			t.Log(strings.Join(result.ErrorsStr(), "\n"))

			if len(result.ErrorsStr()) != tt.expectedErrors {
				t.Fatalf("expected %d, got %d errors on Min-Max-Elements check", tt.expectedErrors, len(result.ErrorsStr()))
			}
		})
	}
}

func Test_sharedEntryAttributes_validateMinMaxElementsDoubleKey(t *testing.T) {
	tests := []struct {
		name           string
		ygotDevice     func() ygot.GoStruct
		expectedErrors int
	}{
		{
			name: "Within MinMax DoubleKey",
			ygotDevice: func() ygot.GoStruct {
				d := &sdcio_schema.Device{
					ListMinmaxDoubleKey: &sdcio_schema.SdcioModel_ListMinmaxDoubleKey{
						Entries: map[sdcio_schema.SdcioModel_ListMinmaxDoubleKey_Entries_Key]*sdcio_schema.SdcioModel_ListMinmaxDoubleKey_Entries{
							{
								KeyAttr1: "k1.1",
								KeyAttr2: "k1.2",
							}: {
								KeyAttr1: ygot.String("k1.1"),
								KeyAttr2: ygot.String("k1.2"),
								Attr:     ygot.String("foo"),
							},
							{
								KeyAttr1: "k2.1",
								KeyAttr2: "k2.2",
							}: {
								KeyAttr1: ygot.String("k2.1"),
								KeyAttr2: ygot.String("k2.2"),
								Attr:     ygot.String("foo"),
							},
						},
					},
				}
				return d
			},
			expectedErrors: 0,
		},
		{
			name: "Below Min DoubleKey",
			ygotDevice: func() ygot.GoStruct {
				d := &sdcio_schema.Device{
					ListMinmaxDoubleKey: &sdcio_schema.SdcioModel_ListMinmaxDoubleKey{
						Entries: map[sdcio_schema.SdcioModel_ListMinmaxDoubleKey_Entries_Key]*sdcio_schema.SdcioModel_ListMinmaxDoubleKey_Entries{
							{
								KeyAttr1: "k1.1",
								KeyAttr2: "k1.2",
							}: {
								KeyAttr1: ygot.String("k1.1"),
								KeyAttr2: ygot.String("k1.2"),
								Attr:     ygot.String("foo"),
							},
						},
					},
				}
				return d
			},
			expectedErrors: 1,
		},
		{
			name: "Within MinMax DoubleKey",
			ygotDevice: func() ygot.GoStruct {
				d := &sdcio_schema.Device{
					ListMinmaxDoubleKey: &sdcio_schema.SdcioModel_ListMinmaxDoubleKey{
						Entries: map[sdcio_schema.SdcioModel_ListMinmaxDoubleKey_Entries_Key]*sdcio_schema.SdcioModel_ListMinmaxDoubleKey_Entries{
							{
								KeyAttr1: "k1.1",
								KeyAttr2: "k1.2",
							}: {
								KeyAttr1: ygot.String("k1.1"),
								KeyAttr2: ygot.String("k1.2"),
								Attr:     ygot.String("foo"),
							},
							{
								KeyAttr1: "k2.1",
								KeyAttr2: "k2.2",
							}: {
								KeyAttr1: ygot.String("k2.1"),
								KeyAttr2: ygot.String("k2.2"),
								Attr:     ygot.String("bar"),
							},
							{
								KeyAttr1: "k1.1",
								KeyAttr2: "k2.2",
							}: {
								KeyAttr1: ygot.String("k1.1"),
								KeyAttr2: ygot.String("k2.2"),
								Attr:     ygot.String("foobar"),
							},
							{
								KeyAttr1: "k1.3",
								KeyAttr2: "k2.2",
							}: {
								KeyAttr1: ygot.String("k1.3"),
								KeyAttr2: ygot.String("k2.2"),
								Attr:     ygot.String("barfoo"),
							},
						},
					},
				}
				return d
			},
			expectedErrors: 1,
		},
	}
	for _, tt := range tests {

		owner1 := "owner1"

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

			jconfStr, err := ygot.EmitJSON(tt.ygotDevice(), &ygot.EmitJSONConfig{
				Format:         ygot.RFC7951,
				SkipValidation: true,
			})
			if err != nil {
				t.Fatal(err)
			}

			var jsonConfAny any
			err = json.Unmarshal([]byte(jconfStr), &jsonConfAny)
			if err != nil {
				t.Fatal(err)
			}

			newFlag := types.NewUpdateInsertFlags()

			vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			_, err = root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(jsonConfAny, owner1, 500, false), newFlag, vpf)
			if err != nil {
				t.Fatal(err)
			}

			err = root.FinishInsertionPhase(ctx)
			if err != nil {
				t.Fatal(err)
			}

			fmt.Println(root.String())

			valConfig := validationConfig.DeepCopy()
			valConfig.DisabledValidators.DisableAll()
			valConfig.DisabledValidators.MaxElements = false

			sharedPool := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			result, _ := validation.Validate(ctx, root.Entry, valConfig, sharedPool)

			t.Log(strings.Join(result.ErrorsStr(), "\n"))

			if len(result.ErrorsStr()) != tt.expectedErrors {
				t.Fatalf("expected %d, got %d errors on Min-Max-Elements check", tt.expectedErrors, len(result.ErrorsStr()))
			}
		})
	}
}
