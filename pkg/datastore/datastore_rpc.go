// Copyright 2024 Nokia
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package datastore

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"

	sdccache "github.com/sdcio/cache/pkg/cache"
	logf "github.com/sdcio/logger"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"google.golang.org/grpc"

	"github.com/sdcio/data-server/pkg/cache"
	"github.com/sdcio/data-server/pkg/config"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/datastore/target"
	targettypes "github.com/sdcio/data-server/pkg/datastore/target/types"
	"github.com/sdcio/data-server/pkg/datastore/types"
	"github.com/sdcio/data-server/pkg/pool"
	"github.com/sdcio/data-server/pkg/tree"
	"github.com/sdcio/data-server/pkg/tree/ops"
	"github.com/sdcio/data-server/pkg/tree/processors"
	treetypes "github.com/sdcio/data-server/pkg/tree/types"
	tree_persist "github.com/sdcio/sdc-protos/tree_persist"
)

type Datastore struct {
	// datastore config
	config *config.DatastoreConfig

	cacheClient cache.CacheClientBound

	// SBI target of this datastore
	sbiMutex sync.RWMutex
	sbi      target.Target

	// schemaClient holds the pooled schema client until the datastore is
	// deleted or discarded. Stop alone does not release it.
	schemaClient *schemaClient.Handle

	ctx context.Context
	// stop cancel func
	cfn context.CancelFunc

	// keeps track of clients watching deviation updates
	m                *sync.RWMutex
	deviationClients map[sdcpb.DataServer_WatchDeviationsServer]string

	// dmutex serializes Datastore set-path work (TransactionSet/Cancel, the
	// timer-driven transaction rollback and Sync Revert's southbound apply).
	// Request handlers use a fail-fast TryLock and never block; only the
	// auto rollback waits, since it has no caller to report ErrDatastoreLocked to.
	dmutex *sync.Mutex

	// TransactionManager
	transactionManager *types.TransactionManager

	// SyncTree
	syncTree      *tree.RootEntry
	syncTreeMutex *sync.RWMutex

	// sensitivePathIndex is the in-memory reverse index of sensitive paths.
	// It is populated at startup and updated on every intent write or delete.
	sensitivePathIndex *treetypes.SensitivePathIndex

	taskPool *pool.SharedTaskPool
}

// New creates a new datastore, its schema server client and initializes the SBI target
// func New(c *config.DatastoreConfig, schemaServer *config.RemoteSchemaServer) *Datastore {
func New(ctx context.Context, c *config.DatastoreConfig, registry *schemaClient.Registry, cc cache.Client, opts ...grpc.DialOption) (*Datastore, error) {

	ctx, cancel := context.WithCancel(ctx)

	log := logf.FromContext(ctx)
	log = log.WithName("datastore").WithValues(
		"datastore-name", c.Name,
	)
	ctx = logf.IntoContext(ctx, log)

	log.Info("new datastore",
		"target-name", c.Name,
		"schema-vendor", c.Schema.Vendor,
		"schema-version", c.Schema.Version,
		"sbi-type", c.SBI.Type,
		"sbi-address", c.SBI.Address,
		"sbi-port", c.SBI.Port,
	)

	schemaHandle := registry.GetOrCreate(c.Schema)
	tc := tree.NewTreeContext(schemaHandle, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))
	syncTreeRoot, err := tree.NewTreeRoot(ctx, tc)
	if err != nil {
		schemaHandle.Close()
		cancel()
		return nil, err
	}

	ccb := cache.NewCacheClientBound(c.Name, cc)

	ds := &Datastore{
		config:             c,
		schemaClient:       schemaHandle,
		ctx:                ctx,
		cfn:                cancel,
		cacheClient:        ccb,
		m:                  &sync.RWMutex{},
		dmutex:             &sync.Mutex{},
		deviationClients:   make(map[sdcpb.DataServer_WatchDeviationsServer]string),
		syncTree:           syncTreeRoot,
		syncTreeMutex:      &sync.RWMutex{},
		sensitivePathIndex: treetypes.NewSensitivePathIndex(),
		taskPool:           pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)),
	}
	ds.transactionManager = types.NewTransactionManager(NewDatastoreRollbackAdapter(ds), types.WithAutoRollbackLock(ds.dmutex))

	// create cache instance if needed
	// this is a blocking call
	if err := ds.initCache(ctx); err != nil {
		cancel()
		schemaHandle.Close()
		return nil, err
	}

	// populate the sensitive-path index from all existing intents in cache.
	if err := populateSensitivePathIndex(ctx, ds.sensitivePathIndex, ccb); err != nil {
		cancel()
		schemaHandle.Close()
		return nil, fmt.Errorf("failed to populate sensitive path index: %w", err)
	}

	go func() {
		// init sbi, this is a blocking call
		err := ds.connectSBI(ctx, opts...)
		if errors.Is(err, context.Canceled) {
			return
		}
		if err != nil {
			log.Error(err, "failed to create SBI")
			cancel()
			return
		}

		// start deviation goroutine
		ds.DeviationMgr(ctx, c.Deviation)
	}()
	return ds, nil
}

func (d *Datastore) IntentsList(ctx context.Context) ([]string, error) {
	return d.cacheClient.IntentsList(ctx)
}

func (d *Datastore) initCache(ctx context.Context) error {
	log := logf.FromContext(ctx)

	exists := d.cacheClient.InstanceExists(ctx)
	if exists {
		log.V(logf.VDebug).Info("cache already exists")
		return nil
	}
	log.Info("creating cache instance")
	for {
		err := d.cacheClient.InstanceCreate(ctx)
		if err == nil || errors.Is(err, sdccache.ErrorCacheInstanceAlreadyExists) {
			return nil
		}
		log.Error(err, "failed to create cache")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// installSBI publishes sbi onto the datastore unless ctx was cancelled while connecting,
// in which case sbi is closed immediately so Stop cannot miss it.
func (d *Datastore) installSBI(ctx context.Context, sbi target.Target) error {
	if !d.setSBI(ctx, sbi) {
		_ = sbi.Close(ctx)
		return ctx.Err()
	}
	return nil
}

func (d *Datastore) setSBI(ctx context.Context, sbi target.Target) bool {
	d.sbiMutex.Lock()
	defer d.sbiMutex.Unlock()
	if ctx.Err() != nil {
		return false
	}
	d.sbi = sbi
	return true
}

func (d *Datastore) getSBI() target.Target {
	d.sbiMutex.RLock()
	defer d.sbiMutex.RUnlock()
	return d.sbi
}

func (d *Datastore) connectSBI(ctx context.Context, opts ...grpc.DialOption) error {
	log := logf.FromContext(ctx)

	sbi, err := target.New(ctx, d.config.Name, d.config.SBI, d.schemaClient, d, d.config.Sync.Config, d.taskPool, opts...)
	if err == nil {
		return d.installSBI(ctx, sbi)
	}

	log.Error(err, "failed to create DS target")
	ticker := time.NewTicker(d.config.SBI.ConnectRetry)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			sbi, err = target.New(ctx, d.config.Name, d.config.SBI, d.schemaClient, d, d.config.Sync.Config, d.taskPool, opts...)
			if err != nil {
				log.Error(err, "failed to create DS target")
				continue
			}
			return d.installSBI(ctx, sbi)
		}
	}
}

func (d *Datastore) Name() string {
	return d.config.Name
}

func (d *Datastore) Schema() *config.SchemaConfig {
	return d.config.Schema
}

func (d *Datastore) Config() *config.DatastoreConfig {
	return d.config
}

func (d *Datastore) Delete(ctx context.Context) error {
	err := d.cacheClient.InstanceDelete(ctx)
	if err != nil && !errors.Is(err, sdccache.ErrorCacheInstanceNotFound) {
		return err
	}
	d.releaseSchema()
	return nil
}

// Discard stops an unregistered datastore and releases its schema handle.
// It leaves the cache intact, since another datastore may own that name.
func (d *Datastore) Discard(ctx context.Context) error {
	defer d.releaseSchema()
	return d.Stop(ctx)
}

func (d *Datastore) releaseSchema() {
	if d.schemaClient != nil {
		d.schemaClient.Close()
	}
}

func (d *Datastore) ConnectionState() *targettypes.TargetStatus {
	sbi := d.getSBI()
	if sbi == nil {
		return targettypes.NewTargetStatus(sdcpb.TargetStatus_NOT_CONNECTED)
	}
	return sbi.Status()
}

func (d *Datastore) Stop(ctx context.Context) error {
	if d == nil {
		return nil
	}
	d.cfn()
	sbi := d.getSBI()
	if sbi == nil {
		return nil
	}
	err := sbi.Close(ctx)
	if err != nil {
		logf.DefaultLogger.Error(err, "datastore failed to close the target connection", "datastore-name", d.Name())
	}
	return nil
}

func (d *Datastore) BlameConfig(ctx context.Context, includeDefaults, exposeSensitive bool) (*sdcpb.BlameTreeElement, error) {
	log := logf.FromContext(ctx).WithName("BlameConfig")
	ctx = logf.IntoContext(ctx, log)

	// create a new TreeRoot by copying the syncTree
	d.syncTreeMutex.RLock()
	root, err := d.syncTree.DeepCopy(ctx)
	d.syncTreeMutex.RUnlock()
	if err != nil {
		return nil, err
	}
	// load all intents into the tree for blame; sensitive paths come from the index.
	_, err = d.LoadAllButRunningIntents(ctx, root)
	if err != nil {
		return nil, err
	}

	bcp := processors.NewBlameConfigProcessor(&processors.BlameConfigProcessorParams{
		IncludeDefaults: includeDefaults,
		RenderOpts: ops.RenderOpts{
			IncludeSensitive: exposeSensitive,
			SensitivePathSet: d.sensitivePathIndex,
		},
	})
	bte, err := bcp.Run(ctx, root.Entry, d.taskPool)
	if err != nil {
		return nil, err
	}

	// set the root level elements name to the target name
	bte.Name = d.config.Name
	return bte, nil
}

// DatastoreRollbackAdapter implements the types.RollbackInterface and encapsulates the Datastore.
type DatastoreRollbackAdapter struct {
	d *Datastore
}

// NewDatastoreRollbackAdapter constructor for the DatastoreRollbackAdapter.
func NewDatastoreRollbackAdapter(d *Datastore) *DatastoreRollbackAdapter {
	return &DatastoreRollbackAdapter{
		d: d,
	}
}

// TransactionRollback is adapted to the datastore.lowlevelTransactionSet() function
func (dra *DatastoreRollbackAdapter) TransactionRollback(ctx context.Context, transaction *types.Transaction, dryRun bool) error {
	return dra.d.lowlevelTransactionSet(ctx, transaction, newTransactionOutcome(transaction), dryRun)
}

// Assure the types.RollbackInterface is implemented by the DatastoreRollbackAdapter
var _ types.RollbackInterface = &DatastoreRollbackAdapter{}

// populateSensitivePathIndex scans all intents in cache and loads their
// sensitive_paths into s. It is called once during Datastore startup, before
// the first northbound read is served.
func populateSensitivePathIndex(ctx context.Context, s *treetypes.SensitivePathIndex, cc cache.CacheClientBound) error {
	return forEachIntent(ctx, cc, nil, func(intent *tree_persist.Intent) error {
		if len(intent.GetSensitivePaths()) > 0 {
			s.Set(intent.GetIntentName(), intent.GetSensitivePaths())
		}
		return nil
	})
}
