package datastore

import (
	"context"
	"errors"
	"fmt"

	"github.com/sdcio/data-server/pkg/tree"
	"github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/ops"
	"github.com/sdcio/data-server/pkg/utils"
	"github.com/sdcio/logger"
	"github.com/sdcio/sdc-protos/tree_persist"
)

// commitRunning finishes insertion on newSyncTree, exports its running intent,
// persists it through the running persister, and swaps newSyncTree in as the
// live syncTree. The caller holds runningWriteMutex and builds newSyncTree as a
// copy of syncTree. The persist runs without syncTreeMutex, which is taken only
// for the swap, so published syncTrees are immutable and a failure leaves
// syncTree unchanged.
func (d *Datastore) commitRunning(ctx context.Context, newSyncTree *tree.RootEntry) error {
	log := logger.FromContext(ctx)

	if err := newSyncTree.FinishInsertionPhase(ctx); err != nil {
		return err
	}

	newRunningIntent, err := ops.TreeExport(newSyncTree.Entry, consts.RunningIntentName, consts.RunningValuesPrio, false)
	switch {
	case errors.Is(err, ops.ErrorIntentNotPresent):
		// running was emptied entirely; store the empty intent so the old content is not kept
		newRunningIntent = &tree_persist.Intent{IntentName: consts.RunningIntentName, Priority: consts.RunningValuesPrio}
	case err != nil:
		return err
	}

	if log := log.V(logger.VTrace); log.Enabled() {
		log.Info("writeback synctree", "content", utils.ProtoJSON(newRunningIntent))
	}

	if err := d.cacheClient.RunningModify(ctx, newRunningIntent); err != nil {
		return fmt.Errorf("failed updating the running store for %s: %w", d.Name(), err)
	}

	d.syncTreeMutex.Lock()
	d.syncTree = newSyncTree
	d.syncTreeMutex.Unlock()
	return nil
}
