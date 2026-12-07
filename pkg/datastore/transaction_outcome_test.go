package datastore

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sdcio/data-server/mocks/mockcacheclient"
	"github.com/sdcio/data-server/mocks/mocktarget"
	"github.com/sdcio/data-server/pkg/config"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/datastore/types"
	"github.com/sdcio/data-server/pkg/pool"
	"github.com/sdcio/data-server/pkg/tree"
	"github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/ops"
	treetypes "github.com/sdcio/data-server/pkg/tree/types"
	"github.com/sdcio/data-server/pkg/utils/testhelper"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"github.com/sdcio/sdc-protos/tree_persist"
	"go.uber.org/mock/gomock"
)

// outcomeFixture is a Datastore with an empty Running, the given intents in the
// intended store, and strict mocks: any southbound Set or intended store write
// not expected by the test fails it.
type outcomeFixture struct {
	ds  *Datastore
	scb schemaClient.SchemaClientBound
	sbi *mocktarget.MockTarget
	ccb *mockcacheclient.MockCacheClientBound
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
	scb := schemaClient.NewSchemaClientBound(schema, sc)

	storedIntents := make([]*tree_persist.Intent, 0, len(stored))
	for _, si := range stored {
		storedIntents = append(storedIntents, storedIntentProto(t, scb, si))
	}

	ccb := mockcacheclient.NewMockCacheClientBound(ctrl)
	ccb.EXPECT().
		IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ []string, intentChan chan<- *tree_persist.Intent, errChan chan<- error) {
			for _, i := range storedIntents {
				intentChan <- i
			}
			close(intentChan)
			close(errChan)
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
		config:        &config.DatastoreConfig{Validation: config.NewValidationConfig(), Name: "test-ds"},
		syncTreeMutex: &sync.RWMutex{},
		syncTree:      syncTree,
		taskPool:      pl,
		cacheClient:   ccb,
		sbi:           sbi,
		dmutex:        &sync.Mutex{},
		schemaClient:  scb,
	}
	ds.transactionManager = types.NewTransactionManager(NewDatastoreRollbackAdapter(ds), types.WithAutoRollbackLock(ds.dmutex))
	return &outcomeFixture{ds: ds, scb: scb, sbi: sbi, ccb: ccb}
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

// Mandatory checks report their findings under the "unknown" owner, which is not
// an intent of the request. An owner outside the request appears in the result
// only with errors: FAILED under its own name, every request intent aborted naming it.
func TestTransactionSet_ValidationFailureOutsideTheRequestAbortsAllIntents(t *testing.T) {
	f := newOutcomeFixture(t)

	intents := []*types.TransactionIntent{
		f.intent(t, "missing-mandatory", 10, `{"doublekey":[{"key1":"k1a","key2":"k2a","cont":{"value1":"x"}}]}`),
		f.intent(t, "clean", 20, `{"interface":[{"name":"ethernet-1/1","description":"clean"}]}`),
	}

	rsp, err := f.ds.TransactionSet(context.Background(), "tx", intents, nil, time.Minute, true)
	if err != nil {
		t.Fatalf("validation failure must answer with a result, got error %v", err)
	}

	if rsp.Status != types.TransactionStatusFailed {
		t.Errorf("transaction status = %v, want FAILED", rsp.Status)
	}
	if len(rsp.Intents) != 3 {
		t.Errorf("got outcomes for %d owners, want the 2 request intents and unknown: %v", len(rsp.Intents), rsp)
	}
	unknown := rsp.Intents["unknown"]
	if unknown == nil || unknown.Status != types.TransactionIntentStatusFailed || len(unknown.Errors) == 0 {
		t.Errorf("unknown: got %+v, want FAILED with the mandatory finding", unknown)
	}
	for _, name := range []string{"missing-mandatory", "clean"} {
		o := rsp.Intents[name]
		if o == nil || o.Status != types.TransactionIntentStatusAborted {
			t.Errorf("%s: got %+v, want ABORTED", name, o)
			continue
		}
		if len(o.Errors) != 1 || !strings.Contains(o.Errors[0], "unknown") {
			t.Errorf("%s: errors %q, want one reason naming the failing owner", name, o.Errors)
		}
	}
}

func TestTransactionSet_CommitReportsSuccessForEveryIntent(t *testing.T) {
	f := newOutcomeFixture(t, deletedAndOrphaned...)
	f.sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).Times(1)
	f.ccb.EXPECT().IntentModify(gomock.Any(), intentNamed("warned")).Return(nil).Times(1)
	f.ccb.EXPECT().IntentModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)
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
	f.ccb.EXPECT().IntentModify(gomock.Any(), intentNamed(consts.RunningIntentName)).Return(nil).Times(1)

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
