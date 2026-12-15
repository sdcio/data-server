package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sdcio/data-server/mocks/mockcacheclient"
	"github.com/sdcio/data-server/pkg/datastore"
	nctypes "github.com/sdcio/data-server/pkg/datastore/target/netconf/types"
	targettypes "github.com/sdcio/data-server/pkg/datastore/target/types"
	"github.com/sdcio/data-server/pkg/datastore/types"
	"github.com/sdcio/data-server/pkg/tree/consts"
	"github.com/sdcio/data-server/pkg/tree/importer"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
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
	statusErr := status.Error(codes.ResourceExhausted, "already a status")
	cases := map[string]struct {
		err      error
		wantNil  bool
		wantSame bool // returned unchanged
		wantCode codes.Code
	}{
		"status error -> passthrough": {
			err:      statusErr,
			wantSame: true,
		},
		"wrapped unknown datastore -> NotFound": {
			err:      fmt.Errorf("%w %s", errUnknownDatastore, "ds"),
			wantCode: codes.NotFound,
		},
		"wrapped transaction not found -> NotFound": {
			err:      fmt.Errorf("%w: transaction id x is invalid", types.ErrTransactionNotFound),
			wantCode: codes.NotFound,
		},
		"wrapped transaction not committed -> FailedPrecondition": {
			err:      fmt.Errorf("%w: transaction x", types.ErrTransactionNotCommitted),
			wantCode: codes.FailedPrecondition,
		},
		"wrapped deadline exceeded -> DeadlineExceeded": {
			err:      fmt.Errorf("waiting: %w", context.DeadlineExceeded),
			wantCode: codes.DeadlineExceeded,
		},
		"canceled -> Canceled": {
			err:      context.Canceled,
			wantCode: codes.Canceled,
		},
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
		"other error -> Internal": {
			err:      errors.New("boom"),
			wantCode: codes.Internal,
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

const testDatastoreName = "tx-ds"

// transactionServer is a Server with one noop datastore whose intended store is
// empty. It records whether the datastore transaction set was entered, which
// always loads the stored intents first.
type transactionServer struct {
	s       *Server
	entered atomic.Bool
}

func newTransactionServer(t *testing.T) *transactionServer {
	t.Helper()
	ts := &transactionServer{s: newTestServer(t)}
	mockCC := ts.s.cacheClient.(*mockcacheclient.MockClient)
	mockCC.EXPECT().
		InstanceIntentGetAll(gomock.Any(), testDatastoreName, gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, _ []string, intentChan chan<- importer.IntentAdapter, errChan chan<- error) {
			ts.entered.Store(true)
			close(intentChan)
			close(errChan)
		}).AnyTimes()
	if _, err := ts.s.CreateDataStore(context.Background(), noopCreateReq(testDatastoreName, "noop")); err != nil {
		t.Fatalf("CreateDataStore: %v", err)
	}
	return ts
}

func (ts *transactionServer) set(t *testing.T, req *sdcpb.TransactionSetRequest) (*sdcpb.TransactionSetResponse, error) {
	t.Helper()
	ctx := peer.NewContext(context.Background(), &peer.Peer{Addr: &net.TCPAddr{}})
	return ts.s.TransactionSet(ctx, req)
}

func transactionRequest(dryRun bool, intents ...*sdcpb.TransactionIntent) *sdcpb.TransactionSetRequest {
	timeout := int32(600)
	return &sdcpb.TransactionSetRequest{
		TransactionId: "tx",
		DatastoreName: testDatastoreName,
		DryRun:        dryRun,
		Timeout:       &timeout,
		Intents:       intents,
	}
}

// jsonIntent is an intent carrying an RFC7951 JSON document at the root.
func jsonIntent(name string, priority int32, doc string) *sdcpb.TransactionIntent {
	return &sdcpb.TransactionIntent{
		Intent:   name,
		Priority: priority,
		Update: []*sdcpb.Update{{
			Path:  &sdcpb.Path{},
			Value: &sdcpb.TypedValue{Value: &sdcpb.TypedValue_JsonVal{JsonVal: []byte(doc)}},
		}},
	}
}

func interfaceIntent(name string, priority int32) *sdcpb.TransactionIntent {
	return jsonIntent(name, priority, `{"interface":[{"name":"ethernet-1/1","description":"`+name+`"}]}`)
}

// runningIntent is an intent with an explicit delete against running of the
// interface the other test intents configure; the path must exist in the tree.
func runningIntent(name string, priority int32) *sdcpb.TransactionIntent {
	return &sdcpb.TransactionIntent{
		Intent:   name,
		Priority: priority,
		Deletes: []*sdcpb.Path{{Elem: []*sdcpb.PathElem{
			{Name: "interface", Key: map[string]string{"name": "ethernet-1/1"}},
		}}},
	}
}

const unconvertibleDoc = `{"no-such-node":"x"}`

func wantIntentStatus(t *testing.T, rsp *sdcpb.TransactionSetResponse, name string, want sdcpb.TransactionIntentStatus, errContains string) {
	t.Helper()
	ir, ok := rsp.GetIntents()[name]
	if !ok {
		t.Fatalf("intent %q missing from the outcome: %v", name, rsp.GetIntents())
	}
	if ir.GetStatus() != want {
		t.Errorf("intent %q status = %v, want %v (errors %q)", name, ir.GetStatus(), want, ir.GetErrors())
	}
	if errContains != "" && !strings.Contains(strings.Join(ir.GetErrors(), "\n"), errContains) {
		t.Errorf("intent %q errors = %q, want one containing %q", name, ir.GetErrors(), errContains)
	}
}

// wantFailedBeforeDatastore checks that the transaction failed with only
// failed reported FAILED (with reason) and aborted ABORTED naming the failed
// intents, without the datastore being entered.
func (ts *transactionServer) wantFailedBeforeDatastore(t *testing.T, rsp *sdcpb.TransactionSetResponse, err error, failed map[string]string, aborted ...string) {
	t.Helper()
	if err != nil {
		t.Fatalf("TransactionSet error = %v, want a response", err)
	}
	if ts.entered.Load() {
		t.Error("the datastore transaction set was invoked")
	}
	if rsp.GetStatus() != sdcpb.TransactionStatus_TRANSACTION_STATUS_FAILED {
		t.Errorf("transaction status = %v, want FAILED", rsp.GetStatus())
	}
	if got, want := len(rsp.GetIntents()), len(failed)+len(aborted); got != want {
		t.Errorf("outcome has %d intents, want %d: %v", got, want, rsp.GetIntents())
	}
	for name, reason := range failed {
		wantIntentStatus(t, rsp, name, sdcpb.TransactionIntentStatus_TRANSACTION_INTENT_STATUS_FAILED, reason)
	}
	for _, name := range aborted {
		for culprit := range failed {
			wantIntentStatus(t, rsp, name, sdcpb.TransactionIntentStatus_TRANSACTION_INTENT_STATUS_ABORTED, `"`+culprit+`"`)
		}
	}
}

func TestTransactionSet_ConversionFailureFailsTheIntentAndAbortsTheOthers(t *testing.T) {
	ts := newTransactionServer(t)

	rsp, err := ts.set(t, transactionRequest(false,
		interfaceIntent("clean", 10),
		jsonIntent("malformed", 20, unconvertibleDoc),
		&sdcpb.TransactionIntent{Intent: "gone", Priority: 30, Delete: true, DeleteIgnoreNoExist: true},
		runningIntent(consts.RunningIntentName, 0),
	))

	ts.wantFailedBeforeDatastore(t, rsp, err, map[string]string{"malformed": "no-such-node"}, "clean", "gone", consts.RunningIntentName)
}

func TestTransactionSet_EveryConversionFailureIsReported(t *testing.T) {
	ts := newTransactionServer(t)

	rsp, err := ts.set(t, transactionRequest(true,
		jsonIntent("malformed-1", 10, unconvertibleDoc),
		jsonIntent("malformed-2", 20, unconvertibleDoc),
		interfaceIntent("clean", 30),
	))

	ts.wantFailedBeforeDatastore(t, rsp, err, map[string]string{"malformed-1": "no-such-node", "malformed-2": "no-such-node"}, "clean")
}

func TestTransactionSet_ReplaceConversionFailureFailsTheReplaceIntent(t *testing.T) {
	ts := newTransactionServer(t)
	req := transactionRequest(false, interfaceIntent("clean", 10))
	req.ReplaceIntent = jsonIntent("", 0, unconvertibleDoc)

	rsp, err := ts.set(t, req)

	ts.wantFailedBeforeDatastore(t, rsp, err, map[string]string{consts.ReplaceIntentName: "no-such-node"}, "clean")
}

func TestTransactionSet_PriorityAboveUserSettableMaxFailsTheIntent(t *testing.T) {
	ts := newTransactionServer(t)

	rsp, err := ts.set(t, transactionRequest(false,
		interfaceIntent("clean", 10),
		interfaceIntent("too-high", consts.UserSettableMax+1),
	))

	ts.wantFailedBeforeDatastore(t, rsp, err, map[string]string{"too-high": "priority not allowed above"}, "clean")
}

func TestTransactionSet_RunningIntentIsReportedUnderTheClientName(t *testing.T) {
	cases := map[string]*sdcpb.TransactionIntent{
		"by name":     runningIntent(consts.RunningIntentName, 0),
		"by priority": runningIntent("revert-running", consts.RunningValuesPrio),
		"unnamed":     runningIntent("", consts.RunningValuesPrio),
	}
	for name, running := range cases {
		t.Run(name+" on success", func(t *testing.T) {
			ts := newTransactionServer(t)

			rsp, err := ts.set(t, transactionRequest(true, running, interfaceIntent("clean", 10)))
			if err != nil {
				t.Fatalf("TransactionSet: %v", err)
			}
			if rsp.GetStatus() != sdcpb.TransactionStatus_TRANSACTION_STATUS_SUCCESS {
				t.Errorf("transaction status = %v, want SUCCESS (%v)", rsp.GetStatus(), rsp.GetIntents())
			}
			if len(rsp.GetIntents()) != 2 {
				t.Errorf("outcome = %v, want exactly %q and \"clean\"", rsp.GetIntents(), running.GetIntent())
			}
			wantIntentStatus(t, rsp, running.GetIntent(), sdcpb.TransactionIntentStatus_TRANSACTION_INTENT_STATUS_SUCCESS, "")
		})

		t.Run(name+" on validation failure", func(t *testing.T) {
			ts := newTransactionServer(t)

			rsp, err := ts.set(t, transactionRequest(true, running, jsonIntent("invalid", 10, `{"interface":[{"name":"ethernet-1/1"}],"patterntest":"hallo zz"}`)))
			if err != nil {
				t.Fatalf("TransactionSet: %v", err)
			}
			if rsp.GetStatus() != sdcpb.TransactionStatus_TRANSACTION_STATUS_FAILED {
				t.Errorf("transaction status = %v, want FAILED", rsp.GetStatus())
			}
			if len(rsp.GetIntents()) != 2 {
				t.Errorf("outcome = %v, want exactly %q and \"invalid\"", rsp.GetIntents(), running.GetIntent())
			}
			wantIntentStatus(t, rsp, "invalid", sdcpb.TransactionIntentStatus_TRANSACTION_INTENT_STATUS_FAILED, "patterntest")
			wantIntentStatus(t, rsp, running.GetIntent(), sdcpb.TransactionIntentStatus_TRANSACTION_INTENT_STATUS_ABORTED, `"invalid"`)
		})

		t.Run(name+" on conversion failure", func(t *testing.T) {
			ts := newTransactionServer(t)

			rsp, err := ts.set(t, transactionRequest(true, running, jsonIntent("malformed", 10, unconvertibleDoc)))

			ts.wantFailedBeforeDatastore(t, rsp, err, map[string]string{"malformed": "no-such-node"}, running.GetIntent())
		})
	}
}

func TestTransactionSet_RequestLevelProblemsAnswerWithAnError(t *testing.T) {
	zero := int32(0)
	type requestCase struct {
		req  func() *sdcpb.TransactionSetRequest
		want codes.Code
	}
	cases := map[string]requestCase{
		"missing datastore name": {
			req: func() *sdcpb.TransactionSetRequest {
				r := transactionRequest(false, interfaceIntent("clean", 10))
				r.DatastoreName = ""
				return r
			},
			want: codes.InvalidArgument,
		},
		"invalid timeout": {
			req: func() *sdcpb.TransactionSetRequest {
				r := transactionRequest(false, interfaceIntent("clean", 10))
				r.Timeout = &zero
				return r
			},
			want: codes.InvalidArgument,
		},
		"duplicate intent name": {
			req: func() *sdcpb.TransactionSetRequest {
				return transactionRequest(false, interfaceIntent("twice", 10), interfaceIntent("twice", 20))
			},
			want: codes.InvalidArgument,
		},
		"running intent named like another intent": {
			req: func() *sdcpb.TransactionSetRequest {
				return transactionRequest(false, interfaceIntent("twice", 10), runningIntent("twice", consts.RunningValuesPrio))
			},
			want: codes.InvalidArgument,
		},
		"two running intents": {
			req: func() *sdcpb.TransactionSetRequest {
				return transactionRequest(false, runningIntent(consts.RunningIntentName, 0), runningIntent("revert-running", consts.RunningValuesPrio))
			},
			want: codes.InvalidArgument,
		},
		"duplicate intent name with a conversion failure": {
			req: func() *sdcpb.TransactionSetRequest {
				return transactionRequest(false, jsonIntent("twice", 10, unconvertibleDoc), interfaceIntent("twice", 20))
			},
			want: codes.InvalidArgument,
		},
		"unknown datastore": {
			req: func() *sdcpb.TransactionSetRequest {
				r := transactionRequest(false, interfaceIntent("clean", 10))
				r.DatastoreName = "no-such-datastore"
				return r
			},
			want: codes.NotFound,
		},
	}
	for _, name := range reservedIntentNames {
		cases["reserved intent name "+name] = requestCase{
			req: func() *sdcpb.TransactionSetRequest {
				return transactionRequest(false, interfaceIntent("clean", 10), interfaceIntent(name, 20))
			},
			want: codes.InvalidArgument,
		}
	}
	cases["reserved name on the running intent"] = requestCase{
		req: func() *sdcpb.TransactionSetRequest {
			return transactionRequest(false, runningIntent(consts.RevertRunningName, consts.RunningValuesPrio))
		},
		want: codes.InvalidArgument,
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ts := newTransactionServer(t)

			rsp, err := ts.set(t, tc.req())
			if got := status.Code(err); got != tc.want {
				t.Fatalf("code = %v (%v), want %v", got, err, tc.want)
			}
			if rsp != nil {
				t.Errorf("response = %v, want none", rsp)
			}
		})
	}

	t.Run("transaction ongoing", func(t *testing.T) {
		ts := newTransactionServer(t)
		// an empty transaction commits without touching device or stores and awaits its confirm
		if _, err := ts.set(t, transactionRequest(false)); err != nil {
			t.Fatalf("first TransactionSet: %v", err)
		}

		rsp, err := ts.set(t, transactionRequest(false, interfaceIntent("clean", 10)))
		if got := status.Code(err); got != codes.Aborted {
			t.Fatalf("code = %v (%v), want %v", got, err, codes.Aborted)
		}
		if rsp != nil {
			t.Errorf("response = %v, want none", rsp)
		}
	})
}
