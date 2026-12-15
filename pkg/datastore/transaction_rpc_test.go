package datastore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/openconfig/ygot/ygot"
	"github.com/sdcio/data-server/mocks/mockcacheclient"
	"github.com/sdcio/data-server/mocks/mocktarget"
	"github.com/sdcio/data-server/pkg/cache"
	"github.com/sdcio/data-server/pkg/cache/configserver"
	"github.com/sdcio/data-server/pkg/config"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/datastore/types"
	"github.com/sdcio/data-server/pkg/pool"
	"github.com/sdcio/data-server/pkg/tree"
	"github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/importer"
	jsonImporter "github.com/sdcio/data-server/pkg/tree/importer/json"
	treeproto "github.com/sdcio/data-server/pkg/tree/importer/proto"
	"github.com/sdcio/data-server/pkg/tree/processors"
	"github.com/sdcio/data-server/pkg/tree/sensitive"
	treetypes "github.com/sdcio/data-server/pkg/tree/types"
	"github.com/sdcio/data-server/pkg/utils/testhelper"
	sdcio_schema "github.com/sdcio/data-server/tests/sdcioygot"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"github.com/sdcio/sdc-protos/tree_persist"
	"go.uber.org/mock/gomock"
	"google.golang.org/protobuf/proto"
)

func TestTransactionSet_PreviouslyApplied(t *testing.T) {
	ctx := context.Background()

	// Setup Schema
	sc, schema, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatal(err)
	}
	scb := schemaClient.NewRegistry(sc).GetOrCreate(schema)

	// Setup Running Config Data
	runningDevice := &sdcio_schema.Device{
		Interface: map[string]*sdcio_schema.SdcioModel_Interface{
			"ethernet-1/1": {
				Name:        ygot.String("ethernet-1/1"),
				Description: ygot.String("my description"),
			},
		},
	}
	runningJson, err := ygot.EmitJSON(runningDevice, &ygot.EmitJSONConfig{
		Format:         ygot.RFC7951,
		SkipValidation: false,
	})
	if err != nil {
		t.Fatalf("failed to marshal running config: %v", err)
	}
	var runningAny any
	if err := json.Unmarshal([]byte(runningJson), &runningAny); err != nil {
		t.Fatalf("unmarshal running config: %v", err)
	}

	// Setup Intent Data (Same as Running)
	intentStrSame := runningJson // Same content

	// Setup Intent Data (Different)
	deviceDiff := &sdcio_schema.Device{
		Interface: map[string]*sdcio_schema.SdcioModel_Interface{
			"ethernet-1/1": {
				Name:        ygot.String("ethernet-1/1"),
				Description: ygot.String("new description"),
			},
		},
	}
	intentStrDiff, _ := ygot.EmitJSON(deviceDiff, &ygot.EmitJSONConfig{
		Format:         ygot.RFC7951,
		SkipValidation: false,
	})

	tests := []struct {
		name              string
		previouslyApplied bool
		nonRevertive      bool
		intentStr         string
		expectUpdates     bool
	}{
		{
			name:              "Revertive - Not Previously Applied - Should Produce Updates (Redundant)",
			previouslyApplied: false,
			nonRevertive:      false,
			intentStr:         intentStrSame,
			expectUpdates:     true,
		},
		{
			name:              "Revertive - Previously Applied - Should Produce Updates (PA Ignored)",
			previouslyApplied: true,
			nonRevertive:      false,
			intentStr:         intentStrSame,
			expectUpdates:     true,
		},
		{
			name:              "Revertive - Previously Applied - But Value Changed - Should Produce Updates",
			previouslyApplied: true,
			nonRevertive:      false,
			intentStr:         intentStrDiff,
			expectUpdates:     true,
		},
		{
			name:              "NonRevertive - Previously Applied - Value Changed - Should Produce NO Updates",
			previouslyApplied: true,
			nonRevertive:      true,
			intentStr:         intentStrDiff,
			expectUpdates:     false,
		},
		{
			name:              "NonRevertive - Not Previously Applied - Value Changed - Should Produce Updates",
			previouslyApplied: false,
			nonRevertive:      true,
			intentStr:         intentStrDiff,
			expectUpdates:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			// Setup Mock Cache Client
			ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
			// Expect IntentGetAll (called by LoadAllButRunningIntents)
			ccb.EXPECT().
				IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, excludeIntentNames []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
					close(intentChan)
					close(errChan)
				}).AnyTimes()

			// Expect IntentModify (called by TransactionSet to save intent)
			ccb.EXPECT().IntentModify(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
			// Expect RunningModify (called by writeBackSyncTree to persist running)
			ccb.EXPECT().RunningModify(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

			// Setup Mock SBI
			sbi := mocktarget.NewMockTarget(ctrl)
			// Expect Set if updates are expected or if dryRun is false (we will use dryRun=false)
			// Actually TransactionSet calls applyIntent which calls sbi.Set
			sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).AnyTimes()

			// Setup SyncTree with Running Config
			tc := tree.NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
			syncTreeRoot, err := tree.NewTreeRoot(ctx, tc)
			if err != nil {
				t.Fatalf("failed to create sync tree root: %v", err)
			}
			vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			// Populate SyncTree with Running config
			_, err = syncTreeRoot.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(runningAny, consts.RunningIntentName, consts.RunningValuesPrio, false), treetypes.NewUpdateInsertFlags(), vpf)
			if err != nil {
				t.Fatalf("failed to import running config: %v", err)
			}
			err = syncTreeRoot.FinishInsertionPhase(ctx)
			if err != nil {
				t.Fatalf("failed to finish insertion phase: %v", err)
			}
			// Reset flags on syncTree so everything is "existing"
			err = processors.NewResetFlagsProcessor(&processors.ResetFlagsProcessorParams{NewFlag: true, UpdateFlag: true}).Run(syncTreeRoot.Entry, vpf)
			if err != nil {
				t.Fatalf("failed to reset flags: %v", err)
			}

			// Setup Datastore
			ds := &Datastore{
				config: &config.DatastoreConfig{
					Validation: config.NewValidationConfig(),
					Name:       "test-ds",
				},
				syncTreeMutex:      &sync.RWMutex{},
				syncTree:           syncTreeRoot, // Pre-populated syncTree
				taskPool:           vpf,
				cacheClient:        ccb,
				sbi:                sbi,
				dmutex:             &sync.Mutex{},
				schemaClient:       scb,
				sensitivePathIndex: sensitive.NewPathIndex(),
			}
			ds.transactionManager = types.NewTransactionManager(NewDatastoreRollbackAdapter(ds), types.WithAutoRollbackLock(ds.dmutex))

			// Prepare Transaction Request
			transactionId := "txn-1"

			// Build TransactionIntent from req using helper or manually
			// We need types.TransactionIntent
			intentName := "intent1"
			priority := int32(10)

			ti := types.NewTransactionIntent(intentName, priority)
			if tt.previouslyApplied {
				ti.SetPreviouslyApplied()
			}
			if tt.nonRevertive {
				ti.SetNonRevertive()
			}

			// Parse updates from intentStr
			updates, err := treetypes.ExpandAndConvertIntent(ctx, scb, intentName, priority, []*sdcpb.Update{{
				Path: &sdcpb.Path{},
				Value: &sdcpb.TypedValue{
					Value: &sdcpb.TypedValue_JsonVal{
						JsonVal: []byte(tt.intentStr),
					},
				},
			}}, time.Now().Unix())
			if err != nil {
				t.Fatalf("failed to expand intent: %v", err)
			}
			ti.AddUpdates(updates)

			transactionIntents := []*types.TransactionIntent{ti}

			// Call TransactionSet
			resp, err := ds.TransactionSet(ctx, transactionId, transactionIntents, nil, 10*time.Second, false)
			if err != nil {
				t.Fatalf("TransactionSet failed: %v", err)
			}

			// Verify Updates
			hasUpdates := len(resp.Update) > 0
			if hasUpdates != tt.expectUpdates {
				t.Errorf("Expected updates: %v, got: %v (count: %d)\nUpdates: %v", tt.expectUpdates, hasUpdates, len(resp.Update), resp.Update)
			}

			if err := ds.TransactionConfirm(ctx, transactionId); err != nil {
				t.Fatalf("TransactionConfirm failed: %v", err)
			}
		})
	}
}

func TestLoadAllButRunningIntents_PropagatesStreamErrorAndCancelsEarly(t *testing.T) {
	ctx := context.Background()
	sc, schema, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatalf("InitSDCIOSchema: %v", err)
	}
	scb := schemaClient.NewSchemaClientBound(schema, sc)

	t.Run("stream error", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		wantErr := fmt.Errorf("cache read failure")
		ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
		ccb.EXPECT().
			IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
				errChan <- wantErr
				close(errChan)
				close(intentChan)
			})

		vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
		root, err := tree.NewTreeRoot(ctx, tree.NewTreeContext(scb, vpf))
		if err != nil {
			t.Fatal(err)
		}
		ds := &Datastore{cacheClient: ccb, taskPool: vpf}
		if _, err := ds.LoadAllButRunningIntents(ctx, root); !errors.Is(err, wantErr) {
			t.Fatalf("got err %v, want %v", err, wantErr)
		}
	})

	t.Run("import error cancels producer ctx", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		producerCancelled := make(chan struct{})
		ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
		ccb.EXPECT().
			IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(streamCtx context.Context, _ []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
				defer close(intentChan)
				defer close(errChan)
				intentChan <- treeproto.NewProtoTreeImporter(&tree_persist.Intent{
					IntentName: "bad",
					Root: &tree_persist.TreeElement{
						Childs: []*tree_persist.TreeElement{{Name: "nonexistent-schema-element"}},
					},
				})
				<-streamCtx.Done()
				close(producerCancelled)
			})

		vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
		root, err := tree.NewTreeRoot(ctx, tree.NewTreeContext(scb, vpf))
		if err != nil {
			t.Fatal(err)
		}
		ds := &Datastore{cacheClient: ccb, taskPool: vpf}
		if _, err := ds.LoadAllButRunningIntents(ctx, root); err == nil {
			t.Fatal("expected import error, got nil")
		}
		select {
		case <-producerCancelled:
		case <-time.After(5 * time.Second):
			t.Fatal("producer ctx was not cancelled on early return")
		}
	})
}

// TestTransactionSet_SensitivePathsPersisted: sensitive_paths on TransactionIntent
// are persisted on the tree_persist.Intent written by IntentModify.
func TestTransactionSet_SensitivePathsPersisted(t *testing.T) {
	ctx := context.Background()

	sc, schema, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatal(err)
	}
	scb := schemaClient.NewRegistry(sc).GetOrCreate(schema)
	t.Cleanup(scb.Close)

	wantPaths := []*sdcpb.Path{
		{Elem: []*sdcpb.PathElem{{Name: "interface"}, {Name: "description"}}, IsRootBased: true},
		{Elem: []*sdcpb.PathElem{{Name: "bgp"}, {Name: "neighbors"}, {Name: "auth-password"}}, IsRootBased: true},
	}

	// Build a minimal intent payload with one leaf so TreeExport produces
	// a non-empty tree_persist.Intent and IntentModify is called (not IntentDelete).
	intentDevice := &sdcio_schema.Device{
		Interface: map[string]*sdcio_schema.SdcioModel_Interface{
			"ethernet-1/1": {
				Name:        ygot.String("ethernet-1/1"),
				Description: ygot.String("sensitive-test"),
			},
		},
	}
	intentJSON, err := ygot.EmitJSON(intentDevice, &ygot.EmitJSONConfig{
		Format:         ygot.RFC7951,
		SkipValidation: false,
	})
	if err != nil {
		t.Fatalf("failed to marshal intent: %v", err)
	}

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	var capturedIntent *tree_persist.Intent
	ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
	ccb.EXPECT().
		IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, excludeIntentNames []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
			close(intentChan)
			close(errChan)
		}).AnyTimes()
	ccb.EXPECT().
		IntentModify(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, intent *tree_persist.Intent) error {
			if intent.GetIntentName() == "intent-sensitive" {
				capturedIntent = intent
			}
			return nil
		}).AnyTimes()
	ccb.EXPECT().
		RunningModify(gomock.Any(), gomock.Any()).
		Return(nil).AnyTimes()

	sbi := mocktarget.NewMockTarget(ctrl)
	sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).AnyTimes()

	vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
	tc := tree.NewTreeContext(scb, vpf)
	syncTreeRoot, err := tree.NewTreeRoot(ctx, tc)
	if err != nil {
		t.Fatal(err)
	}
	err = syncTreeRoot.FinishInsertionPhase(ctx)
	if err != nil {
		t.Fatal(err)
	}

	ds := &Datastore{
		config: &config.DatastoreConfig{
			Validation: config.NewValidationConfig(),
			Name:       "test-ds",
		},
		syncTreeMutex:      &sync.RWMutex{},
		syncTree:           syncTreeRoot,
		taskPool:           vpf,
		cacheClient:        ccb,
		sbi:                sbi,
		dmutex:             &sync.Mutex{},
		schemaClient:       scb,
		sensitivePathIndex: sensitive.NewPathIndex(),
	}
	ds.transactionManager = types.NewTransactionManager(NewDatastoreRollbackAdapter(ds), types.WithAutoRollbackLock(ds.dmutex))

	ti := types.NewTransactionIntent("intent-sensitive", 10)
	ti.SetSensitivePaths(wantPaths)

	updates, err := treetypes.ExpandAndConvertIntent(ctx, scb, "intent-sensitive", 10, []*sdcpb.Update{{
		Path: &sdcpb.Path{},
		Value: &sdcpb.TypedValue{
			Value: &sdcpb.TypedValue_JsonVal{JsonVal: []byte(intentJSON)},
		},
	}}, time.Now().Unix())
	if err != nil {
		t.Fatalf("failed to expand intent: %v", err)
	}
	ti.AddUpdates(updates)

	_, err = ds.TransactionSet(ctx, "txn-sensitive", []*types.TransactionIntent{ti}, nil, 10*time.Second, false)
	if err != nil {
		t.Fatalf("TransactionSet failed: %v", err)
	}
	if err := ds.TransactionConfirm(ctx, "txn-sensitive"); err != nil {
		t.Fatalf("TransactionConfirm failed: %v", err)
	}

	if capturedIntent == nil {
		t.Fatal("IntentModify was not called for intent-sensitive")
	}
	gotXPaths := make([]string, 0, len(capturedIntent.GetSensitivePaths()))
	for _, p := range capturedIntent.GetSensitivePaths() {
		gotXPaths = append(gotXPaths, p.ToXPath(true))
	}
	wantXPaths := make([]string, 0, len(wantPaths))
	for _, p := range wantPaths {
		wantXPaths = append(wantXPaths, p.ToXPath(true))
	}
	if diff := cmp.Diff(wantXPaths, gotXPaths); diff != "" {
		t.Errorf("SensitivePaths mismatch (-want +got):\n%s", diff)
	}
}

// TestTransactionCancel_RestoresSensitivePathMarkers: cancel after a second
// TransactionSet must not leave path markers cleared when the rolled-back
// transaction tried to change or drop sensitive_paths.
func TestTransactionCancel_RestoresSensitivePathMarkers(t *testing.T) {
	ctx := context.Background()

	sc, schema, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatal(err)
	}
	scb := schemaClient.NewRegistry(sc).GetOrCreate(schema)
	t.Cleanup(scb.Close)

	intentDevice := &sdcio_schema.Device{
		Interface: map[string]*sdcio_schema.SdcioModel_Interface{
			"ethernet-1/1": {
				Name:        ygot.String("ethernet-1/1"),
				Description: ygot.String("sensitive-test"),
			},
		},
	}
	intentJSON, err := ygot.EmitJSON(intentDevice, &ygot.EmitJSONConfig{
		Format:         ygot.RFC7951,
		SkipValidation: false,
	})
	if err != nil {
		t.Fatalf("failed to marshal intent: %v", err)
	}

	oldPaths := []*sdcpb.Path{
		{Elem: []*sdcpb.PathElem{{Name: "interface"}, {Name: "description"}}, IsRootBased: true},
	}
	newPaths := []*sdcpb.Path{
		{Elem: []*sdcpb.PathElem{{Name: "bgp"}, {Name: "neighbors"}, {Name: "auth-password"}}, IsRootBased: true},
	}

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	var modifyCalls [][]*sdcpb.Path
	var cachedIntent *tree_persist.Intent
	ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
	ccb.EXPECT().
		IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, excludeIntentNames []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
			if cachedIntent != nil {
				intentChan <- treeproto.NewProtoTreeImporter(cachedIntent)
			}
			close(intentChan)
			close(errChan)
		}).AnyTimes()
	ccb.EXPECT().
		IntentModify(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, intent *tree_persist.Intent) error {
			if intent.GetIntentName() == "intent-sensitive" {
				modifyCalls = append(modifyCalls, intent.GetSensitivePaths())
				cachedIntent = intent
			}
			return nil
		}).AnyTimes()
	ccb.EXPECT().
		RunningModify(gomock.Any(), gomock.Any()).
		Return(nil).AnyTimes()

	sbi := mocktarget.NewMockTarget(ctrl)
	sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).AnyTimes()

	vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
	tc := tree.NewTreeContext(scb, vpf)
	syncTreeRoot, err := tree.NewTreeRoot(ctx, tc)
	if err != nil {
		t.Fatal(err)
	}
	if err := syncTreeRoot.FinishInsertionPhase(ctx); err != nil {
		t.Fatal(err)
	}

	ds := &Datastore{
		config: &config.DatastoreConfig{
			Validation: config.NewValidationConfig(),
			Name:       "test-ds",
		},
		syncTreeMutex:      &sync.RWMutex{},
		syncTree:           syncTreeRoot,
		taskPool:           vpf,
		cacheClient:        ccb,
		sbi:                sbi,
		dmutex:             &sync.Mutex{},
		schemaClient:       scb,
		sensitivePathIndex: sensitive.NewPathIndex(),
	}
	ds.transactionManager = types.NewTransactionManager(NewDatastoreRollbackAdapter(ds))

	buildTI := func(paths []*sdcpb.Path) *types.TransactionIntent {
		ti := types.NewTransactionIntent("intent-sensitive", 10)
		ti.SetSensitivePaths(paths)
		updates, err := treetypes.ExpandAndConvertIntent(ctx, scb, "intent-sensitive", 10, []*sdcpb.Update{{
			Path: &sdcpb.Path{},
			Value: &sdcpb.TypedValue{
				Value: &sdcpb.TypedValue_JsonVal{JsonVal: []byte(intentJSON)},
			},
		}}, time.Now().Unix())
		if err != nil {
			t.Fatalf("failed to expand intent: %v", err)
		}
		ti.AddUpdates(updates)
		return ti
	}

	_, err = ds.TransactionSet(ctx, "txn-1", []*types.TransactionIntent{buildTI(oldPaths)}, nil, 10*time.Second, false)
	if err != nil {
		t.Fatalf("first TransactionSet failed: %v", err)
	}
	if err := ds.TransactionConfirm(ctx, "txn-1"); err != nil {
		t.Fatalf("first TransactionConfirm failed: %v", err)
	}

	_, err = ds.TransactionSet(ctx, "txn-2", []*types.TransactionIntent{buildTI(newPaths)}, nil, 10*time.Second, false)
	if err != nil {
		t.Fatalf("second TransactionSet failed: %v", err)
	}
	if err := ds.TransactionCancel(ctx, "txn-2"); err != nil {
		t.Fatalf("TransactionCancel failed: %v", err)
	}

	wantXPaths := []string{oldPaths[0].ToXPath(true)}
	gotIndex := pathSliceToXPaths(ds.sensitivePathIndex.PathsFor("intent-sensitive"))
	if diff := cmp.Diff(wantXPaths, gotIndex); diff != "" {
		t.Errorf("PathIndex after cancel (-want +got):\n%s", diff)
	}

	if len(modifyCalls) < 2 {
		t.Fatalf("expected at least 2 IntentModify calls, got %d", len(modifyCalls))
	}
	gotRollback := pathSliceToXPaths(modifyCalls[len(modifyCalls)-1])
	if diff := cmp.Diff(wantXPaths, gotRollback); diff != "" {
		t.Errorf("IntentModify on rollback (-want +got):\n%s", diff)
	}
}

func pathSliceToXPaths(paths []*sdcpb.Path) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, p.ToXPath(true))
	}
	return out
}

// TestTransactionSet_IntentDeleteFailureHardFailsTransaction is the
// regression test for the asymmetry ADR 0003 fixes: a failed IntentDelete
// RPC must hard-fail the transaction the same way a failed IntentModify
// already does, rather than being logged and swallowed — a swallowed
// failure here leaves exactly the silent ghost last-applied entry this
// whole fix exists to close.
func TestTransactionSet_IntentDeleteFailureHardFailsTransaction(t *testing.T) {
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
				Description: ygot.String("existing"),
			},
		},
	}
	fixtureIntent := buildFixtureIntent(t, scb, "intent1", 10, fixtureDevice)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	wantErr := errors.New("delete rpc failed")
	ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
	ccb.EXPECT().
		IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
			intentChan <- treeproto.NewProtoTreeImporter(fixtureIntent)
			close(intentChan)
			close(errChan)
		}).AnyTimes()
	ccb.EXPECT().IntentDelete(gomock.Any(), "intent1", gomock.Any()).Return(wantErr)

	sbi := mocktarget.NewMockTarget(ctrl)
	sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).AnyTimes()

	vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
	tc := tree.NewTreeContext(scb, vpf)
	syncTreeRoot, err := tree.NewTreeRoot(ctx, tc)
	if err != nil {
		t.Fatal(err)
	}
	if err := syncTreeRoot.FinishInsertionPhase(ctx); err != nil {
		t.Fatal(err)
	}

	ds := &Datastore{
		config: &config.DatastoreConfig{
			Validation: config.NewValidationConfig(),
			Name:       "test-ds",
		},
		syncTreeMutex:      &sync.RWMutex{},
		syncTree:           syncTreeRoot,
		taskPool:           vpf,
		cacheClient:        ccb,
		sbi:                sbi,
		dmutex:             &sync.Mutex{},
		schemaClient:       scb,
		sensitivePathIndex: sensitive.NewPathIndex(),
	}
	ds.transactionManager = types.NewTransactionManager(NewDatastoreRollbackAdapter(ds))

	ti := types.NewTransactionIntent("intent1", 10)
	ti.SetDeleteFlag()

	rsp, err := ds.TransactionSet(ctx, "txn-delete-fail", []*types.TransactionIntent{ti}, nil, 10*time.Second, false)
	if err != nil {
		t.Fatalf("a store failure must answer with a result, got error %v", err)
	}
	if rsp.Status != types.TransactionStatusFailed {
		t.Errorf("transaction status = %v, want FAILED", rsp.Status)
	}
	o := rsp.Intents["intent1"]
	if o == nil || len(o.Errors) != 1 || !strings.Contains(o.Errors[0], wantErr.Error()) {
		t.Errorf("intent1 outcome = %+v, want one error containing %q", o, wantErr)
	}
}

// TestTransactionRollback_RestoresDeletedIntent verifies a rollback (the
// same path a timeout/cancel drives via TransactionManager.Cancel) re-runs
// TransactionSet on the transaction's old intents, and that a deleted
// intent's IntentModify call during that replay carries the pre-delete
// content back — the "rollback restores it" half of ADR 0003, symmetric
// with device-state rollback.
func TestTransactionRollback_RestoresDeletedIntent(t *testing.T) {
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
				Description: ygot.String("existing"),
			},
		},
	}
	fixtureIntent := buildFixtureIntent(t, scb, "intent1", 10, fixtureDevice)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	var deleteCalls int
	var modifyCalls []*tree_persist.Intent
	ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
	ccb.EXPECT().
		IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
			intentChan <- treeproto.NewProtoTreeImporter(fixtureIntent)
			close(intentChan)
			close(errChan)
		}).AnyTimes()
	ccb.EXPECT().
		IntentDelete(gomock.Any(), "intent1", gomock.Any()).
		DoAndReturn(func(context.Context, string, bool) error {
			deleteCalls++
			return nil
		}).AnyTimes()
	ccb.EXPECT().
		IntentModify(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, intent *tree_persist.Intent) error {
			modifyCalls = append(modifyCalls, intent)
			return nil
		}).AnyTimes()
	ccb.EXPECT().RunningModify(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	sbi := mocktarget.NewMockTarget(ctrl)
	sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).AnyTimes()

	vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
	tc := tree.NewTreeContext(scb, vpf)
	syncTreeRoot, err := tree.NewTreeRoot(ctx, tc)
	if err != nil {
		t.Fatal(err)
	}
	if err := syncTreeRoot.FinishInsertionPhase(ctx); err != nil {
		t.Fatal(err)
	}

	ds := &Datastore{
		config: &config.DatastoreConfig{
			Validation: config.NewValidationConfig(),
			Name:       "test-ds",
		},
		syncTreeMutex:      &sync.RWMutex{},
		syncTree:           syncTreeRoot,
		taskPool:           vpf,
		cacheClient:        ccb,
		sbi:                sbi,
		dmutex:             &sync.Mutex{},
		schemaClient:       scb,
		sensitivePathIndex: sensitive.NewPathIndex(),
	}
	ds.transactionManager = types.NewTransactionManager(NewDatastoreRollbackAdapter(ds))

	ti := types.NewTransactionIntent("intent1", 10)
	ti.SetDeleteFlag()

	_, err = ds.TransactionSet(ctx, "txn-rollback", []*types.TransactionIntent{ti}, nil, 10*time.Second, false)
	if err != nil {
		t.Fatalf("TransactionSet() (delete) error = %v", err)
	}
	if deleteCalls != 1 {
		t.Fatalf("IntentDelete call count = %d, want 1", deleteCalls)
	}
	if len(modifyCalls) != 0 {
		t.Fatalf("IntentModify call count after delete = %d, want 0", len(modifyCalls))
	}

	if err := ds.transactionManager.Cancel(ctx, "txn-rollback"); err != nil {
		t.Fatalf("Cancel() (rollback) error = %v", err)
	}

	if len(modifyCalls) != 1 {
		t.Fatalf("IntentModify call count after rollback = %d, want 1 (restore)", len(modifyCalls))
	}
	restored := modifyCalls[0]
	if got := restored.GetIntentName(); got != "intent1" {
		t.Errorf("restored intent name = %q, want %q", got, "intent1")
	}
	if got := findLeafStringValue(t, restored.GetRoot(), "description"); got != "existing" {
		t.Errorf("restored intent's description leaf = %q, want %q (the pre-delete content, not just the name)", got, "existing")
	}
}

// findLeafStringValue depth-first searches el for a leaf named name and
// returns its decoded string value, so rollback/restore tests can assert on
// actual content rather than just the intent's name/priority.
func findLeafStringValue(t *testing.T, el *tree_persist.TreeElement, name string) string {
	t.Helper()
	if el == nil {
		return ""
	}
	if el.GetName() == name && len(el.GetLeafVariant()) > 0 {
		tv := &sdcpb.TypedValue{}
		if err := proto.Unmarshal(el.GetLeafVariant(), tv); err != nil {
			t.Fatalf("unmarshal leaf %q: %v", name, err)
		}
		return tv.GetStringVal()
	}
	for _, c := range el.GetChilds() {
		if v := findLeafStringValue(t, c, name); v != "" {
			return v
		}
	}
	return ""
}

// TestConfigServerBackend_DeleteApply_NoRehydration is the ghost-intent
// regression test named directly in ticket 03's checklist: under
// Cache.Type: config-server, a delete-apply must remove the last-applied
// entry immediately, so the very next LoadAllButRunningIntents — the exact
// call that rehydrated a deleted intent1 in the original bug — does not
// bring it back. Unlike the other tests in this file, this one wires a real
// *cache.ConfigServerCache over configserver.FakeConfigSnapshotClient (not a
// generic mockcacheclient), so it exercises the actual seam this ticket
// built, not just "some IntentWriter got called."
func TestConfigServerBackend_DeleteApply_NoRehydration(t *testing.T) {
	ctx := context.Background()

	sc, schema, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatal(err)
	}
	scb := schemaClient.NewRegistry(sc).GetOrCreate(schema)
	t.Cleanup(scb.Close)

	fakeClient := configserver.NewFakeConfigSnapshotClient()
	const cacheName = "ns1.target1"
	ccb := cache.NewCacheClientBound(cacheName, cache.NewConfigServerCache(fakeClient))
	if err := ccb.InstanceCreate(ctx); err != nil {
		t.Fatalf("InstanceCreate() error = %v", err)
	}

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	sbi := mocktarget.NewMockTarget(ctrl)
	sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).AnyTimes()

	vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
	tc := tree.NewTreeContext(scb, vpf)
	syncTreeRoot, err := tree.NewTreeRoot(ctx, tc)
	if err != nil {
		t.Fatal(err)
	}
	if err := syncTreeRoot.FinishInsertionPhase(ctx); err != nil {
		t.Fatal(err)
	}

	ds := &Datastore{
		config: &config.DatastoreConfig{
			Validation: config.NewValidationConfig(),
			Name:       "test-ds",
		},
		syncTreeMutex:      &sync.RWMutex{},
		syncTree:           syncTreeRoot,
		taskPool:           vpf,
		cacheClient:        ccb,
		sbi:                sbi,
		dmutex:             &sync.Mutex{},
		schemaClient:       scb,
		sensitivePathIndex: sensitive.NewPathIndex(),
	}
	ds.transactionManager = types.NewTransactionManager(NewDatastoreRollbackAdapter(ds))

	// Apply #1: create intent1 with real content.
	intentJSON, err := ygot.EmitJSON(&sdcio_schema.Device{
		Interface: map[string]*sdcio_schema.SdcioModel_Interface{
			"ethernet-1/1": {Name: ygot.String("ethernet-1/1"), Description: ygot.String("existing")},
		},
	}, &ygot.EmitJSONConfig{Format: ygot.RFC7951, SkipValidation: false})
	if err != nil {
		t.Fatalf("marshal intent content: %v", err)
	}
	tiCreate := types.NewTransactionIntent("intent1", 10)
	updates, err := treetypes.ExpandAndConvertIntent(ctx, scb, "intent1", 10, []*sdcpb.Update{{
		Path:  &sdcpb.Path{},
		Value: &sdcpb.TypedValue{Value: &sdcpb.TypedValue_JsonVal{JsonVal: []byte(intentJSON)}},
	}}, time.Now().Unix())
	if err != nil {
		t.Fatalf("expand intent: %v", err)
	}
	tiCreate.AddUpdates(updates)
	if _, err := ds.TransactionSet(ctx, "txn-create", []*types.TransactionIntent{tiCreate}, nil, 10*time.Second, false); err != nil {
		t.Fatalf("TransactionSet() (create) error = %v", err)
	}
	if err := ds.transactionManager.Confirm("txn-create"); err != nil {
		t.Fatalf("Confirm() (create) error = %v", err)
	}

	// Sanity: intent1 is now visible via the seam.
	preRoot, err := tree.NewTreeRoot(ctx, tc)
	if err != nil {
		t.Fatal(err)
	}
	if err := preRoot.FinishInsertionPhase(ctx); err != nil {
		t.Fatal(err)
	}
	names, err := ds.LoadAllButRunningIntents(ctx, preRoot)
	if err != nil {
		t.Fatalf("LoadAllButRunningIntents() (pre-delete) error = %v", err)
	}
	if diff := cmp.Diff([]string{"ns1.intent1"}, names); diff != "" {
		t.Fatalf("LoadAllButRunningIntents() (pre-delete) mismatch (-want +got):\n%s", diff)
	}

	// Apply #2: delete intent1.
	tiDelete := types.NewTransactionIntent("intent1", 10)
	tiDelete.SetDeleteFlag()
	if _, err := ds.TransactionSet(ctx, "txn-delete", []*types.TransactionIntent{tiDelete}, nil, 10*time.Second, false); err != nil {
		t.Fatalf("TransactionSet() (delete) error = %v", err)
	}

	// The regression: the very next LoadAllButRunningIntents must not
	// rehydrate intent1.
	postRoot, err := tree.NewTreeRoot(ctx, tc)
	if err != nil {
		t.Fatal(err)
	}
	if err := postRoot.FinishInsertionPhase(ctx); err != nil {
		t.Fatal(err)
	}
	names, err = ds.LoadAllButRunningIntents(ctx, postRoot)
	if err != nil {
		t.Fatalf("LoadAllButRunningIntents() (post-delete) error = %v", err)
	}
	if len(names) != 0 {
		t.Errorf("LoadAllButRunningIntents() (post-delete) = %v, want empty — intent1 was rehydrated after delete-apply", names)
	}
}

// TestForEachIntent_NarrowIntentReader: forEachIntent visits every intent
// from a BoundIntentReader.
func TestForEachIntent_NarrowIntentReader(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	intentA := &tree_persist.Intent{IntentName: "intent-a", Priority: 10}
	intentB := &tree_persist.Intent{IntentName: "intent-b", Priority: 20}

	reader := mockcacheclient.NewMockBoundIntentReader(ctrl)
	reader.EXPECT().
		IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
			intentChan <- treeproto.NewProtoTreeImporter(intentA)
			intentChan <- treeproto.NewProtoTreeImporter(intentB)
			close(intentChan)
			close(errChan)
		})

	var gotNames []string
	err := forEachIntent(ctx, reader, nil, func(intent importer.IntentAdapter) error {
		gotNames = append(gotNames, intent.GetName())
		return nil
	})
	if err != nil {
		t.Fatalf("forEachIntent() error = %v", err)
	}

	wantNames := []string{"intent-a", "intent-b"}
	if diff := cmp.Diff(wantNames, gotNames); diff != "" {
		t.Errorf("visited intent names mismatch (-want +got):\n%s", diff)
	}
}

// TestForEachIntent_PropagatesStreamError: forEachIntent returns the first
// error from the cache stream and does not call fn.
func TestForEachIntent_PropagatesStreamError(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	wantErr := errors.New("boom")

	reader := mockcacheclient.NewMockBoundIntentReader(ctrl)
	reader.EXPECT().
		IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
			errChan <- wantErr
			close(intentChan)
			close(errChan)
		})

	err := forEachIntent(ctx, reader, nil, func(importer.IntentAdapter) error {
		t.Fatal("fn should not be called when the stream errors")
		return nil
	})
	if !errors.Is(err, wantErr) {
		t.Errorf("forEachIntent() error = %v, want %v", err, wantErr)
	}
}

// TestSdcpbTransactionIntentToInternalTI_SensitivePaths verifies that
// sensitive_paths schema.Path values are passed through to the internal
// TransactionIntent unchanged.
func TestSdcpbTransactionIntentToInternalTI_SensitivePaths(t *testing.T) {
	ctx := context.Background()

	sc, schema, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatal(err)
	}
	scb := schemaClient.NewRegistry(sc).GetOrCreate(schema)
	t.Cleanup(scb.Close)
	ds := &Datastore{schemaClient: scb}

	paths := []*sdcpb.Path{
		{Elem: []*sdcpb.PathElem{{Name: "bgp"}, {Name: "neighbors"}, {Name: "auth-password"}}, IsRootBased: true},
		{Elem: []*sdcpb.PathElem{{Name: "interface"}, {Name: "description"}}, IsRootBased: true},
	}
	req := &sdcpb.TransactionIntent{
		Intent:         "test-intent",
		Priority:       10,
		Delete:         true,
		SensitivePaths: paths,
	}

	ti, err := ds.SdcpbTransactionIntentToInternalTI(ctx, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := ti.GetSensitivePaths()
	if len(got) != len(paths) {
		t.Fatalf("got %d sensitive paths, want %d", len(got), len(paths))
	}
	for i, p := range paths {
		if got[i].ToXPath(true) != p.ToXPath(true) {
			t.Errorf("sensitive_paths[%d]: got %q, want %q", i, got[i].ToXPath(true), p.ToXPath(true))
		}
	}
}
