package datastore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/openconfig/ygot/ygot"
	"github.com/sdcio/data-server/mocks/mockcacheclient"
	"github.com/sdcio/data-server/mocks/mocktarget"
	"github.com/sdcio/data-server/pkg/config"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/datastore/target"
	dstypes "github.com/sdcio/data-server/pkg/datastore/types"
	"github.com/sdcio/data-server/pkg/pool"
	"github.com/sdcio/data-server/pkg/tree"
	"github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/importer"
	jsonImporter "github.com/sdcio/data-server/pkg/tree/importer/json"
	protoImporter "github.com/sdcio/data-server/pkg/tree/importer/proto"
	"github.com/sdcio/data-server/pkg/tree/ops"
	"github.com/sdcio/data-server/pkg/tree/processors"
	"github.com/sdcio/data-server/pkg/tree/types"
	"github.com/sdcio/data-server/pkg/utils/testhelper"
	sdcio_schema "github.com/sdcio/data-server/tests/sdcioygot"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"github.com/sdcio/sdc-protos/tree_persist"
	"go.uber.org/mock/gomock"
)

// TestApplyToRunning tests the ApplyToRunning method of the Datastore struct.
func TestApplyToRunning(t *testing.T) {
	// Setup
	ctx := context.Background()

	// Define test cases
	tests := []struct {
		name            string
		deletes         []*sdcpb.Path
		importerFunc    func() importer.ImportConfigAdapter
		syncTreeFunc    func() *tree.RootEntry
		resultFunc      func() any
		cacheClientFunc func(ctrl *gomock.Controller) *mockcacheclient.MockCacheClientBound
		sbiFunc         func(ctrl *gomock.Controller) target.Target
		wantErr         bool
	}{
		{
			name:    "delete entire interface (e1-1 existed now e1-2 added)",
			deletes: []*sdcpb.Path{{Elem: []*sdcpb.PathElem{}}},
			syncTreeFunc: func() *tree.RootEntry {

				ctx := context.Background()

				sc, schema, err := testhelper.InitSDCIOSchema()
				if err != nil {
					t.Fatal(err)
				}
				scb := schemaClient.NewSchemaClientBound(schema, sc)
				tc := tree.NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))

				root, err := tree.NewTreeRoot(ctx, tc)
				if err != nil {
					t.Fatalf("failed to create new tree root: %v", err)
				}

				d := &sdcio_schema.Device{
					Interface: map[string]*sdcio_schema.SdcioModel_Interface{
						"ethernet-1/1": {
							Name:        ygot.String("ethernet-1/1"),
							Description: ygot.String("my description"),
						},
					},
				}
				confStr, err := ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
				if err != nil {
					t.Fatalf("failed to marshal test config: %v", err)
				}

				var v any
				if err := json.Unmarshal([]byte(confStr), &v); err != nil {
					t.Fatalf("unmarshal test config: %v", err)
				}

				vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
				_, err = root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(v, consts.RunningIntentName, consts.RunningValuesPrio, false), types.NewUpdateInsertFlags(), vpf)
				if err != nil {
					t.Fatalf("failed to import test config: %v", err)
				}

				return root

			},
			importerFunc: func() importer.ImportConfigAdapter {
				d := &sdcio_schema.Device{
					Interface: map[string]*sdcio_schema.SdcioModel_Interface{
						"ethernet-1/2": {
							Name:        ygot.String("ethernet-1/2"),
							Description: ygot.String("1/2 description"),
						},
					},
				}
				confStr, err := ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
				if err != nil {
					t.Fatalf("failed to marshal test config: %v", err)
				}

				var v any
				if err := json.Unmarshal([]byte(confStr), &v); err != nil {
					t.Fatalf("unmarshal test config: %v", err)
				}

				return jsonImporter.NewJsonTreeImporter(v, consts.RunningIntentName, consts.RunningValuesPrio, false)
			},
			resultFunc: func() any {
				d := &sdcio_schema.Device{
					Interface: map[string]*sdcio_schema.SdcioModel_Interface{
						"ethernet-1/2": {
							Name:        ygot.String("ethernet-1/2"),
							Description: ygot.String("1/2 description"),
						},
					},
				}
				confStr, err := ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
				if err != nil {
					t.Fatalf("failed to marshal test config: %v", err)
				}

				var v any
				if err := json.Unmarshal([]byte(confStr), &v); err != nil {
					t.Fatalf("unmarshal test config: %v", err)
				}
				return v
			},
			wantErr: false,
			cacheClientFunc: func(ctrl *gomock.Controller) *mockcacheclient.MockCacheClientBound {
				ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
				ccb.EXPECT().RunningModify(gomock.Any(), gomock.Any()).Return(nil).Times(1)
				ccb.EXPECT().
					IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					DoAndReturn(func(ctx context.Context, excludeIntentNames []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
						close(intentChan)
						close(errChan)
					}).AnyTimes()
				return ccb
			},
			sbiFunc: func(ctrl *gomock.Controller) target.Target {
				sbi := mocktarget.NewMockTarget(ctrl)
				return sbi
			},
		},
		{
			name:    "delete description of existing interface",
			deletes: []*sdcpb.Path{{Elem: []*sdcpb.PathElem{}}},
			syncTreeFunc: func() *tree.RootEntry {

				ctx := context.Background()

				sc, schema, err := testhelper.InitSDCIOSchema()
				if err != nil {
					t.Fatal(err)
				}
				scb := schemaClient.NewSchemaClientBound(schema, sc)
				tc := tree.NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))

				root, err := tree.NewTreeRoot(ctx, tc)
				if err != nil {
					t.Fatalf("failed to create new tree root: %v", err)
				}

				d := &sdcio_schema.Device{
					Interface: map[string]*sdcio_schema.SdcioModel_Interface{
						"ethernet-1/1": {
							Name:        ygot.String("ethernet-1/1"),
							Description: ygot.String("my description"),
						},
					},
				}
				confStr, err := ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
				if err != nil {
					t.Fatalf("failed to marshal test config: %v", err)
				}

				var v any
				if err := json.Unmarshal([]byte(confStr), &v); err != nil {
					t.Fatalf("unmarshal test config: %v", err)
				}

				vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
				_, err = root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(v, consts.RunningIntentName, consts.RunningValuesPrio, false), types.NewUpdateInsertFlags(), vpf)
				if err != nil {
					t.Fatalf("failed to import test config: %v", err)
				}

				return root

			},
			importerFunc: func() importer.ImportConfigAdapter {
				d := &sdcio_schema.Device{
					Interface: map[string]*sdcio_schema.SdcioModel_Interface{
						"ethernet-1/1": {
							Name: ygot.String("ethernet-1/1"),
						},
					},
				}
				confStr, err := ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
				if err != nil {
					t.Fatalf("failed to marshal test config: %v", err)
				}

				var v any
				if err := json.Unmarshal([]byte(confStr), &v); err != nil {
					t.Fatalf("unmarshal test config: %v", err)
				}

				return jsonImporter.NewJsonTreeImporter(v, consts.RunningIntentName, consts.RunningValuesPrio, false)
			},
			resultFunc: func() any {
				d := &sdcio_schema.Device{
					Interface: map[string]*sdcio_schema.SdcioModel_Interface{
						"ethernet-1/1": {
							Name: ygot.String("ethernet-1/1"),
						},
					},
				}
				confStr, err := ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
				if err != nil {
					t.Fatalf("failed to marshal test config: %v", err)
				}

				var v any
				if err := json.Unmarshal([]byte(confStr), &v); err != nil {
					t.Fatalf("unmarshal test config: %v", err)
				}
				return v
			},
			wantErr: false,
			cacheClientFunc: func(ctrl *gomock.Controller) *mockcacheclient.MockCacheClientBound {
				ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
				ccb.EXPECT().RunningModify(gomock.Any(), gomock.Any()).Return(nil).Times(1)
				ccb.EXPECT().
					IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					DoAndReturn(func(ctx context.Context, excludeIntentNames []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
						close(intentChan)
						close(errChan)
					}).AnyTimes()
				return ccb
			},
			sbiFunc: func(ctrl *gomock.Controller) target.Target {
				sbi := mocktarget.NewMockTarget(ctrl)
				return sbi
			},
		},
		{
			name:    "change description of existing interface",
			deletes: []*sdcpb.Path{{Elem: []*sdcpb.PathElem{}}},
			syncTreeFunc: func() *tree.RootEntry {

				ctx := context.Background()

				sc, schema, err := testhelper.InitSDCIOSchema()
				if err != nil {
					t.Fatal(err)
				}
				scb := schemaClient.NewSchemaClientBound(schema, sc)
				tc := tree.NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))

				root, err := tree.NewTreeRoot(ctx, tc)
				if err != nil {
					t.Fatalf("failed to create new tree root: %v", err)
				}

				d := &sdcio_schema.Device{
					Interface: map[string]*sdcio_schema.SdcioModel_Interface{
						"ethernet-1/1": {
							Name:        ygot.String("ethernet-1/1"),
							Description: ygot.String("my description"),
						},
					},
				}
				confStr, err := ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
				if err != nil {
					t.Fatalf("failed to marshal test config: %v", err)
				}

				var v any
				if err := json.Unmarshal([]byte(confStr), &v); err != nil {
					t.Fatalf("unmarshal test config: %v", err)
				}

				vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
				_, err = root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(v, consts.RunningIntentName, consts.RunningValuesPrio, false), types.NewUpdateInsertFlags(), vpf)
				if err != nil {
					t.Fatalf("failed to import test config: %v", err)
				}

				return root

			},
			importerFunc: func() importer.ImportConfigAdapter {
				d := &sdcio_schema.Device{
					Interface: map[string]*sdcio_schema.SdcioModel_Interface{
						"ethernet-1/1": {
							Name:        ygot.String("ethernet-1/1"),
							Description: ygot.String("my other description"),
						},
					},
				}
				confStr, err := ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
				if err != nil {
					t.Fatalf("failed to marshal test config: %v", err)
				}

				var v any
				if err := json.Unmarshal([]byte(confStr), &v); err != nil {
					t.Fatalf("unmarshal test config: %v", err)
				}

				return jsonImporter.NewJsonTreeImporter(v, consts.RunningIntentName, consts.RunningValuesPrio, false)
			},
			resultFunc: func() any {
				d := &sdcio_schema.Device{
					Interface: map[string]*sdcio_schema.SdcioModel_Interface{
						"ethernet-1/1": {
							Name:        ygot.String("ethernet-1/1"),
							Description: ygot.String("my other description"),
						},
					},
				}
				confStr, err := ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
				if err != nil {
					t.Fatalf("failed to marshal test config: %v", err)
				}

				var v any
				if err := json.Unmarshal([]byte(confStr), &v); err != nil {
					t.Fatalf("unmarshal test config: %v", err)
				}
				return v
			},
			wantErr: false,
			cacheClientFunc: func(ctrl *gomock.Controller) *mockcacheclient.MockCacheClientBound {
				ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
				ccb.EXPECT().RunningModify(gomock.Any(), gomock.Any()).Return(nil).Times(1)
				ccb.EXPECT().
					IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					DoAndReturn(func(ctx context.Context, excludeIntentNames []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
						close(intentChan)
						close(errChan)
					}).AnyTimes()
				return ccb
			},
			sbiFunc: func(ctrl *gomock.Controller) target.Target {
				sbi := mocktarget.NewMockTarget(ctrl)
				return sbi
			},
		},
	}

	// Run tests
	for _, tt := range tests {

		fmt.Println("----" + tt.name)

		t.Run(tt.name, func(t *testing.T) {
			syncTree := tt.syncTreeFunc()

			ctrl := gomock.NewController(t)

			datastore := &Datastore{
				syncTreeMutex: &sync.RWMutex{},
				syncTree:      syncTree,
				taskPool:      pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)),
				cacheClient:   tt.cacheClientFunc(ctrl),
				sbi:           tt.sbiFunc(ctrl),
			}

			err := datastore.ApplyToRunning(ctx, tt.deletes, tt.importerFunc())
			if (err != nil) != tt.wantErr {
				t.Errorf("ApplyToRunning() error = %v, wantErr %v", err, tt.wantErr)
			}

			ctx := context.Background()

			sc, schema, err := testhelper.InitSDCIOSchema()
			if err != nil {
				t.Fatal(err)
			}
			scb := schemaClient.NewSchemaClientBound(schema, sc)
			tc := tree.NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))

			resultRoot, err := tree.NewTreeRoot(ctx, tc)
			if err != nil {
				t.Fatalf("failed to create new tree root: %v", err)
			}

			d := tt.resultFunc()

			vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			_, err = resultRoot.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(d, consts.RunningIntentName, consts.RunningValuesPrio, false), types.NewUpdateInsertFlags(), vpf)
			if err != nil {
				t.Fatalf("failed to import test config: %v", err)
			}

			err = resultRoot.FinishInsertionPhase(ctx)
			if err != nil {
				t.Fatalf("failed to finish insertion phase: %v", err)
			}

			fmt.Println(datastore.syncTree.String())

			resetFlagsProcessorParams := &processors.ResetFlagsProcessorParams{NewFlag: true, UpdateFlag: true}
			rpf := processors.NewResetFlagsProcessor(resetFlagsProcessorParams)
			err = rpf.Run(datastore.syncTree.Entry, datastore.taskPool)
			if err != nil {
				t.Fatalf("failed to reset flags: %v", err)
			}

			fmt.Println("Adjusted flags count:", rpf.GetAdjustedFlagsCount())

			if diff := cmp.Diff(resultRoot.String(), datastore.syncTree.String()); diff != "" {
				t.Errorf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// performRevertFixture holds a Datastore wired so performRevert would
// Southbound-apply (empty running, desired intent present) unless skipped.
type performRevertFixture struct {
	ds         *Datastore
	revertTree *tree.RootEntry
	sbi        *mocktarget.MockTarget
	dmutex     *sync.Mutex
}

// buildFixtureIntent renders a ygot device fixture into a tree_persist.Intent
// via the real import/export path, so tests exercise the same code a real
// intent would go through rather than hand-built proto literals.
func buildFixtureIntent(t *testing.T, scb schemaClient.SchemaClientBound, name string, priority int32, device *sdcio_schema.Device) *tree_persist.Intent {
	t.Helper()
	ctx := context.Background()

	deviceJSON, err := ygot.EmitJSON(device, &ygot.EmitJSONConfig{
		Format:         ygot.RFC7951,
		SkipValidation: false,
	})
	if err != nil {
		t.Fatalf("marshal fixture device: %v", err)
	}
	var contentAny any
	if err := json.Unmarshal([]byte(deviceJSON), &contentAny); err != nil {
		t.Fatalf("unmarshal fixture content: %v", err)
	}

	vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
	tc := tree.NewTreeContext(scb, vpf)
	root, err := tree.NewTreeRoot(ctx, tc)
	if err != nil {
		t.Fatalf("failed to create fixture tree root: %v", err)
	}
	_, err = root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(contentAny, name, priority, false), types.NewUpdateInsertFlags(), vpf)
	if err != nil {
		t.Fatalf("failed to import fixture content: %v", err)
	}
	if err := root.FinishInsertionPhase(ctx); err != nil {
		t.Fatalf("failed to finish fixture insertion phase: %v", err)
	}
	intent, err := ops.TreeExport(root.Entry, name, priority, false)
	if err != nil {
		t.Fatalf("failed to export fixture intent: %v", err)
	}
	return intent
}

func newPerformRevertFixture(t *testing.T, ctrl *gomock.Controller) *performRevertFixture {
	t.Helper()
	ctx := context.Background()

	sc, schema, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatal(err)
	}
	scb := schemaClient.NewRegistry(sc).GetOrCreate(schema)
	t.Cleanup(scb.Close)

	fixtureDevice := &sdcio_schema.Device{
		Interface: map[string]*sdcio_schema.SdcioModel_Interface{
			"ethernet-1/1": {
				Name:        ygot.String("ethernet-1/1"),
				Description: ygot.String("desired-by-intent"),
			},
		},
	}
	fixtureIntent := buildFixtureIntent(t, scb, "intent1", 10, fixtureDevice)

	ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
	ccb.EXPECT().
		IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
			intentChan <- protoImporter.NewProtoTreeImporter(fixtureIntent)
			close(intentChan)
			close(errChan)
		}).AnyTimes()
	ccb.EXPECT().RunningModify(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	sbi := mocktarget.NewMockTarget(ctrl)
	dmutex := &sync.Mutex{}
	vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
	tc := tree.NewTreeContext(scb, vpf)
	runningRoot, err := tree.NewTreeRoot(ctx, tc)
	if err != nil {
		t.Fatal(err)
	}
	if err := runningRoot.FinishInsertionPhase(ctx); err != nil {
		t.Fatal(err)
	}
	revertTree, err := runningRoot.DeepCopy(ctx)
	if err != nil {
		t.Fatal(err)
	}

	return &performRevertFixture{
		sbi:        sbi,
		dmutex:     dmutex,
		revertTree: revertTree,
		ds: &Datastore{
			config: &config.DatastoreConfig{
				Validation: config.NewValidationConfig(),
				Name:       "test-ds",
			},
			syncTreeMutex: &sync.RWMutex{},
			syncTree:      runningRoot,
			taskPool:      vpf,
			cacheClient:   ccb,
			sbi:           sbi,
			dmutex:        dmutex,
			schemaClient:  scb,
		},
	}
}

// TestPerformRevert_SkipsSouthboundApplyWhenDatastoreLocked is the regression
// for the sync-revert race: when a Northbound Transaction holds dmutex,
// Sync Revert must not issue a concurrent Southbound apply from a possibly
// mid-flight device snapshot.
func TestPerformRevert_SkipsSouthboundApplyWhenDatastoreLocked(t *testing.T) {
	ctrl := gomock.NewController(t)
	f := newPerformRevertFixture(t, ctrl)

	f.dmutex.Lock()
	t.Cleanup(f.dmutex.Unlock)
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Times(0)

	if err := f.ds.performRevert(context.Background(), f.revertTree); err != nil {
		t.Fatalf("performRevert() error = %v, want nil (skip when locked)", err)
	}
}

// TestPerformRevert_AppliesWhenDatastoreUnlocked is the positive control for
// the sync-revert dmutex guard: with no Northbound Transaction holding the
// lock, Sync Revert must still Southbound-apply when desired differs from running.
func TestPerformRevert_AppliesWhenDatastoreUnlocked(t *testing.T) {
	ctrl := gomock.NewController(t)
	f := newPerformRevertFixture(t, ctrl)

	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).Times(1)

	if err := f.ds.performRevert(context.Background(), f.revertTree); err != nil {
		t.Fatalf("performRevert() error = %v, want nil", err)
	}
}

// A sync whose running write fails must leave the syncTree as it was: the
// changes are made on a copy that only replaces the syncTree once persisted.
func TestApplyToRunning_PersistFailureLeavesSyncTreeUnchanged(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)

	sc, schema, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatal(err)
	}
	scb := schemaClient.NewSchemaClientBound(schema, sc)
	pl := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))

	syncTree, err := tree.NewTreeRoot(ctx, tree.NewTreeContext(scb, pl))
	if err != nil {
		t.Fatal(err)
	}
	updates, err := types.ExpandAndConvertIntent(ctx, scb, consts.RunningIntentName, consts.RunningValuesPrio, []*sdcpb.Update{{
		Path:  &sdcpb.Path{},
		Value: &sdcpb.TypedValue{Value: &sdcpb.TypedValue_JsonVal{JsonVal: []byte(interfaceDoc("ethernet-1/1", "before"))}},
	}}, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if err := syncTree.AddUpdatesRecursive(ctx, updates, types.NewUpdateInsertFlags()); err != nil {
		t.Fatal(err)
	}
	if err := syncTree.FinishInsertionPhase(ctx); err != nil {
		t.Fatal(err)
	}
	before := syncTree.String()

	ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
	ccb.EXPECT().RunningModify(gomock.Any(), gomock.Any()).Return(errors.New("disk full")).Times(1)

	d := &Datastore{
		config:        &config.DatastoreConfig{Name: "ds1"},
		syncTreeMutex: &sync.RWMutex{},
		syncTree:      syncTree,
		taskPool:      pl,
		cacheClient:   ccb,
	}
	deleteAll := []*sdcpb.Path{{Elem: []*sdcpb.PathElem{}}}
	if err := d.ApplyToRunning(ctx, deleteAll, nil); err == nil {
		t.Fatal("ApplyToRunning() error = nil, want the persist failure")
	}
	if d.syncTree != syncTree {
		t.Error("syncTree was replaced despite the failed persist")
	}
	if got := d.syncTree.String(); got != before {
		t.Errorf("syncTree changed after failed persist:\n%s", cmp.Diff(before, got))
	}
}

// Readers of the syncTree must not wait for a running write to persist: the
// persist happens outside the reader-visible lock.
func TestApplyToRunning_ReaderNotBlockedWhilePersisting(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)

	sc, schema, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatal(err)
	}
	scb := schemaClient.NewSchemaClientBound(schema, sc)
	pl := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
	syncTree, err := tree.NewTreeRoot(ctx, tree.NewTreeContext(scb, pl))
	if err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
	ccb.EXPECT().RunningModify(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, *tree_persist.Intent) error {
		close(entered)
		<-release
		return nil
	}).Times(1)
	ccb.EXPECT().IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
			close(intentChan)
			close(errChan)
		}).AnyTimes()

	d := &Datastore{
		config:        &config.DatastoreConfig{Name: "ds1"},
		syncTreeMutex: &sync.RWMutex{},
		syncTree:      syncTree,
		taskPool:      pl,
		cacheClient:   ccb,
	}

	applyErr := make(chan error, 1)
	go func() {
		applyErr <- d.ApplyToRunning(ctx, nil, nil)
	}()
	<-entered

	readerGot := make(chan struct{})
	go func() {
		d.syncTreeMutex.RLock()
		_ = d.syncTree
		d.syncTreeMutex.RUnlock()
		close(readerGot)
	}()
	select {
	case <-readerGot:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("reader waited on the syncTree lock while the running write was persisting")
	}

	close(release)
	if err := <-applyErr; err != nil {
		t.Fatalf("ApplyToRunning() error = %v", err)
	}
}

// Concurrent GetIntent("running"), BlameConfig (DeepCopy under RLock), String
// (lazy GetLevel cache), and ApplyToRunning on a tree with YANG choices must be
// race-free and return coherent snapshots.
func TestSyncTree_ConcurrentGetIntentAndApplyToRunning(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)

	sc, schema, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatal(err)
	}
	scb := schemaClient.NewRegistry(sc).GetOrCreate(schema)
	t.Cleanup(scb.Close)
	pl := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))

	syncTree, err := tree.NewTreeRoot(ctx, tree.NewTreeContext(scb, pl))
	if err != nil {
		t.Fatal(err)
	}
	initJSON := map[string]any{
		"choices": map[string]any{
			"case1": map[string]any{
				"case-elem": map[string]any{"elem": "init"},
			},
		},
		"interface": []any{
			map[string]any{"name": "ethernet-1/1", "description": "init"},
		},
	}
	if _, err := syncTree.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(initJSON, consts.RunningIntentName, consts.RunningValuesPrio, false), types.NewUpdateInsertFlags(), pl); err != nil {
		t.Fatal(err)
	}
	if err := syncTree.FinishInsertionPhase(ctx); err != nil {
		t.Fatal(err)
	}

	ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
	ccb.EXPECT().RunningModify(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	ccb.EXPECT().IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
			close(intentChan)
			close(errChan)
		}).AnyTimes()

	d := &Datastore{
		config:        &config.DatastoreConfig{Name: "ds1"},
		dmutex:        &sync.Mutex{},
		syncTreeMutex: &sync.RWMutex{},
		syncTree:      syncTree,
		taskPool:      pl,
		cacheClient:   ccb,
		schemaClient:  scb,
		sensitivity:   newNorthboundSensitivity(),
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 8)

	// Writer: repeatedly syncs alternating choice cases and interface descriptions.
	wg.Add(1)
	go func() {
		defer wg.Done()
		rootDelete := []*sdcpb.Path{{Elem: []*sdcpb.PathElem{}}}
		for i := 0; i < 15; i++ {
			caseKey := "case1"
			if i%2 == 1 {
				caseKey = "case2"
			}
			doc := map[string]any{
				"choices": map[string]any{
					caseKey: map[string]any{"log": true},
				},
				"interface": []any{
					map[string]any{"name": "ethernet-1/1", "description": fmt.Sprintf("iter-%d", i)},
				},
			}
			imp := jsonImporter.NewJsonTreeImporter(doc, consts.RunningIntentName, consts.RunningValuesPrio, false)
			if err := d.ApplyToRunning(ctx, rootDelete, imp); err != nil {
				errCh <- err
				return
			}
		}
	}()

	// Readers: concurrent GetIntent("running") + ToJson (outside RLock), BlameConfig (DeepCopy), and String (GetLevel).
	for r := 0; r < 3; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				resp, err := d.GetIntent(ctx, GetIntentOpts{IntentName: consts.RunningIntentName})
				if err != nil {
					errCh <- err
					return
				}
				if _, err := resp.ToJson(ctx); err != nil {
					errCh <- err
					return
				}
				if _, err := d.BlameConfig(ctx, BlameConfigOpts{}); err != nil {
					errCh <- err
					return
				}
				d.syncTreeMutex.RLock()
				_ = d.syncTree.String()
				d.syncTreeMutex.RUnlock()
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent operation failed: %v", err)
	}
}

// TestPerformRevert_DeleteAfterRevertRemovesRevertedConfig is the regression for
// running going stale after a revert: once Sync Revert re-created intent1's
// config on the device, a Transaction deleting intent1 must delete that config
// from the device instead of leaving it behind as unhandled config.
func TestPerformRevert_DeleteAfterRevertRemovesRevertedConfig(t *testing.T) {
	ctrl := gomock.NewController(t)
	f := newPerformRevertFixture(t, ctrl)
	ctx := context.Background()

	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).Times(1)
	if err := f.ds.performRevert(ctx, f.revertTree); err != nil {
		t.Fatalf("performRevert() error = %v, want nil", err)
	}

	tr := dstypes.NewTransaction("delete-intent1", nil)
	ti := dstypes.NewTransactionIntent("intent1", 10)
	ti.SetDeleteFlag()
	if err := tr.AddTransactionIntent(ti, dstypes.TransactionIntentNew); err != nil {
		t.Fatal(err)
	}
	outcome := newTransactionOutcome(tr)
	if err := f.ds.lowlevelTransactionSet(ctx, tr, outcome, true); err != nil {
		t.Fatalf("lowlevelTransactionSet() error = %v", err)
	}

	want := []string{"/interface[name=ethernet-1/1]"}
	got := make([]string, 0, len(outcome.result.Delete))
	for _, p := range outcome.result.Delete {
		got = append(got, p.ToXPath(false))
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("deletes after revert mismatch (-want +got):\n%s", diff)
	}
}
