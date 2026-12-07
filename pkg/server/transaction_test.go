package server

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sdcio/data-server/pkg/datastore"
	nctypes "github.com/sdcio/data-server/pkg/datastore/target/netconf/types"
	targettypes "github.com/sdcio/data-server/pkg/datastore/target/types"
	"github.com/sdcio/data-server/pkg/datastore/types"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestTransactionResultToProto(t *testing.T) {
	result := &types.TransactionResult{
		Status: types.TransactionStatusFailed,
		Intents: map[string]*types.TransactionIntentResult{
			"bad":   {Status: types.TransactionIntentStatusFailed, Errors: []string{"pattern violation"}, Warnings: []string{"w1"}},
			"clean": {Status: types.TransactionIntentStatusAborted, Errors: []string{"aborted"}},
			"ok":    {Status: types.TransactionIntentStatusSuccess},
		},
		Update:   []*sdcpb.Update{{Path: &sdcpb.Path{}}},
		Delete:   []*sdcpb.Path{{}},
		Warnings: []string{"global"},
	}

	want := &sdcpb.TransactionSetResponse{
		Status: sdcpb.TransactionStatus_TRANSACTION_STATUS_FAILED,
		Intents: map[string]*sdcpb.TransactionSetResponseIntent{
			"bad":   {Status: sdcpb.TransactionIntentStatus_TRANSACTION_INTENT_STATUS_FAILED, Errors: []string{"pattern violation"}, Warnings: []string{"w1"}},
			"clean": {Status: sdcpb.TransactionIntentStatus_TRANSACTION_INTENT_STATUS_ABORTED, Errors: []string{"aborted"}},
			"ok":    {Status: sdcpb.TransactionIntentStatus_TRANSACTION_INTENT_STATUS_SUCCESS},
		},
		Update:   []*sdcpb.Update{{Path: &sdcpb.Path{}}},
		Delete:   []*sdcpb.Path{{}},
		Warnings: []string{"global"},
	}

	if got := transactionResultToProto(result); !proto.Equal(got, want) {
		t.Errorf("transactionResultToProto() = %v, want %v", got, want)
	}

	success := transactionResultToProto(&types.TransactionResult{Status: types.TransactionStatusSuccess})
	if success.GetStatus() != sdcpb.TransactionStatus_TRANSACTION_STATUS_SUCCESS {
		t.Errorf("status = %v, want SUCCESS", success.GetStatus())
	}
}

func TestTranslateInternalToGrpcError(t *testing.T) {
	cases := map[string]struct {
		err      error
		wantNil  bool
		wantSame bool // returned unchanged (non-status passthrough)
		wantCode codes.Code
	}{
		"nil": {
			err:     nil,
			wantNil: true,
		},
		"datastore locked -> Aborted": {
			err:      datastore.ErrDatastoreLocked,
			wantCode: codes.Aborted,
		},
		"transaction ongoing -> Aborted": {
			err:      types.ErrTransactionOngoing,
			wantCode: codes.Aborted,
		},
		"wrapped device locked -> Aborted": {
			err:      fmt.Errorf("some.datastore: %w", nctypes.ErrLockHeld),
			wantCode: codes.Aborted,
		},
		"not connected -> Unavailable": {
			err:      targettypes.ErrNotConnected,
			wantCode: codes.Unavailable,
		},
		"wrapped not connected -> Unavailable": {
			err:      fmt.Errorf("some.datastore: %w", targettypes.ErrNotConnected),
			wantCode: codes.Unavailable,
		},
		"other error -> passthrough": {
			err:      errors.New("boom"),
			wantSame: true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := translateInternalToGrpcError(tc.err)

			if tc.wantNil {
				if got != nil {
					t.Fatalf("expected nil, got %v", got)
				}
				return
			}

			if tc.wantSame {
				if got != tc.err {
					t.Fatalf("expected passthrough of the same error, got %v", got)
				}
				return
			}

			st, ok := status.FromError(got)
			if !ok {
				t.Fatalf("expected a gRPC status error, got %v", got)
			}
			if st.Code() != tc.wantCode {
				t.Fatalf("expected code %v, got %v (%v)", tc.wantCode, st.Code(), got)
			}
		})
	}
}
