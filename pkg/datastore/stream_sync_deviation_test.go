package datastore

import (
	"context"
	"encoding/json"
	"runtime"
	"sync"
	"testing"
	"time"

	gnmiapi "github.com/openconfig/gnmi/proto/gnmi"
	cacheconfig "github.com/sdcio/cache/pkg/config"
	"github.com/sdcio/data-server/mocks/mocktarget"
	"github.com/sdcio/data-server/pkg/cache"
	"github.com/sdcio/data-server/pkg/config"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	targetgnmi "github.com/sdcio/data-server/pkg/datastore/target/gnmi"
	"github.com/sdcio/data-server/pkg/datastore/types"
	"github.com/sdcio/data-server/pkg/pool"
	"github.com/sdcio/data-server/pkg/tree"
	"github.com/sdcio/data-server/pkg/utils/testhelper"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"go.uber.org/mock/gomock"
)

type streamSyncTestTarget struct {
	respChan chan *gnmiapi.SubscribeResponse
	errChan  chan error
}

func (s *streamSyncTestTarget) Subscribe(context.Context, *gnmiapi.SubscribeRequest, string) (chan *gnmiapi.SubscribeResponse, chan error) {
	return s.respChan, s.errChan
}

func streamInterfaceDescriptionNotif(ifName, desc string) *gnmiapi.SubscribeResponse {
	return &gnmiapi.SubscribeResponse{
		Response: &gnmiapi.SubscribeResponse_Update{
			Update: &gnmiapi.Notification{
				Update: []*gnmiapi.Update{{
					Path: &gnmiapi.Path{Elem: []*gnmiapi.PathElem{
						{Name: "interface", Key: map[string]string{"name": ifName}},
						{Name: "description"},
					}},
					Val: &gnmiapi.TypedValue{Value: &gnmiapi.TypedValue_StringVal{StringVal: desc}},
				}},
			},
		},
	}
}

func streamSyncResponse() *gnmiapi.SubscribeResponse {
	return &gnmiapi.SubscribeResponse{Response: &gnmiapi.SubscribeResponse_SyncResponse{SyncResponse: true}}
}

func runningInterfaceDescription(t *testing.T, ds *Datastore, ifName, want string) {
	t.Helper()
	ds.syncTreeMutex.RLock()
	defer ds.syncTreeMutex.RUnlock()
	path := &sdcpb.Path{Elem: []*sdcpb.PathElem{
		sdcpb.NewPathElem("interface", map[string]string{"name": ifName}),
		sdcpb.NewPathElem("description", nil),
	}}
	le := ds.runningLeafEntryLocked(path)
	if le == nil {
		t.Fatalf("no running description at /interface[name=%s]/description", ifName)
	}
	got := le.Value().GetStringVal()
	if got != want {
		t.Fatalf("running description = %q, want %q", got, want)
	}
}

// TestStreamSync_PlainStringDriftAfterIntentSetNotDiscarded exercises the CI
// failure shape: gNMI stream blocks on an empty channel, a non-revertive intent
// push completes, then on-change drift arrives in the same sync batch.
func TestStreamSync_PlainStringDriftAfterIntentSetNotDiscarded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	ctrl := gomock.NewController(t)

	sc, schemaCfg, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatalf("init schema: %v", err)
	}
	scb := schemaClient.NewRegistry(sc).GetOrCreate(schemaCfg)
	confirmed := newConfirmedAppliedValues()
	vpf := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
	tc := tree.NewTreeContext(scb, vpf, tree.WithConfirmedAppliedValues(confirmed))
	syncTreeRoot, err := tree.NewTreeRoot(ctx, tc)
	if err != nil {
		t.Fatalf("NewTreeRoot: %v", err)
	}
	if err := syncTreeRoot.FinishInsertionPhase(ctx); err != nil {
		t.Fatalf("FinishInsertionPhase: %v", err)
	}

	const dsName = "stream-drift"
	localCache, err := cache.NewLocalCache(&cacheconfig.CacheConfig{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocalCache: %v", err)
	}
	if err := localCache.InstanceCreate(ctx, dsName); err != nil {
		t.Fatalf("InstanceCreate: %v", err)
	}
	ccb := cache.NewCacheClientBound(dsName, localCache)

	sbi := mocktarget.NewMockTarget(ctrl)
	sbi.EXPECT().Set(gomock.Any(), gomock.Any()).Return(&sdcpb.SetDataResponse{}, nil).Times(1)

	ds := &Datastore{
		config: &config.DatastoreConfig{
			Name:       dsName,
			Schema:     schemaCfg,
			Validation: config.NewValidationConfig(),
		},
		syncTreeMutex:    &sync.RWMutex{},
		syncTree:         syncTreeRoot,
		taskPool:         vpf,
		cacheClient:      ccb,
		sbi:              sbi,
		dmutex:           &sync.Mutex{},
		m:                &sync.RWMutex{},
		schemaClient:     scb,
		ctx:              ctx,
		cfn:              cancel,
		deviationClients: make(map[sdcpb.DataServer_WatchDeviationsServer]string),
		confirmedApplied: confirmed,
	}
	ds.transactionManager = types.NewTransactionManager(NewDatastoreRollbackAdapter(ds), types.WithAutoRollbackLock(ds.dmutex))

	const (
		ifName       = "ethernet-1/1"
		intentDesc   = "intent1"
		deviceDrift  = "device-changed"
		xpathDesc    = "/interface[name=ethernet-1/1]/description"
	)

	intentPayload, err := json.Marshal(map[string]any{
		"interface": []any{
			map[string]any{"name": ifName, "description": intentDesc},
		},
	})
	if err != nil {
		t.Fatalf("marshal intent: %v", err)
	}
	intent, err := ds.SdcpbTransactionIntentToInternalTI(ctx, &sdcpb.TransactionIntent{
		Intent:       "intent1",
		Priority:     10,
		NonRevertive: true,
		Update: []*sdcpb.Update{{
			Path:  &sdcpb.Path{},
			Value: &sdcpb.TypedValue{Value: &sdcpb.TypedValue_JsonIetfVal{JsonIetfVal: intentPayload}},
		}},
	})
	if err != nil {
		t.Fatalf("SdcpbTransactionIntentToInternalTI: %v", err)
	}

	respChan := make(chan *gnmiapi.SubscribeResponse)
	target := &streamSyncTestTarget{
		respChan: respChan,
		errChan:  make(chan error, 1),
	}
	ss := targetgnmi.NewStreamSync(ctx, target, &config.SyncProtocol{
		Name:  "on-change",
		Paths: []string{"/"},
		Mode:  "on-change",
	}, ds, scb, vpf)
	if err := ss.Start(); err != nil {
		t.Fatalf("StreamSync.Start: %v", err)
	}
	defer func() {
		if err := ss.Stop(); err != nil {
			t.Errorf("StreamSync.Stop: %v", err)
		}
	}()

	time.Sleep(50 * time.Millisecond)

	if _, err := ds.TransactionSet(ctx, "tx-intent1", []*types.TransactionIntent{intent}, nil, time.Minute, false); err != nil {
		t.Fatalf("TransactionSet: %v", err)
	}
	if err := ds.TransactionConfirm(ctx, "tx-intent1"); err != nil {
		t.Fatalf("TransactionConfirm: %v", err)
	}

	respChan <- streamInterfaceDescriptionNotif("ethernet-1/2", "sibling-2")
	respChan <- streamInterfaceDescriptionNotif("ethernet-1/3", "sibling-3")
	respChan <- streamInterfaceDescriptionNotif(ifName, deviceDrift)
	respChan <- streamSyncResponse()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		ds.syncTreeMutex.RLock()
		le := ds.runningLeafEntryLocked(&sdcpb.Path{Elem: []*sdcpb.PathElem{
			sdcpb.NewPathElem("interface", map[string]string{"name": ifName}),
			sdcpb.NewPathElem("description", nil),
		}})
		got := ""
		if le != nil {
			got = le.Value().GetStringVal()
		}
		ds.syncTreeMutex.RUnlock()
		if got == deviceDrift {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	runningInterfaceDescription(t, ds, ifName, deviceDrift)

	events := collectWatchDeviationsBatch(t, ds)
	found := false
	for _, ev := range events {
		if ev.GetEvent() == sdcpb.DeviationEvent_UPDATE &&
			ev.GetReason() == sdcpb.DeviationReason_NOT_APPLIED &&
			ev.GetPath().ToXPath(false) == xpathDesc {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected NOT_APPLIED at %s, got %v", xpathDesc, events)
	}
}