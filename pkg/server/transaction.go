package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sdcio/data-server/pkg/datastore"
	targettypes "github.com/sdcio/data-server/pkg/datastore/target/types"
	"github.com/sdcio/data-server/pkg/datastore/types"
	"github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/utils"
	logf "github.com/sdcio/logger"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

func (s *Server) TransactionSet(ctx context.Context, req *sdcpb.TransactionSetRequest) (*sdcpb.TransactionSetResponse, error) {
	pr, _ := peer.FromContext(ctx)

	log := logf.FromContext(ctx).WithName("TransactionSet")
	log = log.WithName("transaction").WithValues(
		"transaction-id", req.GetTransactionId(),
		"datastore-name", req.GetDatastoreName(),
	)
	ctx = logf.IntoContext(ctx, log)

	log.Info("TransactionSet",
		"transaction-dry-run", req.GetDryRun(),
		"transaction-timeout", req.GetTimeout(),
		"transaction-peer", pr.Addr.String(),
	)

	log.V(logf.VDebug).Info("received request", "raw-request", utils.ProtoJSON(req))

	if req.GetDatastoreName() == "" {
		return nil, status.Error(codes.InvalidArgument, "missing datastore name")
	}

	// load either default timer from global config or use the request provided value as seconds
	var timeout time.Duration
	if req.Timeout == nil {
		timeout = s.config.DefaultTransactionTimeout
	} else {
		if *req.Timeout <= 0 {
			return nil, status.Error(codes.InvalidArgument, "transaction timeout must be greater than 0 seconds")
		}
		timeout = time.Duration(*req.Timeout) * time.Second
	}

	if err := checkIntentNames(req.GetIntents()); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	// retrieve the referenced datastore
	ds, err := s.datastores.GetDataStore(req.DatastoreName)
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}

	c, rejected := convertTransactionIntents(ctx, ds, req)
	if rejected != nil {
		log.Error(nil, "transaction failed before the datastore", "outcome", rejected.String())
		return transactionResultToProto(rejected), nil
	}

	result, err := ds.TransactionSet(ctx, req.GetTransactionId(), c.intents, c.replace, timeout, req.GetDryRun())
	if err != nil {
		return nil, translateInternalToGrpcError(err)
	}
	if ir, ok := result.Intents[consts.RevertRunningName]; ok && c.runningName != nil {
		delete(result.Intents, consts.RevertRunningName)
		result.Intents[*c.runningName] = ir
	}
	return transactionResultToProto(result), nil
}

// checkIntentNames rejects intents whose outcomes cannot be told apart: two
// intents with the same name, or more than one running intent, since the
// datastore knows every running intent as consts.RevertRunningName.
func checkIntentNames(intents []*sdcpb.TransactionIntent) error {
	seen := make(map[string]struct{}, len(intents))
	var running []string
	for _, intent := range intents {
		name := intent.GetIntent()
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

// convertedIntents are the intents of a transaction set request in datastore form.
type convertedIntents struct {
	intents []*types.TransactionIntent
	replace *types.TransactionIntent
	// runningName is the client's name for the running intent, which the
	// datastore knows as consts.RevertRunningName; nil without one.
	runningName *string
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

// convertTransactionIntents converts every intent of req, including the
// replace intent. An intent with a reserved name, a priority above
// consts.UserSettableMax or content that does not convert against the schema
// is rejected with that reason; all intents are checked, and if any is
// rejected the FAILED outcome is returned instead of the converted intents.
// The running intent keeps only its explicit deletes. Intent names must have
// passed checkIntentNames.
func convertTransactionIntents(ctx context.Context, ds *datastore.Datastore, req *sdcpb.TransactionSetRequest) (*convertedIntents, *types.TransactionResult) {
	c := &convertedIntents{intents: make([]*types.TransactionIntent, 0, len(req.GetIntents()))}
	names := make([]string, 0, len(req.GetIntents())+1)
	rejected := map[string]string{}

	for _, intent := range req.GetIntents() {
		name := intent.GetIntent()
		names = append(names, name)
		switch {
		case slices.Contains(reservedIntentNames, name):
			rejected[name] = fmt.Sprintf("reserved intent name %q", name)
		case isRunningIntent(intent):
			ti := types.NewTransactionIntent(consts.RevertRunningName, consts.RevertRunningPrio)
			ti.AddExplicitDeletes(intent.GetDeletes())
			c.intents = append(c.intents, ti)
			c.runningName = &name
		case intent.GetPriority() > consts.UserSettableMax:
			rejected[name] = fmt.Sprintf("user settable priority not allowed above %d", consts.UserSettableMax)
		default:
			ti, err := ds.SdcpbTransactionIntentToInternalTI(ctx, intent)
			if err != nil {
				rejected[name] = err.Error()
				continue
			}
			c.intents = append(c.intents, ti)
		}
	}

	if req.GetReplaceIntent() != nil {
		req.ReplaceIntent.Priority = consts.ReplaceValuesPrio
		req.ReplaceIntent.Intent = consts.ReplaceIntentName
		names = append(names, consts.ReplaceIntentName)

		ti, err := ds.SdcpbTransactionIntentToInternalTI(ctx, req.GetReplaceIntent())
		// a client intent named like the replace intent is already rejected under the same key
		if _, taken := rejected[consts.ReplaceIntentName]; err != nil && !taken {
			rejected[consts.ReplaceIntentName] = err.Error()
		}
		c.replace = ti
	}

	if len(rejected) == 0 {
		return c, nil
	}
	result := types.NewTransactionResult()
	for _, name := range names {
		result.EnsureIntent(name)
	}
	result.FailConversion(rejected)
	return nil, result
}

// transactionResultToProto translates the datastore transaction result into the wire response.
func transactionResultToProto(r *types.TransactionResult) *sdcpb.TransactionSetResponse {
	rsp := &sdcpb.TransactionSetResponse{
		Intents:  make(map[string]*sdcpb.TransactionSetResponseIntent, len(r.Intents)),
		Update:   r.Update,
		Delete:   r.Delete,
		Warnings: r.Warnings,
		Status:   transactionStatusToProto(r.Status),
	}
	for name, ir := range r.Intents {
		rsp.Intents[name] = &sdcpb.TransactionSetResponseIntent{
			Warnings: ir.Warnings,
			Errors:   ir.Errors,
			Status:   transactionIntentStatusToProto(ir.Status),
		}
	}
	return rsp
}

func transactionStatusToProto(s types.TransactionStatus) sdcpb.TransactionStatus {
	switch s {
	case types.TransactionStatusSuccess:
		return sdcpb.TransactionStatus_TRANSACTION_STATUS_SUCCESS
	case types.TransactionStatusFailed:
		return sdcpb.TransactionStatus_TRANSACTION_STATUS_FAILED
	default:
		return sdcpb.TransactionStatus_TRANSACTION_STATUS_UNSPECIFIED
	}
}

func transactionIntentStatusToProto(s types.TransactionIntentStatus) sdcpb.TransactionIntentStatus {
	switch s {
	case types.TransactionIntentStatusSuccess:
		return sdcpb.TransactionIntentStatus_TRANSACTION_INTENT_STATUS_SUCCESS
	case types.TransactionIntentStatusFailed:
		return sdcpb.TransactionIntentStatus_TRANSACTION_INTENT_STATUS_FAILED
	case types.TransactionIntentStatusAborted:
		return sdcpb.TransactionIntentStatus_TRANSACTION_INTENT_STATUS_ABORTED
	default:
		return sdcpb.TransactionIntentStatus_TRANSACTION_INTENT_STATUS_UNSPECIFIED
	}
}

func (s *Server) TransactionConfirm(ctx context.Context, req *sdcpb.TransactionConfirmRequest) (*sdcpb.TransactionConfirmResponse, error) {
	pr, _ := peer.FromContext(ctx)

	log := logf.FromContext(ctx).WithName("TransactionConfirm")
	log = log.WithName("transaction").WithValues(
		"transaction-id", req.GetTransactionId(),
		"datastore-name", req.GetDatastoreName(),
	)
	ctx = logf.IntoContext(ctx, log)

	log.Info("TransactionConfirm",
		"transaction-peer", pr.Addr.String(),
	)

	log.V(logf.VDebug).Info("received request", "raw-request", utils.ProtoJSON(req))

	if req.GetDatastoreName() == "" {
		return nil, status.Error(codes.InvalidArgument, "missing datastore name")
	}

	ds, err := s.datastores.GetDataStore(req.DatastoreName)
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}

	err = ds.TransactionConfirm(ctx, req.TransactionId)
	return nil, translateInternalToGrpcError(err)
}

func (s *Server) TransactionCancel(ctx context.Context, req *sdcpb.TransactionCancelRequest) (*sdcpb.TransactionCancelResponse, error) {
	pr, _ := peer.FromContext(ctx)

	log := logf.FromContext(ctx).WithName("TransactionCancel")
	log = log.WithName("transaction").WithValues(
		"transaction-id", req.GetTransactionId(),
		"datastore-name", req.GetDatastoreName(),
	)
	ctx = logf.IntoContext(ctx, log)

	log.Info("TransactionCancel",
		"transaction-peer", pr.Addr.String(),
	)

	log.V(logf.VDebug).Info("received request", "raw-request", utils.ProtoJSON(req))

	if req.GetDatastoreName() == "" {
		return nil, status.Error(codes.InvalidArgument, "missing datastore name")
	}

	ds, err := s.datastores.GetDataStore(req.DatastoreName)
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	err = ds.TransactionCancel(ctx, req.TransactionId)
	return nil, translateInternalToGrpcError(err)
}

// translateInternalToGrpcError central function to map internal errors to grpc error codes
func translateInternalToGrpcError(err error) error {
	switch {
	case errors.Is(err, datastore.ErrDatastoreLocked), errors.Is(err, types.ErrTransactionOngoing),
		errors.Is(err, targettypes.ErrDeviceLocked):
		return status.Error(codes.Aborted, err.Error())
	case errors.Is(err, targettypes.ErrNotConnected):
		return status.Error(codes.Unavailable, err.Error())
	default:
		return err
	}
}
