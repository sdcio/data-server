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

// commitRunning exports newSyncTree's running intent, persists it through the
// running persister, and makes newSyncTree the live syncTree. The caller holds
// syncTreeMutex and builds newSyncTree as a copy of syncTree, so a failure
// leaves syncTree unchanged.
func (d *Datastore) commitRunning(ctx context.Context, newSyncTree *tree.RootEntry) error {
	log := logger.FromContext(ctx)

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
	d.syncTree = newSyncTree
	return nil
}
