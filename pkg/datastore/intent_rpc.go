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

	"github.com/beevik/etree"

	targettypes "github.com/sdcio/data-server/pkg/datastore/target/types"
	"github.com/sdcio/data-server/pkg/tree"
	"github.com/sdcio/data-server/pkg/tree/api/adapter"
	"github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/importer/proto"
	"github.com/sdcio/data-server/pkg/tree/ops"
	"github.com/sdcio/data-server/pkg/tree/types"
	"github.com/sdcio/data-server/pkg/utils"
	logf "github.com/sdcio/logger"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

var ErrIntentNotFound = errors.New("intent not found")

func (d *Datastore) applyIntent(ctx context.Context, source targettypes.TargetSource) (*sdcpb.SetDataResponse, error) {
	log := logf.FromContext(ctx)
	var err error

	var rsp *sdcpb.SetDataResponse

	// send set request only if there are updates and/or deletes
	if containsChanges, _ := source.ContainsChanges(ctx); !containsChanges {
		return &sdcpb.SetDataResponse{}, nil
	}

	sbi := d.getSBI()
	if sbi == nil {
		return nil, fmt.Errorf("%s: %w", d.config.Name, targettypes.ErrNotConnected)
	}

	rsp, err = sbi.Set(ctx, source)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", d.config.Name, err)
	}
	log.V(logf.VDebug).Info("got SetResponse from SBI", "raw-response", utils.ProtoJSON(rsp))

	return rsp, nil
}

// GetIntent renders a named intent or the running sync tree for northbound export.
// Redaction uses RenderOptsNorthbound with the live sensitive path index (all
// intents' path markers) and schema-based sensitivity; running has no own markers.
func (d *Datastore) GetIntent(ctx context.Context, opts GetIntentOpts) (GetIntentResponse, error) {
	if opts.IntentName == "" {
		return nil, fmt.Errorf("missing intent name")
	}
	if opts.IntentName == consts.RunningIntentName {
		d.syncTreeMutex.RLock()
		defer d.syncTreeMutex.RUnlock()
		err := d.syncTree.FinishInsertionPhase(ctx)
		if err != nil {
			return nil, err
		}

		result := &adapter.IntentResponseAdapter{
			Entry:           d.syncTree.Entry,
			IntentName:      consts.RunningIntentName,
			Priority:        consts.RunningValuesPrio,
			Orphan:          false,
			NonRevertive:    false,
			ExplicitDeletes: nil,
			RenderOpts:      ops.RenderOptsNorthbound(opts.IncludeSensitive, d.sensitivePathIndex),
		}

		return result, nil
	}

	root, err := tree.NewTreeRoot(ctx, tree.NewTreeContext(d.schemaClient, d.taskPool))
	if err != nil {
		return nil, err
	}

	tp, err := d.cacheClient.IntentGet(ctx, opts.IntentName)
	if err != nil {
		return nil, err
	}
	protoImporter := proto.NewProtoTreeImporter(tp)

	_, err = root.ImportConfig(ctx, nil, protoImporter, types.NewUpdateInsertFlags(), d.taskPool)
	if err != nil {
		return nil, err
	}

	err = root.FinishInsertionPhase(ctx)
	if err != nil {
		return nil, err
	}

	result := &adapter.IntentResponseAdapter{
		Entry:           root.Entry,
		IntentName:      tp.GetIntentName(),
		Priority:        tp.GetPriority(),
		Orphan:          tp.GetOrphan(),
		NonRevertive:    tp.GetNonRevertive(),
		ExplicitDeletes: tp.GetExplicitDeletes(),
		RenderOpts:      ops.RenderOptsNorthbound(opts.IncludeSensitive, d.sensitivePathIndex),
	}
	return result, nil
}

type GetIntentResponse interface {
	GetIntentName() string
	GetPriority() int32
	IsOrphan() bool
	IsNonRevertive() bool
	GetExplicitDeletes() []*sdcpb.Path
	// ToJson returns the Tree contained structure as JSON
	// use e.g. json.MarshalIndent() on the returned struct
	ToJson(ctx context.Context) (any, error)
	// ToJsonIETF returns the Tree contained structure as JSON_IETF
	// use e.g. json.MarshalIndent() on the returned struct
	ToJsonIETF(ctx context.Context) (any, error)
	ToXML(ctx context.Context) (*etree.Document, error)
	ToProtoUpdates(ctx context.Context) ([]*sdcpb.Update, error)
	ToXPath(ctx context.Context) (*sdcpb.PathValues, error)
}
