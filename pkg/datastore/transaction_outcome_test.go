package datastore

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sdcio/data-server/mocks/mockcacheclient"
	"github.com/sdcio/data-server/mocks/mocktarget"
	"github.com/sdcio/data-server/pkg/config"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	targettypes "github.com/sdcio/data-server/pkg/datastore/target/types"
	"github.com/sdcio/data-server/pkg/datastore/types"
	"github.com/sdcio/data-server/pkg/pool"
	"github.com/sdcio/data-server/pkg/tree"
	"github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/importer"
	treeproto "github.com/sdcio/data-server/pkg/tree/importer/proto"
	"github.com/sdcio/data-server/pkg/tree/ops"
	"github.com/sdcio/data-server/pkg/tree/sensitive"
	treetypes "github.com/sdcio/data-server/pkg/tree/types"
	"github.com/sdcio/data-server/pkg/utils/testhelper"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"github.com/sdcio/sdc-protos/tree_persist"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// outcomeFixture is a Datastore with an empty Running, the given intents in the
// intended store, and strict mocks: any southbound Set or intended store write
// not expected by the test fails it.
type outcomeFixture struct {
	ds  *Datastore
	scb schemaClient.SchemaClientBound
	sbi *mocktarget.MockTarget
	ccb *mockcacheclient.MockCacheClientBound
	// storeReadErr, when set, fails reading the stored intents.
	storeReadErr error
	// storedRunning, when set, is Running as the running store returns it;
	// otherwise the store holds an empty Running.
	storedRunning *tree_persist.Intent
}

// storedIntent is an intent in the intended store before the transaction.
type storedIntent struct {
	name     string
	priority int32
	doc      string // RFC7951 JSON at the root
}

func newOutcomeFixture(t *testing.T, stored ...storedIntent) *outcomeFixture {
	t.Helper()
	ctx := context.Background()
	ctrl := gomock.NewController(t)

	sc, schema, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatal(err)
	}
	scb := schemaClient.NewRegistry(sc).GetOrCreate(schema)
	t.Cleanup(scb.Close)

	storedIntents := make([]*tree_persist.Intent, 0, len(stored))
	for _, si := range stored {
		storedIntents = append(storedIntents, storedIntentProto(t, scb, si))
	}

	f := &outcomeFixture{scb: scb}
	ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
	ccb.EXPECT().
		IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
			if f.storeReadErr != nil {
				close(intentChan)
				errChan <- f.storeReadErr
				close(errChan)
				return
			}
			for _, i := range storedIntents {
				intentChan <- treeproto.NewProtoTreeImporter(i)
			}
			close(intentChan)
			close(errChan)
		}).AnyTimes()
	ccb.EXPECT().RunningGet(gomock.Any()).
		DoAndReturn(func(context.Context) (importer.ImportConfigAdapter, error) {
			if f.storedRunning != nil {
				return treeproto.NewProtoTreeImporter(f.storedRunning), nil
			}
			return treeproto.NewProtoTreeImporter(&tree_persist.Intent{IntentName: consts.RunningIntentName}), nil
		}).AnyTimes()

	sbi := mocktarget.NewMockTarget(ctrl)

	pl := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
	syncTree, err := tree.NewTreeRoot(ctx, tree.NewTreeContext(scb, pl))
	if err != nil {
		t.Fatal(err)
	}
	if err := syncTree.FinishInsertionPhase(ctx); err != nil {
		t.Fatal(err)
	}

	ds := &Datastore{
		config:             &config.DatastoreConfig{Validation: config.NewValidationConfig(), Name: "test-ds"},
		syncTreeMutex:      &sync.RWMutex{},
		syncTree:           syncTree,
		taskPool:           pl,
		cacheClient:        ccb,
		sbi:                sbi,
		dmutex:             &sync.Mutex{},
		schemaClient:       scb,
		sensitivePathIndex: sensitive.NewPathIndex(),
	}
	ds.transactionManager = types.NewTransactionManager(NewDatastoreRollbackAdapter(ds), types.WithAutoRollbackLock(ds.dmutex))
	f.ds, f.sbi, f.ccb = ds, sbi, ccb
	return f
}

// intent builds a transaction intent from an RFC7951 JSON document at the root.
func (f *outcomeFixture) intent(t *testing.T, name string, priority int32, jsonDoc string) *types.TransactionIntent {
	t.Helper()
	updates, err := treetypes.ExpandAndConvertIntent(context.Background(), f.scb, name, priority, []*sdcpb.Update{{
		Path:  &sdcpb.Path{},
		Value: &sdcpb.TypedValue{Value: &sdcpb.TypedValue_JsonVal{JsonVal: []byte(jsonDoc)}},
	}}, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	ti := types.NewTransactionIntent(name, priority)
	ti.AddUpdates(updates)
	return ti
}

func intentNamed(name string) gomock.Matcher {
	return gomock.Cond(func(i *tree_persist.Intent) bool { return i.GetIntentName() == name })
}

func deleteIntent(name string, priority int32) *types.TransactionIntent {
	ti := types.NewTransactionIntent(name, priority)
	ti.SetDeleteFlag()
	ti.SetDeleteIgnoreNonExisting()
	return ti
}

func orphanDeleteIntent(name string, priority int32) *types.TransactionIntent {
	ti := deleteIntent(name, priority)
	ti.SetDeleteOnlyIntendedFlag()
	return ti
}

// storedIntentProto exports si through a tree as the intended store holds it.
// Unlike ygot fixtures, the content is not validated, so it may carry findings.
func storedIntentProto(t *testing.T, scb schemaClient.SchemaClientBound, si storedIntent) *tree_persist.Intent {
	t.Helper()
	ctx := context.Background()
	updates, err := treetypes.ExpandAndConvertIntent(ctx, scb, si.name, si.priority, []*sdcpb.Update{{
		Path:  &sdcpb.Path{},
		Value: &sdcpb.TypedValue{Value: &sdcpb.TypedValue_JsonVal{JsonVal: []byte(si.doc)}},
	}}, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	root, err := tree.NewTreeRoot(ctx, tree.NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))))
	if err != nil {
		t.Fatal(err)
	}
	if err := root.AddUpdatesRecursive(ctx, updates, treetypes.NewUpdateInsertFlags()); err != nil {
		t.Fatal(err)
	}
	if err := root.FinishInsertionPhase(ctx); err != nil {
		t.Fatal(err)
	}
	intent, err := ops.TreeExport(root.Entry, si.name, si.priority, false)
	if err != nil {
		t.Fatal(err)
	}
	return intent
}

func interfaceDoc(name, description string) string {
	return fmt.Sprintf(`{"interface":[{"name":%q,"description":%q}]}`, name, description)
}

const (
	// patterntest only accepts "hallo <hex>", so this intent fails validation.
	invalidPatternDoc = `{"patterntest":"hallo zz"}`
	// An unresolvable optional leafref produces a validation warning on the intent.
	optionalLeafrefWarningDoc = `{"leafref-optional":"mgmt0"}`
	optionalLeafrefWarning    = "leafref /leafref-optional value mgmt0 unable to resolve non-mandatory reference /interface/name"
)

// deletedAndOrphaned are the stored intents the tests delete and orphan-delete.
var deletedAndOrphaned = []storedIntent{
	{name: "deleted", priority: 30, doc: interfaceDoc("ethernet-1/2", "deleted")},
	{name: "orphaned", priority: 40, doc: interfaceDoc("ethernet-1/3", "orphaned")},
}

func runName(dryRun bool) string {
	if dryRun {
		return "dry run"
	}
	return "commit"
}

func assertOwnLeafrefWarning(t *testing.T, rsp *types.TransactionResult, name string) {
	t.Helper()
	if got := rsp.Intents[name].Warnings; len(got) != 1 || got[0] != optionalLeafrefWarning {
		t.Errorf("%s: warnings %q, want its own leafref warning", name, got)
	}
}

func assertAllSucceeded(t *testing.T, rsp *types.TransactionResult, names ...string) {
	t.Helper()
	if rsp.Status != types.TransactionStatusSuccess {
		t.Errorf("transaction status = %v, want SUCCESS", rsp.Status)
	}
	if len(rsp.Intents) != len(names) {
		t.Errorf("got outcomes for %d intents, want %d: %v", len(rsp.Intents), len(names), rsp)
	}
	for _, name := range names {
		if o := rsp.Intents[name]; o == nil || o.Status != types.TransactionIntentStatusSuccess || len(o.Errors) != 0 {
			t.Errorf("%s: got %+v, want SUCCESS without errors", name, o)
		}
	}
}

func TestTransactionSet_ValidationFailureFailsOffendingIntentAndAbortsOthers(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		t.Run(runName(dryRun), func(t *testing.T) {
			f := newOutcomeFixture(t, deletedAndOrphaned...)

			intents := []*types.TransactionIntent{
				f.intent(t, "bad", 10, invalidPatternDoc),
				f.intent(t, "clean", 20, optionalLeafrefWarningDoc),
				deleteIntent("deleted", 30),
				orphanDeleteIntent("orphaned", 40),
			}

			rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, nil, time.Minute, dryRun)
			if err != nil {
				t.Fatalf("validation failure must answer with a result, got error %v", err)
			}

			if rsp.Status != types.TransactionStatusFailed {
				t.Errorf("transaction status = %v, want FAILED", rsp.Status)
			}
			if len(rsp.Intents) != 4 {
				t.Errorf("got outcomes for %d intents, want 4: %v", len(rsp.Intents), rsp.Intents)
			}

			bad := rsp.Intents["bad"]
			if bad == nil || bad.Status != types.TransactionIntentStatusFailed {
				t.Fatalf("bad: got %+v, want FAILED", bad)
			}
			if len(bad.Errors) == 0 || !strings.Contains(strings.Join(bad.Errors, "\n"), "patterntest") {
				t.Errorf("bad: errors %q, want its own pattern violation", bad.Errors)
			}

			for _, name := range []string{"clean", "deleted", "orphaned"} {
				o := rsp.Intents[name]
				if o == nil || o.Status != types.TransactionIntentStatusAborted {
					t.Errorf("%s: got %+v, want ABORTED", name, o)
					continue
				}
				if len(o.Errors) != 1 || !strings.Contains(o.Errors[0], "bad") {
					t.Errorf("%s: errors %q, want one reason naming the failing intent", name, o.Errors)
				}
			}

			assertOwnLeafrefWarning(t, rsp, "clean")

			if !dryRun {
				if err := f.ds.TransactionConfirm(context.Background(), "tx"); err == nil {
					t.Error("a failed transaction must not await a confirm")
				}
			}
		})
	}
}

// missingMandatoryDoc is a doublekey list entry without its mandatory leaf.
func missingMandatoryDoc(value1 string) string {
	return fmt.Sprintf(`{"doublekey":[{"key1":"k1a","key2":"k2a","cont":{"value1":%q}}]}`, value1)
}

// withRunning puts doc into Running as unmanaged target configuration.
func (f *outcomeFixture) withRunning(t *testing.T, doc string) {
	t.Helper()
	ctx := context.Background()
	updates, err := treetypes.ExpandAndConvertIntent(ctx, f.scb, consts.RunningIntentName, consts.RunningValuesPrio, []*sdcpb.Update{{
		Path:  &sdcpb.Path{},
		Value: &sdcpb.TypedValue{Value: &sdcpb.TypedValue_JsonVal{JsonVal: []byte(doc)}},
	}}, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ds.syncTree.AddUpdatesRecursive(ctx, updates, treetypes.NewUpdateInsertFlags()); err != nil {
		t.Fatal(err)
	}
	if err := f.ds.syncTree.FinishInsertionPhase(ctx); err != nil {
		t.Fatal(err)
	}
}

// assertValidationOutcome checks a dry run validation failure: exactly the
// named intents are reported, failed ones FAILED with an error containing
// failedReason, every other one ABORTED with one reason naming all of abortNames.
func assertValidationOutcome(t *testing.T, rsp *types.TransactionResult, failed []string, failedReason string, aborted []string, abortNames ...string) {
	t.Helper()
	if rsp.Status != types.TransactionStatusFailed {
		t.Errorf("transaction status = %v, want FAILED", rsp.Status)
	}
	if len(rsp.Intents) != len(failed)+len(aborted) {
		t.Errorf("got outcomes for %d intents, want only the %d request intents: %v", len(rsp.Intents), len(failed)+len(aborted), rsp)
	}
	for _, name := range failed {
		o := rsp.Intents[name]
		if o == nil || o.Status != types.TransactionIntentStatusFailed {
			t.Errorf("%s: got %+v, want FAILED", name, o)
			continue
		}
		if !strings.Contains(strings.Join(o.Errors, "\n"), failedReason) {
			t.Errorf("%s: errors %q, want its own finding containing %q", name, o.Errors, failedReason)
		}
	}
	for _, name := range aborted {
		o := rsp.Intents[name]
		if o == nil || o.Status != types.TransactionIntentStatusAborted {
			t.Errorf("%s: got %+v, want ABORTED", name, o)
			continue
		}
		if len(o.Errors) != 1 {
			t.Errorf("%s: errors %q, want one abort reason", name, o.Errors)
			continue
		}
		for _, cause := range abortNames {
			if !strings.Contains(o.Errors[0], fmt.Sprintf("%q", cause)) {
				t.Errorf("%s: reason %q, want it to name %q", name, o.Errors[0], cause)
			}
		}
	}
}

// A missing mandatory leaf is attributed to the intent whose content lies below
// the list entry, not to a placeholder.
func TestTransactionSet_MissingMandatoryFailsTheIntentBelowTheContainer(t *testing.T) {
	f := newOutcomeFixture(t)

	intents := []*types.TransactionIntent{
		f.intent(t, "missing-mandatory", 10, missingMandatoryDoc("x")),
		f.intent(t, "clean", 20, interfaceDoc("ethernet-1/1", "clean")),
	}

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, nil, time.Minute, true)
	if err != nil {
		t.Fatalf("validation failure must answer with a result, got error %v", err)
	}

	assertValidationOutcome(t, rsp, []string{"missing-mandatory"}, "mandatory child [mandato]", []string{"clean"}, "missing-mandatory")
}

// Owners outside the request are never FAILED and do not appear in the result;
// a finding blaming only them aborts the request intents naming them.
func TestTransactionSet_FindingsOutsideTheRequestAbortTheRequestIntents(t *testing.T) {
	t.Run("stored intent", func(t *testing.T) {
		f := newOutcomeFixture(t, storedIntent{name: "stored", priority: 50, doc: missingMandatoryDoc("stored")})

		intents := []*types.TransactionIntent{
			f.intent(t, "clean", 10, interfaceDoc("ethernet-1/1", "clean")),
		}

		rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, nil, time.Minute, true)
		if err != nil {
			t.Fatalf("validation failure must answer with a result, got error %v", err)
		}

		assertValidationOutcome(t, rsp, nil, "", []string{"clean"}, "stored")
	})
	t.Run("running only is brownfield", func(t *testing.T) {
		f := newOutcomeFixture(t)
		f.withRunning(t, missingMandatoryDoc("unmanaged"))

		intents := []*types.TransactionIntent{
			f.intent(t, "clean", 10, interfaceDoc("ethernet-1/1", "clean")),
		}

		rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, nil, time.Minute, true)
		if err != nil {
			t.Fatalf("validation failure must answer with a result, got error %v", err)
		}

		assertValidationOutcome(t, rsp, nil, "", []string{"clean"}, consts.RunningIntentName)
	})
	t.Run("shared with a request intent", func(t *testing.T) {
		f := newOutcomeFixture(t, storedIntent{name: "stored", priority: 50, doc: missingMandatoryDoc("stored")})

		intents := []*types.TransactionIntent{
			f.intent(t, "adds-below", 10, `{"doublekey":[{"key1":"k1a","key2":"k2a","cont":{"value2":"y"}}]}`),
			f.intent(t, "clean", 20, interfaceDoc("ethernet-1/1", "clean")),
		}

		rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, nil, time.Minute, true)
		if err != nil {
			t.Fatalf("validation failure must answer with a result, got error %v", err)
		}

		assertValidationOutcome(t, rsp, []string{"adds-below"}, "mandatory child [mandato]", []string{"clean"}, "adds-below", "stored")
	})
}

func TestTransactionSet_CommitReportsSuccessForEveryIntent(t *testing.T) {
	f := newOutcomeFixture(t, deletedAndOrphaned...)
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).Times(1)
	f.ccb.EXPECT().IntentModify(gomock.Any(), intentNamed("warned")).Return(nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "deleted", true).Return(nil).Times(1)
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "orphaned", true).Return(nil).Times(1)

	intents := []*types.TransactionIntent{
		f.intent(t, "warned", 10, optionalLeafrefWarningDoc),
		deleteIntent("deleted", 30),
		orphanDeleteIntent("orphaned", 40),
	}

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, nil, time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, "warned", "deleted", "orphaned")
	assertOwnLeafrefWarning(t, rsp, "warned")
	if err := f.ds.TransactionConfirm(context.Background(), "tx"); err != nil {
		t.Errorf("a committed transaction must await a confirm: %v", err)
	}
}

func TestTransactionSet_StoredIntentOutsideTheRequestWithOnlyWarningsIsNotReported(t *testing.T) {
	f := newOutcomeFixture(t, storedIntent{
		name:     "stored-warned",
		priority: 50,
		doc:      optionalLeafrefWarningDoc,
	})
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).Times(1)
	f.ccb.EXPECT().IntentModify(gomock.Any(), intentNamed("clean")).Return(nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)

	intents := []*types.TransactionIntent{
		f.intent(t, "clean", 10, `{"interface":[{"name":"ethernet-1/1","description":"clean"}]}`),
	}

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, nil, time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, "clean")
}

func TestTransactionSet_DryRunReportsSuccessWhenItWouldCommit(t *testing.T) {
	f := newOutcomeFixture(t, deletedAndOrphaned...)

	intents := []*types.TransactionIntent{
		f.intent(t, "warned", 10, optionalLeafrefWarningDoc),
		deleteIntent("deleted", 30),
		orphanDeleteIntent("orphaned", 40),
	}

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, nil, time.Minute, true)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, "warned", "deleted", "orphaned")
	assertOwnLeafrefWarning(t, rsp, "warned")
}

// updateDeleteOrphan returns an update, a delete and an orphan delete of the
// stored deletedAndOrphaned, the intents of the tests failing after validation.
func (f *outcomeFixture) updateDeleteOrphan(t *testing.T) []*types.TransactionIntent {
	t.Helper()
	return []*types.TransactionIntent{
		f.intent(t, "updated", 10, interfaceDoc("ethernet-1/1", "updated")),
		deleteIntent("deleted", 30),
		orphanDeleteIntent("orphaned", 40),
	}
}

// assertAllWithStatus checks that every one of names, and nothing else, has
// status want and the single reason wantReason, the transaction is FAILED, and
// confirming it fails.
func assertAllWithStatus(t *testing.T, f *outcomeFixture, rsp *types.TransactionResult, want types.TransactionIntentStatus, wantReason string, names ...string) {
	t.Helper()
	if rsp == nil {
		t.Fatal("got no result")
	}
	if rsp.Status != types.TransactionStatusFailed {
		t.Errorf("transaction status = %v, want FAILED", rsp.Status)
	}
	if len(rsp.Intents) != len(names) {
		t.Errorf("got outcomes for %d intents, want %d: %v", len(rsp.Intents), len(names), rsp)
	}
	for _, name := range names {
		o := rsp.Intents[name]
		if o == nil || o.Status != want {
			t.Errorf("%s: got %+v, want %v", name, o, want)
			continue
		}
		if len(o.Errors) != 1 || !strings.Contains(o.Errors[0], wantReason) {
			t.Errorf("%s: errors %q, want one reason containing %q", name, o.Errors, wantReason)
		}
	}
	if err := f.ds.TransactionConfirm(context.Background(), "tx"); err == nil {
		t.Error("a failed transaction must not await a confirm")
	}
}

func TestTransactionSet_DeviceRejectionFailsEveryIntent(t *testing.T) {
	f := newOutcomeFixture(t, deletedAndOrphaned...)
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(nil, errors.New("device says no")).Times(1)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", f.updateDeleteOrphan(t), nil, time.Minute, false)
	if err != nil {
		t.Fatalf("a device rejection must answer with a result, got error %v", err)
	}

	assertAllWithStatus(t, f, rsp, types.TransactionIntentStatusFailed, "device says no", "updated", "deleted", "orphaned")
}

func TestTransactionSet_DeviceStatusErrorsFailEveryIntent(t *testing.T) {
	for _, code := range []codes.Code{codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted} {
		t.Run(code.String(), func(t *testing.T) {
			f := newOutcomeFixture(t, deletedAndOrphaned...)
			f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(nil, status.Error(code, "device gave up")).Times(1)

			rsp, err := f.ds.TransactionSet(context.Background(), "tx", f.updateDeleteOrphan(t), nil, time.Minute, false)
			if err != nil {
				t.Fatalf("a device error must answer with a result, got error %v", err)
			}

			assertAllWithStatus(t, f, rsp, types.TransactionIntentStatusFailed, "device gave up", "updated", "deleted", "orphaned")
		})
	}
}

func TestTransactionSet_IntendedStoreWriteFailureAbortsEveryIntent(t *testing.T) {
	f := newOutcomeFixture(t, deletedAndOrphaned...)
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).Times(1)
	f.ccb.EXPECT().IntentModify(gomock.Any(), intentNamed("updated")).Return(errors.New("disk full")).Times(1)
	f.ccb.EXPECT().IntentDelete(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", f.updateDeleteOrphan(t), nil, time.Minute, false)
	if err != nil {
		t.Fatalf("a store failure after the device set must answer with a result, got error %v", err)
	}

	assertAllWithStatus(t, f, rsp, types.TransactionIntentStatusAborted, "disk full", "updated", "deleted", "orphaned")
}

func TestTransactionSet_IntentDeleteFailureAbortsEveryIntent(t *testing.T) {
	f := newOutcomeFixture(t, deletedAndOrphaned...)
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).Times(1)
	f.ccb.EXPECT().IntentModify(gomock.Any(), intentNamed("updated")).Return(nil).AnyTimes()
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "orphaned", true).Return(nil).AnyTimes()
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "deleted", true).Return(errors.New("disk full")).Times(1)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", f.updateDeleteOrphan(t), nil, time.Minute, false)
	if err != nil {
		t.Fatalf("a store failure after the device set must answer with a result, got error %v", err)
	}

	assertAllWithStatus(t, f, rsp, types.TransactionIntentStatusAborted, "disk full", "updated", "deleted", "orphaned")
}

func TestTransactionSet_RunningWritebackFailureAbortsEveryIntent(t *testing.T) {
	f := newOutcomeFixture(t, deletedAndOrphaned...)
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).Times(1)
	f.ccb.EXPECT().IntentModify(gomock.Any(), intentNamed("updated")).Return(nil).Times(1)
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "deleted", true).Return(nil).Times(1)
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "orphaned", true).Return(nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(errors.New("disk full")).Times(1)
	before := f.syncTreeRunning(t)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", f.updateDeleteOrphan(t), nil, time.Minute, false)
	if err != nil {
		t.Fatalf("a writeback failure after the device set must answer with a result, got error %v", err)
	}

	assertAllWithStatus(t, f, rsp, types.TransactionIntentStatusAborted, "disk full", "updated", "deleted", "orphaned")
	f.assertSyncTreeRunning(t, before)
}

// syncTreeRunning exports the running content of the syncTree; nil if it has none.
func (f *outcomeFixture) syncTreeRunning(t *testing.T) *tree_persist.Intent {
	t.Helper()
	f.ds.syncTreeMutex.RLock()
	defer f.ds.syncTreeMutex.RUnlock()
	running, err := ops.TreeExport(f.ds.syncTree.Entry, consts.RunningIntentName, consts.RunningValuesPrio, false)
	if errors.Is(err, ops.ErrorIntentNotPresent) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return running
}

// assertSyncTreeRunning checks that the running content of the syncTree equals want.
func (f *outcomeFixture) assertSyncTreeRunning(t *testing.T, want *tree_persist.Intent) {
	t.Helper()
	if got := f.syncTreeRunning(t); !proto.Equal(got, want) {
		t.Errorf("syncTree running changed by a failed writeback:\ngot  %v\nwant %v", got, want)
	}
}

func TestTransactionSet_RequestLevelFailuresAnswerWithAnErrorAndNoResult(t *testing.T) {
	cases := map[string]struct {
		arrange func(t *testing.T, f *outcomeFixture)
		wantErr error
	}{
		"datastore locked": {
			arrange: func(t *testing.T, f *outcomeFixture) {
				f.ds.dmutex.Lock()
				t.Cleanup(f.ds.dmutex.Unlock)
			},
			wantErr: ErrDatastoreLocked,
		},
		"transaction ongoing": {
			arrange: func(t *testing.T, f *outcomeFixture) {
				if _, err := f.ds.transactionManager.RegisterTransaction(context.Background(), types.NewTransaction("other", f.ds.transactionManager)); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: types.ErrTransactionOngoing,
		},
		"no southbound connection": {
			arrange: func(t *testing.T, f *outcomeFixture) {
				f.ds.sbi = nil
			},
			wantErr: targettypes.ErrNotConnected,
		},
		"connection lost during the set": {
			arrange: func(t *testing.T, f *outcomeFixture) {
				f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(nil, fmt.Errorf("target: %w: broken pipe", targettypes.ErrNotConnected)).Times(1)
			},
			wantErr: targettypes.ErrNotConnected,
		},
		"device locked": {
			arrange: func(t *testing.T, f *outcomeFixture) {
				f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(nil, fmt.Errorf("%w: held by another session", targettypes.ErrDeviceLocked)).Times(1)
			},
			wantErr: targettypes.ErrDeviceLocked,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newOutcomeFixture(t, deletedAndOrphaned...)
			tc.arrange(t, f)

			rsp, err := f.ds.TransactionSet(context.Background(), "tx", f.updateDeleteOrphan(t), nil, time.Minute, false)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("got error %v, want %v", err, tc.wantErr)
			}
			if rsp != nil {
				t.Errorf("got result %v, want none", rsp)
			}
		})
	}
}

func TestTransactionSet_NoOpReportsSuccessWithoutIntents(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		t.Run(runName(dryRun), func(t *testing.T) {
			f := newOutcomeFixture(t)

			rsp, err := f.ds.TransactionSet(context.Background(), "tx", nil, nil, time.Minute, dryRun)
			if err != nil {
				t.Fatal(err)
			}
			assertAllSucceeded(t, rsp)
		})
	}
}

// replacedDoc is replace content that validates cleanly.
var replacedDoc = interfaceDoc("ethernet-1/9", "replaced")

func (f *outcomeFixture) replace(t *testing.T, jsonDoc string) *types.TransactionIntent {
	t.Helper()
	return f.intent(t, consts.ReplaceIntentName, consts.ReplaceValuesPrio, jsonDoc)
}

func TestTransactionSet_ReplaceSuccessReportsTheReplaceIntentWithItsWarnings(t *testing.T) {
	f := newOutcomeFixture(t)
	gomock.InOrder(
		f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{Warnings: []string{"device warns on replace"}}, nil),
		f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil),
	)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(2)
	f.ccb.EXPECT().IntentModify(gomock.Any(), intentNamed("clean")).Return(nil).Times(1)

	intents := []*types.TransactionIntent{f.intent(t, "clean", 10, interfaceDoc("ethernet-1/1", "clean"))}

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, f.replace(t, optionalLeafrefWarningDoc), time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, "clean", consts.ReplaceIntentName)
	want := []string{optionalLeafrefWarning, "device warns on replace"}
	if o := rsp.Intents[consts.ReplaceIntentName]; o == nil || !slices.Equal(o.Warnings, want) {
		t.Errorf("replace: got %+v, want warnings %q", o, want)
	}
	if err := f.ds.TransactionConfirm(context.Background(), "tx"); err != nil {
		t.Errorf("a committed transaction must await a confirm: %v", err)
	}
}

func TestTransactionSet_ReplaceValidationFailureFailsTheReplaceIntentAndAbortsOthers(t *testing.T) {
	cases := map[string]struct {
		doc    string
		reason string
	}{
		"leaf finding":      {doc: invalidPatternDoc, reason: "patterntest"},
		"container finding": {doc: missingMandatoryDoc("x"), reason: "mandatory child [mandato]"},
	}
	for name, tc := range cases {
		for _, dryRun := range []bool{false, true} {
			t.Run(name+"/"+runName(dryRun), func(t *testing.T) {
				f := newOutcomeFixture(t, deletedAndOrphaned...)

				rsp, err := f.ds.TransactionSet(context.Background(), "tx", f.updateDeleteOrphan(t), f.replace(t, tc.doc), time.Minute, dryRun)
				if err != nil {
					t.Fatalf("validation failure must answer with a result, got error %v", err)
				}

				assertValidationOutcome(t, rsp, []string{consts.ReplaceIntentName}, tc.reason, []string{"updated", "deleted", "orphaned"}, consts.ReplaceIntentName)
				if !dryRun {
					if err := f.ds.TransactionConfirm(context.Background(), "tx"); err == nil {
						t.Error("a failed transaction must not await a confirm")
					}
				}
			})
		}
	}
}

func TestTransactionSet_ReplaceDeviceRejectionFailsEveryIntent(t *testing.T) {
	f := newOutcomeFixture(t, deletedAndOrphaned...)
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(nil, errors.New("device says no to replace")).Times(1)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", f.updateDeleteOrphan(t), f.replace(t, replacedDoc), time.Minute, false)
	if err != nil {
		t.Fatalf("a device rejection must answer with a result, got error %v", err)
	}

	assertAllWithStatus(t, f, rsp, types.TransactionIntentStatusFailed, "device says no to replace", "updated", "deleted", "orphaned", consts.ReplaceIntentName)
}

func TestTransactionSet_ReplaceRunningWritebackFailureAbortsEveryIntent(t *testing.T) {
	f := newOutcomeFixture(t, deletedAndOrphaned...)
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(errors.New("disk full")).Times(1)
	before := f.syncTreeRunning(t)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", f.updateDeleteOrphan(t), f.replace(t, replacedDoc), time.Minute, false)
	if err != nil {
		t.Fatalf("a writeback failure after the device set must answer with a result, got error %v", err)
	}

	assertAllWithStatus(t, f, rsp, types.TransactionIntentStatusAborted, "disk full", "updated", "deleted", "orphaned", consts.ReplaceIntentName)
	f.assertSyncTreeRunning(t, before)
}

func TestTransactionSet_ReplaceRequestLevelDeviceErrorAnswersWithAnError(t *testing.T) {
	f := newOutcomeFixture(t, deletedAndOrphaned...)
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(nil, fmt.Errorf("%w: held by another session", targettypes.ErrDeviceLocked)).Times(1)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", f.updateDeleteOrphan(t), f.replace(t, replacedDoc), time.Minute, false)
	if !errors.Is(err, targettypes.ErrDeviceLocked) {
		t.Errorf("got error %v, want %v", err, targettypes.ErrDeviceLocked)
	}
	if rsp != nil {
		t.Errorf("got result %v, want none", rsp)
	}
}

// The replace intent is an intent of the transaction: a sibling failing after
// the replace validated or was applied fails the transaction for it as well.
func TestTransactionSet_ReplaceIsClassifiedWithTheRestOfTheTransaction(t *testing.T) {
	t.Run("sibling validation failure", func(t *testing.T) {
		for _, dryRun := range []bool{false, true} {
			t.Run(runName(dryRun), func(t *testing.T) {
				f := newOutcomeFixture(t)
				if !dryRun {
					f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).Times(1)
					f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)
				}
				intents := []*types.TransactionIntent{
					f.intent(t, "bad", 10, invalidPatternDoc),
					f.intent(t, "clean", 20, interfaceDoc("ethernet-1/1", "clean")),
				}

				rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, f.replace(t, optionalLeafrefWarningDoc), time.Minute, dryRun)
				if err != nil {
					t.Fatalf("validation failure must answer with a result, got error %v", err)
				}

				assertValidationOutcome(t, rsp, []string{"bad"}, "patterntest", []string{"clean", consts.ReplaceIntentName}, "bad")
				assertOwnLeafrefWarning(t, rsp, consts.ReplaceIntentName)
			})
		}
	})
	t.Run("device rejection of the intents", func(t *testing.T) {
		f := newOutcomeFixture(t)
		gomock.InOrder(
			f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil),
			f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(nil, errors.New("device says no")),
		)
		f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)
		intents := []*types.TransactionIntent{f.intent(t, "clean", 10, interfaceDoc("ethernet-1/1", "clean"))}

		rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, f.replace(t, replacedDoc), time.Minute, false)
		if err != nil {
			t.Fatalf("a device rejection must answer with a result, got error %v", err)
		}

		assertAllWithStatus(t, f, rsp, types.TransactionIntentStatusFailed, "device says no", "clean", consts.ReplaceIntentName)
	})
}

func TestTransactionSet_ReplaceDryRunReportsSuccessWhenItWouldCommit(t *testing.T) {
	t.Run("with other intents", func(t *testing.T) {
		f := newOutcomeFixture(t, deletedAndOrphaned...)

		rsp, err := f.ds.TransactionSet(context.Background(), "tx", f.updateDeleteOrphan(t), f.replace(t, optionalLeafrefWarningDoc), time.Minute, true)
		if err != nil {
			t.Fatal(err)
		}

		assertAllSucceeded(t, rsp, "updated", "deleted", "orphaned", consts.ReplaceIntentName)
		assertOwnLeafrefWarning(t, rsp, consts.ReplaceIntentName)
	})
	t.Run("alone", func(t *testing.T) {
		f := newOutcomeFixture(t)

		rsp, err := f.ds.TransactionSet(context.Background(), "tx", nil, f.replace(t, optionalLeafrefWarningDoc), time.Minute, true)
		if err != nil {
			t.Fatal(err)
		}

		assertAllSucceeded(t, rsp, consts.ReplaceIntentName)
		assertOwnLeafrefWarning(t, rsp, consts.ReplaceIntentName)
	})
}

// A replace alone sets the device once: after the replace nothing else of the
// request changes the device.
// The device lost content outside a transaction (e.g. a reset), which the
// running store still holds; the replace is checked against the device as
// synced, not against that stale content.
func TestTransactionSet_ReplaceIgnoresStaleContentOfTheRunningStore(t *testing.T) {
	f := newOutcomeFixture(t)
	f.storedRunning = storedIntentProto(t, f.scb, storedIntent{name: consts.RunningIntentName, priority: consts.RunningValuesPrio, doc: invalidPatternDoc})
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(2)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", nil, f.replace(t, replacedDoc), time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, consts.ReplaceIntentName)
}

func TestTransactionSet_ReplaceAloneCommits(t *testing.T) {
	f := newOutcomeFixture(t)
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(2)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", nil, f.replace(t, replacedDoc), time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, consts.ReplaceIntentName)
	if err := f.ds.TransactionConfirm(context.Background(), "tx"); err != nil {
		t.Errorf("a committed transaction must await a confirm: %v", err)
	}
}

// deviceChange is what a southbound Set received: updated leaf values by XPath
// and deleted XPaths.
type deviceChange struct {
	updates map[string]string
	deletes []string
}

// recordSet makes the next southbound Set accept the change and record it into got.
func (f *outcomeFixture) recordSet(t *testing.T, got *deviceChange) {
	t.Helper()
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, source targettypes.TargetSource) (*sdcpb.SetDataResponse, error) {
		updates, uerr := source.ToProtoUpdates(ctx, true)
		deletes, derr := source.ToProtoDeletes(ctx)
		if uerr != nil || derr != nil {
			t.Errorf("reading the device change: %v, %v", uerr, derr)
		}
		*got = deviceChange{updates: map[string]string{}}
		for _, u := range updates {
			got.updates[u.GetPath().ToXPath(false)] = u.GetValue().ToString()
		}
		for _, p := range deletes {
			got.deletes = append(got.deletes, p.ToXPath(false))
		}
		return &sdcpb.SetDataResponse{}, nil
	}).Times(1)
}

const ethernet11Description = "/interface[name=ethernet-1/1]/description"

// shadowingOrphan is an orphan-deleted intent above a lower-priority intent
// claiming the same leaf; Running holds the orphan's value.
var shadowingOrphan = []storedIntent{
	{name: "orphaned", priority: 10, doc: interfaceDoc("ethernet-1/1", "orphan value")},
	{name: "lower", priority: 20, doc: interfaceDoc("ethernet-1/1", "lower value")},
}

func TestTransactionSet_OrphanDeleteShadowingALowerIntentPushesTheLowerValue(t *testing.T) {
	f := newOutcomeFixture(t, shadowingOrphan...)
	f.withRunning(t, interfaceDoc("ethernet-1/1", "orphan value"))
	var got deviceChange
	f.recordSet(t, &got)
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "orphaned", true).Return(nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", []*types.TransactionIntent{orphanDeleteIntent("orphaned", 10)}, nil, time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, "orphaned")
	if v := got.updates[ethernet11Description]; v != "lower value" {
		t.Errorf("device got description %q, want the lower intent's value; change %+v", v, got)
	}
	if len(got.deletes) != 0 {
		t.Errorf("device got deletes %q, want none", got.deletes)
	}
}

// The intents are stored lowest precedence first, so the orphans arrive after
// the intent taking over; the takeover must not depend on that order.
func TestTransactionSet_TwoOrphanDeletesShadowingALowerIntentPushTheLowerValue(t *testing.T) {
	f := newOutcomeFixture(t,
		storedIntent{name: "lower", priority: 30, doc: interfaceDoc("ethernet-1/1", "lower value")},
		storedIntent{name: "orphaned-2", priority: 20, doc: interfaceDoc("ethernet-1/1", "second orphan value")},
		storedIntent{name: "orphaned-1", priority: 10, doc: interfaceDoc("ethernet-1/1", "orphan value")},
	)
	f.withRunning(t, interfaceDoc("ethernet-1/1", "orphan value"))
	var got deviceChange
	f.recordSet(t, &got)
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "orphaned-1", true).Return(nil).Times(1)
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "orphaned-2", true).Return(nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)

	intents := []*types.TransactionIntent{orphanDeleteIntent("orphaned-1", 10), orphanDeleteIntent("orphaned-2", 20)}
	rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, nil, time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, "orphaned-1", "orphaned-2")
	if v := got.updates[ethernet11Description]; v != "lower value" {
		t.Errorf("device got description %q, want the lower intent's value; change %+v", v, got)
	}
	if len(got.deletes) != 0 {
		t.Errorf("device got deletes %q, want none", got.deletes)
	}
}

// runningValue returns the value of the leaf at xpath in Running, or "".
func (f *outcomeFixture) runningValue(t *testing.T, xpath string) string {
	t.Helper()
	running, err := f.ds.GetIntent(context.Background(), GetIntentOpts{
		IntentName:                consts.RunningIntentName,
		NorthboundSensitivityOpts: NorthboundSensitivityOpts{IncludeSensitive: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	updates, err := running.ToProtoUpdates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range updates {
		if u.GetPath().ToXPath(false) == xpath {
			return u.GetValue().ToString()
		}
	}
	return ""
}

func TestTransactionSet_UnclaimedOrphanDeleteLeavesItsValuesInRunning(t *testing.T) {
	f := newOutcomeFixture(t, storedIntent{name: "orphaned", priority: 10, doc: interfaceDoc("ethernet-1/1", "orphan value")})
	f.withRunning(t, interfaceDoc("ethernet-1/1", "orphan value"))
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "orphaned", true).Return(nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", []*types.TransactionIntent{orphanDeleteIntent("orphaned", 10)}, nil, time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, "orphaned")
	if d := f.runningValue(t, ethernet11Description); d != "orphan value" {
		t.Errorf("running description = %q, want the orphaned value to stay", d)
	}
	if err := f.ds.TransactionConfirm(context.Background(), "tx"); err != nil {
		t.Errorf("a committed transaction must await a confirm: %v", err)
	}
}

// The orphaned intent was never applied, so the device holds neither its
// values nor their YANG defaults; orphan-deleting it changes nothing there.
func TestTransactionSet_OrphanDeleteOfAnUnappliedIntentSendsNoDefaults(t *testing.T) {
	f := newOutcomeFixture(t, storedIntent{name: "orphaned", priority: 10, doc: `{"interface":[{"name":"ethernet-1/1","admin-state":"disable"}]}`})
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "orphaned", true).Return(nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", []*types.TransactionIntent{orphanDeleteIntent("orphaned", 10)}, nil, time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, "orphaned")
}

// choiceContentDoc holds a case of the /choices choice and a list entry whose
// ipv4 container holds a case of the address-type choice.
const choiceContentDoc = `{"choices":{"case1":{"case-elem":{"elem":"case1-content"}}},"choice-list":[{"name":"apn-10","ipv4":{"address":"10.0.0.1"}}]}`

// The device lost the intent's choice content (e.g. a reset, with the intent
// non-revertive), so deleting the intent changes nothing there and commits
// even without a southbound connection.
func TestTransactionSet_DeleteOfChoiceContentAbsentFromTheDeviceSkipsTheDevice(t *testing.T) {
	f := newOutcomeFixture(t, storedIntent{name: "apn", priority: 10, doc: choiceContentDoc})
	f.ds.sbi = nil
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "apn", true).Return(nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", []*types.TransactionIntent{deleteIntent("apn", 10)}, nil, time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, "apn")
	if err := f.ds.TransactionConfirm(context.Background(), "tx"); err != nil {
		t.Errorf("a committed transaction must await a confirm: %v", err)
	}
}

func TestTransactionSet_DeleteOfChoiceContentOnTheDeviceDeletesIt(t *testing.T) {
	f := newOutcomeFixture(t, storedIntent{name: "apn", priority: 10, doc: choiceContentDoc})
	f.withRunning(t, `{"interface":[{"name":"ethernet-1/1","description":"unmanaged"}],`+choiceContentDoc[1:])
	var got deviceChange
	f.recordSet(t, &got)
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "apn", true).Return(nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", []*types.TransactionIntent{deleteIntent("apn", 10)}, nil, time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, "apn")
	slices.Sort(got.deletes)
	if want := []string{"/choice-list[name=apn-10]", "/choices"}; !slices.Equal(got.deletes, want) || len(got.updates) != 0 {
		t.Errorf("device got %+v, want only the deletes %q", got, want)
	}
}

// The replace path reads Running from the store, so a transaction deleting
// everything the device held must store the empty Running instead of keeping
// the deleted content there.
func TestTransactionSet_DeletingAllOfRunningStoresAnEmptyRunning(t *testing.T) {
	doc := interfaceDoc("ethernet-1/1", "only content")
	f := newOutcomeFixture(t, storedIntent{name: "deleted", priority: 10, doc: doc})
	f.withRunning(t, doc)
	var got deviceChange
	f.recordSet(t, &got)
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "deleted", true).Return(nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), gomock.Cond(func(i *tree_persist.Intent) bool {
		return i.GetIntentName() == consts.RunningIntentName && i.GetPriority() == consts.RunningValuesPrio && len(i.GetRoot().GetChilds()) == 0
	})).Return(nil).Times(1)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", []*types.TransactionIntent{deleteIntent("deleted", 10)}, nil, time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, "deleted")
	if want := []string{"/interface[name=ethernet-1/1]"}; !slices.Equal(got.deletes, want) {
		t.Errorf("device got deletes %q, want %q", got.deletes, want)
	}
	if d := f.runningValue(t, ethernet11Description); d != "" {
		t.Errorf("running description = %q, want it deleted", d)
	}
}

func TestTransactionSet_StoreFailureWithoutADeviceChangeAbortsEveryIntent(t *testing.T) {
	f := newOutcomeFixture(t, storedIntent{name: "orphaned", priority: 10, doc: interfaceDoc("ethernet-1/1", "orphan value")})
	f.withRunning(t, interfaceDoc("ethernet-1/1", "orphan value"))
	f.ds.sbi = nil
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "orphaned", true).Return(errors.New("disk full")).Times(1)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", []*types.TransactionIntent{orphanDeleteIntent("orphaned", 10)}, nil, time.Minute, false)
	if err != nil {
		t.Fatalf("a store failure must answer with a result, got error %v", err)
	}

	assertAllWithStatus(t, f, rsp, types.TransactionIntentStatusAborted, "disk full", "orphaned")
}

func TestTransactionSet_DeviceRejectionOfTheTakeoverFailsTheOrphanDelete(t *testing.T) {
	f := newOutcomeFixture(t, shadowingOrphan...)
	f.withRunning(t, interfaceDoc("ethernet-1/1", "orphan value"))
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(nil, errors.New("device says no")).Times(1)

	intents := []*types.TransactionIntent{
		orphanDeleteIntent("orphaned", 10),
		f.intent(t, "updated", 30, interfaceDoc("ethernet-1/2", "updated")),
	}

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, nil, time.Minute, false)
	if err != nil {
		t.Fatalf("a device rejection must answer with a result, got error %v", err)
	}

	assertAllWithStatus(t, f, rsp, types.TransactionIntentStatusFailed, "device says no", "orphaned", "updated")
}

func TestTransactionSet_ResentOrphanDeleteOfAGoneIntentSucceeds(t *testing.T) {
	f := newOutcomeFixture(t)
	f.ccb.EXPECT().IntentDelete(gomock.Any(), "orphaned", true).Return(nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", []*types.TransactionIntent{orphanDeleteIntent("orphaned", 10)}, nil, time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, "orphaned")
}

// explicitDeleteIntent deletes the given XPaths from the target and has no content.
func explicitDeleteIntent(t *testing.T, name string, priority int32, xpaths ...string) *types.TransactionIntent {
	t.Helper()
	ti := types.NewTransactionIntent(name, priority)
	for _, xp := range xpaths {
		p, err := sdcpb.ParsePath(xp)
		if err != nil {
			t.Fatal(err)
		}
		ti.AddExplicitDeletes([]*sdcpb.Path{p})
	}
	return ti
}

func TestTransactionSet_ExplicitDeleteAloneReachesTheDevice(t *testing.T) {
	f := newOutcomeFixture(t)
	f.withRunning(t, interfaceDoc("ethernet-1/1", "unmanaged"))
	var got deviceChange
	f.recordSet(t, &got)
	f.ccb.EXPECT().IntentModify(gomock.Any(), intentNamed("deleter")).Return(nil).Times(1)
	f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", []*types.TransactionIntent{explicitDeleteIntent(t, "deleter", 10, ethernet11Description)}, nil, time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}

	assertAllSucceeded(t, rsp, "deleter")
	if !slices.Equal(got.deletes, []string{ethernet11Description}) || len(got.updates) != 0 {
		t.Errorf("device got %+v, want only the delete of %s", got, ethernet11Description)
	}
}

// Without a southbound connection a transaction commits only when its computed
// device change is empty; otherwise it answers "not connected" without a result.
func TestTransactionSet_TargetNotConnectedCommitsOnlyWithoutADeviceChange(t *testing.T) {
	const runningDoc = `{"interface":[{"name":"ethernet-1/1","description":"orphan value"},{"name":"ethernet-1/2","description":"sibling"}]}`
	orphaned := storedIntent{name: "orphaned", priority: 10, doc: interfaceDoc("ethernet-1/1", "orphan value")}
	sibling := storedIntent{name: "sibling", priority: 30, doc: interfaceDoc("ethernet-1/2", "sibling")}

	cases := map[string]struct {
		stored []storedIntent
		// intents are sent next to the orphan delete of "orphaned".
		intents     func(t *testing.T, f *outcomeFixture) []*types.TransactionIntent
		wantNotConn bool
	}{
		"orphan delete alone, unclaimed": {
			stored: []storedIntent{orphaned},
		},
		"orphan delete with an unchanged sibling re-sent": {
			stored: []storedIntent{orphaned, sibling},
			intents: func(t *testing.T, f *outcomeFixture) []*types.TransactionIntent {
				return []*types.TransactionIntent{f.intent(t, "sibling", 30, interfaceDoc("ethernet-1/2", "sibling"))}
			},
		},
		"orphan delete shadowing a lower-priority intent": {
			stored:      shadowingOrphan,
			wantNotConn: true,
		},
		"orphan delete with a changed sibling": {
			stored: []storedIntent{orphaned, sibling},
			intents: func(t *testing.T, f *outcomeFixture) []*types.TransactionIntent {
				return []*types.TransactionIntent{f.intent(t, "sibling", 30, interfaceDoc("ethernet-1/2", "changed"))}
			},
			wantNotConn: true,
		},
		"orphan delete with an explicit delete": {
			stored: []storedIntent{orphaned},
			intents: func(t *testing.T, f *outcomeFixture) []*types.TransactionIntent {
				return []*types.TransactionIntent{explicitDeleteIntent(t, "deleter", 20, "/interface[name=ethernet-1/2]/description")}
			},
			wantNotConn: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newOutcomeFixture(t, tc.stored...)
			f.withRunning(t, runningDoc)
			f.ds.sbi = nil
			intents := []*types.TransactionIntent{orphanDeleteIntent("orphaned", 10)}
			if tc.intents != nil {
				intents = append(intents, tc.intents(t, f)...)
			}
			names := make([]string, 0, len(intents))
			for _, i := range intents {
				names = append(names, i.GetName())
			}
			if !tc.wantNotConn {
				f.ccb.EXPECT().IntentDelete(gomock.Any(), "orphaned", true).Return(nil).Times(1)
				for _, n := range names[1:] {
					f.ccb.EXPECT().IntentModify(gomock.Any(), intentNamed(n)).Return(nil).Times(1)
				}
				f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)
			}

			rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, nil, time.Minute, false)

			if tc.wantNotConn {
				if !errors.Is(err, targettypes.ErrNotConnected) {
					t.Errorf("got error %v, want %v", err, targettypes.ErrNotConnected)
				}
				if rsp != nil {
					t.Errorf("got result %v, want none", rsp)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertAllSucceeded(t, rsp, names...)
			if d := f.runningValue(t, ethernet11Description); d != "orphan value" {
				t.Errorf("running description = %q, want the orphaned value to stay", d)
			}
			if err := f.ds.TransactionConfirm(context.Background(), "tx"); err != nil {
				t.Errorf("a committed transaction must await a confirm: %v", err)
			}
		})
	}
}

// Once the replace reached the device, nothing of the request is "not
// attempted" any more: a later error aborts every intent instead of answering
// with an error.
func TestTransactionSet_ErrorAfterTheReplaceReachedTheDeviceAbortsEveryIntent(t *testing.T) {
	cases := map[string]struct {
		arrange    func(t *testing.T, f *outcomeFixture)
		wantReason string
	}{
		"second set device locked": {
			arrange: func(t *testing.T, f *outcomeFixture) {
				gomock.InOrder(
					f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil),
					f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(nil, fmt.Errorf("%w: held by another session", targettypes.ErrDeviceLocked)),
				)
			},
			wantReason: "held by another session",
		},
		"second set not connected": {
			arrange: func(t *testing.T, f *outcomeFixture) {
				gomock.InOrder(
					f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil),
					f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(nil, fmt.Errorf("target: %w: broken pipe", targettypes.ErrNotConnected)),
				)
			},
			wantReason: "broken pipe",
		},
		"stored intents cannot be read": {
			arrange: func(t *testing.T, f *outcomeFixture) {
				f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).Times(1)
				f.storeReadErr = errors.New("store unreadable")
			},
			wantReason: "store unreadable",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newOutcomeFixture(t)
			f.ccb.EXPECT().RunningModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)
			tc.arrange(t, f)
			intents := []*types.TransactionIntent{f.intent(t, "clean", 10, interfaceDoc("ethernet-1/1", "clean"))}

			rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, f.replace(t, replacedDoc), time.Minute, false)
			if err != nil {
				t.Fatalf("an error after the replace reached the device must answer with a result, got error %v", err)
			}

			assertAllWithStatus(t, f, rsp, types.TransactionIntentStatusAborted, tc.wantReason, "clean", consts.ReplaceIntentName)
		})
	}
}
