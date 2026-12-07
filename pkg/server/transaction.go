package server

import (
	"context"
	"errors"
	"time"

	"github.com/sdcio/data-server/pkg/datastore"
	targettypes "github.com/sdcio/data-server/pkg/datastore/target/types"
	"github.com/sdcio/data-server/pkg/datastore/types"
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
		return nil, translateInternalToGrpcError(err)
	}

	batch, rejected := newIntentBatch(ctx, ds, req)
	if rejected != nil {
		log.Error(nil, "transaction failed before the datastore", "outcome", rejected.String())
		return transactionResultToProto(rejected), nil
	}

	result, err := ds.TransactionSet(ctx, req.GetTransactionId(), batch.intents, batch.replace, timeout, req.GetDryRun())
	if err != nil {
		return nil, translateInternalToGrpcError(err)
	}
	return transactionResultToProto(batch.report(result)), nil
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
		return nil, translateInternalToGrpcError(err)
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
		return nil, translateInternalToGrpcError(err)
	}
	err = ds.TransactionCancel(ctx, req.TransactionId)
	return nil, translateInternalToGrpcError(err)
}

// translateInternalToGrpcError maps an error returned by the datastore layer
// to a gRPC status error. gRPC status errors pass through unchanged; errors
// without a mapping become codes.Internal.
func translateInternalToGrpcError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, errUnknownDatastore), errors.Is(err, types.ErrTransactionNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, datastore.ErrDatastoreLocked), errors.Is(err, types.ErrTransactionOngoing),
		errors.Is(err, targettypes.ErrDeviceLocked):
		return status.Error(codes.Aborted, err.Error())
	case errors.Is(err, types.ErrTransactionNotCommitted):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, targettypes.ErrNotConnected):
		return status.Error(codes.Unavailable, err.Error())
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return status.FromContextError(err).Err()
	default:
		return status.Error(codes.Internal, err.Error())
	}
}
