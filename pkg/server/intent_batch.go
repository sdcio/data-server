package server

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/sdcio/data-server/pkg/datastore"
	"github.com/sdcio/data-server/pkg/datastore/types"
	"github.com/sdcio/data-server/pkg/tree/consts"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"google.golang.org/protobuf/proto"
)

// intentBatch is the intents of a transaction set request in datastore form.
// It owns the mapping between the client's intent names and the owner names
// the datastore reports under: the running intent is known to the datastore
// as consts.RevertRunningName, the replace intent as consts.ReplaceIntentName.
type intentBatch struct {
	intents []*types.TransactionIntent
	replace *types.TransactionIntent
	// runningName is the client's name for the running intent; nil without one.
	runningName *string
}

// checkIntentNames rejects intents whose outcomes cannot be told apart: an
// intent with a reserved name, two intents with the same name, or more than
// one running intent, since the datastore knows every running intent as
// consts.RevertRunningName.
func checkIntentNames(intents []*sdcpb.TransactionIntent) error {
	seen := make(map[string]struct{}, len(intents))
	var running []string
	for _, intent := range intents {
		name := intent.GetIntent()
		if slices.Contains(reservedIntentNames, name) {
			return fmt.Errorf("reserved intent name %q", name)
		}
		if _, dup := seen[name]; dup {
			return fmt.Errorf("duplicate intent name %q", name)
		}
		seen[name] = struct{}{}
		if isRunningIntent(intent) {
			running = append(running, name)
		}
	}
	if len(running) > 1 {
		return fmt.Errorf("more than one running intent: %q", running)
	}
	return nil
}

// isRunningIntent reports whether intent is the running intent, selected by
// name consts.RunningIntentName or priority consts.RunningValuesPrio.
func isRunningIntent(intent *sdcpb.TransactionIntent) bool {
	return intent.GetPriority() == consts.RunningValuesPrio || intent.GetIntent() == consts.RunningIntentName
}

// reservedIntentNames are owner names the datastore uses internally; a client
// intent with one of them would be confused with that owner. The running
// intent name is not reserved: it selects the running intent.
var reservedIntentNames = []string{
	consts.DefaultsIntentName,
	consts.RevertRunningName,
	consts.ReplaceIntentName,
	consts.UnattributedOwnerName,
}

// newIntentBatch converts every intent of req, including the replace intent;
// req is not modified. An intent with a priority above consts.UserSettableMax
// or content that does not convert against the schema is rejected with that
// reason; all intents are checked, and if any is rejected the FAILED outcome
// is returned instead of the batch. The running intent keeps only its explicit
// deletes. Intent names must have passed checkIntentNames.
func newIntentBatch(ctx context.Context, ds *datastore.Datastore, req *sdcpb.TransactionSetRequest) (*intentBatch, *types.TransactionResult) {
	b := &intentBatch{intents: make([]*types.TransactionIntent, 0, len(req.GetIntents()))}
	names := make([]string, 0, len(req.GetIntents())+1)
	rejected := map[string]string{}

	for _, intent := range req.GetIntents() {
		name := intent.GetIntent()
		names = append(names, name)
		switch {
		case isRunningIntent(intent):
			ti := types.NewTransactionIntent(consts.RevertRunningName, consts.RevertRunningPrio)
			ti.AddExplicitDeletes(intent.GetDeletes())
			b.intents = append(b.intents, ti)
			b.runningName = &name
		case intent.GetPriority() > consts.UserSettableMax:
			rejected[name] = fmt.Sprintf("user settable priority not allowed above %d", consts.UserSettableMax)
		default:
			ti, err := ds.SdcpbTransactionIntentToInternalTI(ctx, intent)
			if err != nil {
				rejected[name] = err.Error()
				continue
			}
			b.intents = append(b.intents, ti)
		}
	}

	if req.GetReplaceIntent() != nil {
		replace := proto.Clone(req.GetReplaceIntent()).(*sdcpb.TransactionIntent)
		replace.Priority = consts.ReplaceValuesPrio
		replace.Intent = consts.ReplaceIntentName
		names = append(names, consts.ReplaceIntentName)

		ti, err := ds.SdcpbTransactionIntentToInternalTI(ctx, replace)
		if err != nil {
			rejected[consts.ReplaceIntentName] = err.Error()
		}
		b.replace = ti
	}

	if len(rejected) == 0 {
		return b, nil
	}
	return nil, conversionFailure(names, rejected)
}

// report keys the outcomes of result by the client's intent names.
func (b *intentBatch) report(result *types.TransactionResult) *types.TransactionResult {
	if ir, ok := result.Intents[consts.RevertRunningName]; ok && b.runningName != nil {
		delete(result.Intents, consts.RevertRunningName)
		result.Intents[*b.runningName] = ir
	}
	return result
}

// conversionFailure is the outcome of a request whose intents in rejected
// cannot be handed to the datastore: those FAILED with their reason, every
// other one of names ABORTED naming the rejected intents.
func conversionFailure(names []string, rejected map[string]string) *types.TransactionResult {
	result := types.NewTransactionResult()
	for _, name := range names {
		result.EnsureIntent(name)
	}
	failed := make(map[string][]string, len(rejected))
	for name, msg := range rejected {
		failed[name] = []string{msg}
	}
	result.FailIntents(failed, fmt.Sprintf("aborted: invalid intent(s) %s", types.QuoteNames(slices.Sorted(maps.Keys(rejected)))))
	return result
}
