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

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/sdcio/data-server/mocks/mockcacheclient"
	"github.com/sdcio/data-server/pkg/config"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/utils"
	"github.com/sdcio/data-server/pkg/utils/testhelper"
	logf "github.com/sdcio/logger"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func gnmiCreateReq(dsName string, profile sdcpb.DeviceProfile, encoding string) *sdcpb.CreateDataStoreRequest {
	req := noopCreateReq(dsName, "gnmi")
	req.Target.Address = "192.0.2.1"
	req.Target.Port = 57400
	req.Target.DeviceProfile = profile
	req.Target.ProtocolOptions = &sdcpb.Target_GnmiOpts{
		GnmiOpts: &sdcpb.GnmiOptions{Encoding: encoding},
	}
	return req
}

// TestCreateDataStore_RejectsCiscoIOSXRDeviceProfile verifies that a known but
// disabled NOS profile fails at config validation with the same error as YAML load.
func TestCreateDataStore_RejectsCiscoIOSXRDeviceProfile(t *testing.T) {
	s := newTestServer(t)

	_, err := s.CreateDataStore(context.Background(), gnmiCreateReq("ds-cisco", sdcpb.DeviceProfile_DEVICE_PROFILE_CISCO_IOS_XR, "JSON_IETF"))
	if err == nil {
		t.Fatal("expected error for cisco-ios-xr device profile, got nil")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status, got %T: %v", err, err)
	}
	if st.Code() != codes.InvalidArgument {
		t.Errorf("status code = %v, want %v", st.Code(), codes.InvalidArgument)
	}
	if !strings.Contains(st.Message(), "not enabled") {
		t.Errorf("error %q should mention profile not enabled", st.Message())
	}
}

// TestCreateDataStore_SonicProfilePassesConfigValidation verifies sonic enablement
// clears ValidateSetDefaults; connection to the target may still fail afterward.
func TestCreateDataStore_SonicProfilePassesConfigValidation(t *testing.T) {
	s := newTestServer(t)

	_, err := s.CreateDataStore(context.Background(), gnmiCreateReq("ds-sonic", sdcpb.DeviceProfile_DEVICE_PROFILE_SONIC, "JSON_IETF"))
	if err == nil {
		return
	}
	if strings.Contains(err.Error(), "invalid datastore config") && strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("sonic profile should be enabled at config boundary, got: %v", err)
	}
	st, ok := status.FromError(err)
	if ok && st.Code() == codes.InvalidArgument && strings.Contains(st.Message(), "not enabled") {
		t.Fatalf("sonic profile should be enabled at config boundary, got: %v", err)
	}
}

// newTestServer builds the minimal Server needed to call CreateDataStore.
// It wires a real in-memory schema client and a mock cache client that
// reports the cache instance as already existing (so no blocking InstanceCreate
// loop is triggered).
func newTestServer(t *testing.T) *Server {
	t.Helper()
	ctrl := gomock.NewController(t)

	sc, _, err := testhelper.InitSDCIOSchema()
	if err != nil {
		t.Fatalf("InitSDCIOSchema: %v", err)
	}

	mockCC := mockcacheclient.NewMockClient(ctrl)
	// Report the cache instance as already existing so initCache returns immediately.
	mockCC.EXPECT().
		InstanceExists(gomock.Any(), gomock.Any()).
		Return(true).
		AnyTimes()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	return &Server{
		datastores:     NewDatastoreMap(),
		schemaClient:   sc,
		schemaRegistry: schemaClient.NewRegistry(sc),
		cacheClient:    mockCC,
		ctx:            ctx,
		config: &config.Config{
			Validation: config.NewValidationConfig(),
			Deviation:  &config.DeviationConfig{},
		},
	}
}

// Runs the RPC against a logger set up like the one in main.go, at trace level
func TestCreateDataStore_DoesNotLogCredentials(t *testing.T) {
	s := newTestServer(t)

	buf := &bytes.Buffer{}
	slogOpts := &slog.HandlerOptions{
		Level: slog.Level(-logf.VTrace),
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			return utils.RedactAttr(groups, logf.ReplaceAttr(groups, a))
		},
	}
	ctx := logf.IntoContext(context.Background(), logr.FromSlogHandler(slog.NewJSONHandler(buf, slogOpts)))

	req := noopCreateReq("ds-creds", "noop")
	req.Target.Credentials = &sdcpb.Credentials{
		Username: "admin",
		Password: "s3cr3t",
		Token:    "t0k3n",
	}

	if _, err := s.CreateDataStore(ctx, req); err != nil {
		t.Fatalf("CreateDataStore: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "creating datastore") {
		t.Fatalf("the datastore creation was not logged at all: %s", out)
	}
	for _, secret := range []string{"s3cr3t", "t0k3n"} {
		if strings.Contains(out, secret) {
			t.Errorf("%q leaked into the log: %s", secret, out)
		}
	}
	if !strings.Contains(out, "admin") {
		t.Errorf("the username should still be logged: %s", out)
	}
	if !strings.Contains(out, utils.Redacted) {
		t.Errorf("expected the redacted placeholder in %s", out)
	}
}

// noopCreateReq builds a minimal CreateDataStoreRequest with the given SBI type.
func noopCreateReq(dsName, sbiType string) *sdcpb.CreateDataStoreRequest {
	return &sdcpb.CreateDataStoreRequest{
		DatastoreName: dsName,
		Target: &sdcpb.Target{
			Type: sbiType,
		},
		// Empty but non-nil Sync prevents a nil-pointer in the connectSBI goroutine.
		Sync: &sdcpb.Sync{},
		Schema: &sdcpb.Schema{
			Name:    "testschema",
			Vendor:  "sdcio",
			Version: "v0.0.0",
		},
	}
}

// TestCreateDataStore_RejectsUnknownType verifies that an unrecognised SBI type
// returns an error whose message contains "unknown targetconnection protocol type"
// (no typo).
func TestCreateDataStore_RejectsUnknownType(t *testing.T) {
	s := &Server{
		datastores: NewDatastoreMap(),
		config: &config.Config{
			Validation: config.NewValidationConfig(),
			Deviation:  &config.DeviationConfig{},
		},
	}

	_, err := s.CreateDataStore(context.Background(), noopCreateReq("ds1", "notaprotocol"))
	if err == nil {
		t.Fatal("expected error for unknown type, got nil")
	}
	const want = "unknown targetconnection protocol type"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q should contain %q", err.Error(), want)
	}
}

// TestCreateDataStore_AcceptsNoopType verifies that sbi.type = "noop" creates the
// datastore without error.
func TestCreateDataStore_AcceptsNoopType(t *testing.T) {
	s := newTestServer(t)

	_, err := s.CreateDataStore(context.Background(), noopCreateReq("ds-noop", "noop"))
	if err != nil {
		t.Fatalf("expected no error for noop type, got: %v", err)
	}
}

// TestCreateDataStore_NoopType_WithFullConnectionProfile verifies that supplying a
// fully-populated connection profile (address, port, TLS, credentials) alongside
// sbi.type = "noop" does not cause an error.
func TestCreateDataStore_NoopType_WithFullConnectionProfile(t *testing.T) {
	s := newTestServer(t)

	req := noopCreateReq("ds-noop-full", "noop")
	req.Target.Address = "192.0.2.1"
	req.Target.Port = 830
	req.Target.Tls = &sdcpb.TLS{
		Ca:         "ca-cert",
		Cert:       "client-cert",
		Key:        "client-key",
		SkipVerify: true,
	}
	req.Target.Credentials = &sdcpb.Credentials{
		Username: "admin",
		Password: "secret",
	}

	_, err := s.CreateDataStore(context.Background(), req)
	if err != nil {
		t.Fatalf("expected no error for noop type with full profile, got: %v", err)
	}
}

// TestCreateDataStore_EmptyType_ReturnsInvalidArgument verifies that omitting
// sbi.type (empty string) returns a gRPC codes.InvalidArgument error rather
// than silently creating a noop datastore.
func TestCreateDataStore_EmptyType_ReturnsInvalidArgument(t *testing.T) {
	s := &Server{
		datastores: NewDatastoreMap(),
		config: &config.Config{
			Validation: config.NewValidationConfig(),
			Deviation:  &config.DeviationConfig{},
		},
	}

	_, err := s.CreateDataStore(context.Background(), noopCreateReq("ds-empty", ""))
	if err == nil {
		t.Fatal("expected error for empty SBI type, got nil")
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected a gRPC status error, got %T: %v", err, err)
	}
	if st.Code() != codes.InvalidArgument {
		t.Errorf("status code = %v, want %v", st.Code(), codes.InvalidArgument)
	}
}

// TestCreateDataStore_NoopType_WithSyncConfig_Succeeds verifies that a noop
// datastore accepts a populated sync config without error.  The noop target
// silently discards all sync entries, so they must not cause a rejection.
func TestCreateDataStore_NoopType_WithSyncConfig_Succeeds(t *testing.T) {
	s := newTestServer(t)

	req := noopCreateReq("ds-noop-sync", "noop")
	req.Sync = &sdcpb.Sync{
		Config: []*sdcpb.SyncConfig{
			{
				Name:   "sync-all",
				Target: &sdcpb.Target{Type: "gnmi"},
				Path:   []string{"/"},
				Mode:   sdcpb.SyncMode_SM_ON_CHANGE,
			},
		},
	}

	_, err := s.CreateDataStore(context.Background(), req)
	if err != nil {
		t.Fatalf("expected no error for noop type with sync config, got: %v", err)
	}
}

func TestDeleteDataStore_DoesNotBlockOtherDatastoresAndSerializesSameName(t *testing.T) {
	s := newTestServer(t)
	mockCC := s.cacheClient.(*mockcacheclient.MockClient)
	ctx := context.Background()

	for _, name := range []string{"victim", "other"} {
		if _, err := s.CreateDataStore(ctx, noopCreateReq(name, "noop")); err != nil {
			t.Fatalf("CreateDataStore(%s): %v", name, err)
		}
	}

	deleting := make(chan struct{})
	release := make(chan struct{})
	mockCC.EXPECT().
		InstanceDelete(gomock.Any(), "victim").
		DoAndReturn(func(context.Context, string) error {
			close(deleting)
			<-release
			return nil
		})
	mockCC.EXPECT().InstanceDelete(gomock.Any(), "third").Return(nil)

	delErr := make(chan error, 1)
	go func() {
		_, err := s.DeleteDataStore(ctx, &sdcpb.DeleteDataStoreRequest{Name: "victim"})
		delErr <- err
	}()
	select {
	case <-deleting:
	case <-time.After(5 * time.Second):
		t.Fatal("InstanceDelete was not called")
	}

	// Unrelated datastores remain accessible while victim's delete is stuck in cache I/O.
	otherDone := make(chan error, 1)
	go func() {
		if _, err := s.datastores.GetDataStore("other"); err != nil {
			otherDone <- err
			return
		}
		if _, err := s.CreateDataStore(ctx, noopCreateReq("third", "noop")); err != nil {
			otherDone <- err
			return
		}
		_, err := s.DeleteDataStore(ctx, &sdcpb.DeleteDataStoreRequest{Name: "third"})
		otherDone <- err
	}()
	select {
	case err := <-otherDone:
		if err != nil {
			t.Fatalf("operations on unrelated datastores failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("unrelated datastore operations blocked on in-flight delete")
	}

	// Recreating the deleting datastore waits for the delete and respects ctx cancellation.
	shortCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := s.CreateDataStore(shortCtx, noopCreateReq("victim", "noop")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CreateDataStore during delete got %v, want %v", err, context.DeadlineExceeded)
	}

	recreateErr := make(chan error, 1)
	go func() {
		_, err := s.CreateDataStore(ctx, noopCreateReq("victim", "noop"))
		recreateErr <- err
	}()
	close(release)

	for what, ch := range map[string]chan error{"DeleteDataStore": delErr, "CreateDataStore": recreateErr} {
		select {
		case err := <-ch:
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not finish after release", what)
		}
	}
	if _, err := s.datastores.GetDataStore("victim"); err != nil {
		t.Fatalf("victim not present after recreate: %v", err)
	}
}

func TestDeleteDataStore_RestoresEntryOnFailureSoRetrySucceeds(t *testing.T) {
	s := newTestServer(t)
	mockCC := s.cacheClient.(*mockcacheclient.MockClient)
	ctx := context.Background()

	if _, err := s.CreateDataStore(ctx, noopCreateReq("ds-retry", "noop")); err != nil {
		t.Fatalf("CreateDataStore: %v", err)
	}

	wantErr := fmt.Errorf("transient delete failure")
	gomock.InOrder(
		mockCC.EXPECT().InstanceDelete(gomock.Any(), "ds-retry").Return(wantErr),
		mockCC.EXPECT().InstanceDelete(gomock.Any(), "ds-retry").Return(nil),
	)

	if _, err := s.DeleteDataStore(ctx, &sdcpb.DeleteDataStoreRequest{Name: "ds-retry"}); !errors.Is(err, wantErr) {
		t.Fatalf("first DeleteDataStore got %v, want %v", err, wantErr)
	}
	if _, err := s.datastores.GetDataStore("ds-retry"); err != nil {
		t.Fatalf("datastore should remain registered after failed delete: %v", err)
	}

	if _, err := s.DeleteDataStore(ctx, &sdcpb.DeleteDataStoreRequest{Name: "ds-retry"}); err != nil {
		t.Fatalf("retry DeleteDataStore failed: %v", err)
	}
	if _, err := s.datastores.GetDataStore("ds-retry"); !errors.Is(err, errUnknownDatastore) {
		t.Fatalf("GetDataStore after delete got %v, want %v", err, errUnknownDatastore)
	}
}
