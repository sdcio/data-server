package server

import (
	"context"
	"errors"
	"fmt"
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

	// retrieve the referenced datastore
	ds, err := s.datastores.GetDataStore(req.DatastoreName)
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}

	// create a list of intents that are contained in the req.
	transactionIntents := make([]*types.TransactionIntent, 0, len(req.GetIntents()))

	// populate the transactionIntents from the req.intents basically transforming from sdcpb to datastore intent format
	for _, intent := range req.GetIntents() {
		var ti *types.TransactionIntent
		switch {
		// if the intent is the running intent, we only allow explicitdeletes to be present.
		case intent.GetPriority() == consts.RunningValuesPrio || intent.GetIntent() == consts.RunningIntentName:
			ti = types.NewTransactionIntent(consts.RevertRunningName, consts.RevertRunningPrio)
			ti.AddExplicitDeletes(intent.GetDeletes())
		case intent.Priority > consts.UserSettableMax:
			return nil, fmt.Errorf("user settable priority not allowed above %d", consts.UserSettableMax)
		default:
			ti, err = ds.SdcpbTransactionIntentToInternalTI(ctx, intent)
			if err != nil {
				return nil, err
			}
		}

		transactionIntents = append(transactionIntents, ti)
	}

	// perform the conversion also for the replace intent
	var replaceIntent *types.TransactionIntent
	if req.GetReplaceIntent() != nil {
		// overwrite replace priority and name with specific value
		req.ReplaceIntent.Priority = consts.ReplaceValuesPrio
		req.ReplaceIntent.Intent = consts.ReplaceIntentName

		replaceIntent, err = ds.SdcpbTransactionIntentToInternalTI(ctx, req.GetReplaceIntent())
		if err != nil {
			return nil, err
		}
	}

	// with the transformed intents call the TransactionSet() on the datastore.
	result, err := ds.TransactionSet(ctx, req.GetTransactionId(), transactionIntents, replaceIntent, timeout, req.GetDryRun())
	if err != nil {
		return nil, translateInternalToGrpcError(err)
	}
	return transactionResultToProto(result), nil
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
