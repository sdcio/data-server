package datastore

import (
	"context"

	"github.com/sdcio/data-server/pkg/cache"
	"github.com/sdcio/data-server/pkg/datastore/types"
	"github.com/sdcio/data-server/pkg/tree/api"
	"github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/importer"
	"github.com/sdcio/data-server/pkg/tree/ops"
	"github.com/sdcio/data-server/pkg/tree/sensitive"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

// northboundSensitivity owns the datastore's Live Sensitive Path Index lifecycle
// and acts as the single northbound redaction gate for GetIntent, BlameConfig,
// WatchDeviations, and TransactionSetResponse updates.
type northboundSensitivity struct {
	index *sensitive.PathIndex
}

func newNorthboundSensitivity() *northboundSensitivity {
	return &northboundSensitivity{index: sensitive.NewPathIndex()}
}

func (s *northboundSensitivity) checker() sensitive.PathChecker {
	if s == nil {
		return nil
	}
	return s.index
}

// Rebuild loads every cached intent's sensitive_paths into the live index once
// at datastore startup, before the first northbound read.
func (s *northboundSensitivity) Rebuild(ctx context.Context, cc cache.BoundIntentReader) error {
	if s == nil || s.index == nil {
		return nil
	}
	return forEachIntent(ctx, cc, []string{consts.RunningIntentName}, func(intent importer.ImportConfigAdapter) error {
		if len(intent.GetSensitivePaths()) > 0 {
			s.index.Set(intent.GetName(), intent.GetSensitivePaths())
		}
		return nil
	})
}

// PathsFor returns a copy of the sensitive path markers last recorded for intentName.
func (s *northboundSensitivity) PathsFor(intentName string) []*sdcpb.Path {
	if s == nil || s.index == nil {
		return nil
	}
	return s.index.PathsFor(intentName)
}

// Set replaces the sensitive path markers contributed by intentName.
func (s *northboundSensitivity) Set(intentName string, paths []*sdcpb.Path) {
	if s == nil || s.index == nil {
		return
	}
	s.index.Set(intentName, paths)
}

// Delete removes all sensitive path markers contributed by intentName.
func (s *northboundSensitivity) Delete(intentName string) {
	if s == nil || s.index == nil {
		return
	}
	s.index.Delete(intentName)
}

// RenderOpts returns northbound tree render options backed by the live sensitive path index.
func (s *northboundSensitivity) RenderOpts(includeSensitive bool) ops.RenderOpts {
	return ops.RenderOptsNorthbound(includeSensitive, s.checker())
}

// RedactTransactionUpdates converts transaction leaf variants into northbound sdcpb.Updates,
// redacting values marked sensitive by either the live index or newIntents in the transaction.
func (s *northboundSensitivity) RedactTransactionUpdates(lvs api.LeafVariantSlice, newIntents map[string]*types.TransactionIntent) []*sdcpb.Update {
	txPaths := sensitive.NewPathIndex()
	for _, intent := range newIntents {
		if !intent.GetDeleteFlag() && len(intent.GetSensitivePaths()) > 0 {
			txPaths.Set(intent.GetName(), intent.GetSensitivePaths())
		}
	}
	render := sensitive.NewRender(false, pathCheckerUnion{s.checker(), txPaths})
	result := make([]*sdcpb.Update, 0, len(lvs))
	for _, lv := range lvs {
		entry := lv.GetEntry()
		result = append(result, &sdcpb.Update{
			Path:  entry.SdcpbPath(),
			Value: render.TypedValue(entry, lv.Value()),
		})
	}
	return result
}

type pathCheckerUnion []sensitive.PathChecker

func (u pathCheckerUnion) Contains(p *sdcpb.Path) bool {
	for _, c := range u {
		if c != nil && c.Contains(p) {
			return true
		}
	}
	return false
}
