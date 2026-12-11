package types

import (
	"context"

	"github.com/sdcio/data-server/pkg/tree"
	"github.com/sdcio/data-server/pkg/tree/importer"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

type RunningStore interface {
	ApplyToRunning(ctx context.Context, deletes []*sdcpb.Path, importer importer.ImportConfigAdapter) error
	NewEmptyTree(ctx context.Context) (*tree.RootEntry, error)
	// RetryDriftRevert re-runs a drift revert left unfinished by an earlier sync and is a
	// no-op otherwise. Sync producers call it when they skip ApplyToRunning because they
	// observed no change.
	RetryDriftRevert(ctx context.Context) error
}
