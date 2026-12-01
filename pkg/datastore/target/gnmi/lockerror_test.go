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

package gnmi

import (
	"errors"
	"fmt"
	"testing"

	targetTypes "github.com/sdcio/data-server/pkg/datastore/target/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestClassifySetError(t *testing.T) {
	srosLocked := status.Error(codes.FailedPrecondition,
		"MINOR: MGMT_CORE #2052: Exclusive datastore access unavailable - NETCONF has exclusive lock on configuration")

	cases := map[string]struct {
		err        error
		wantLocked bool
	}{
		"nil":                                {err: nil},
		"non-status error":                   {err: errors.New("boom")},
		"SR OS exclusive lock":               {err: srosLocked, wantLocked: true},
		"wrapped SR OS exclusive lock":       {err: fmt.Errorf("target set: %w", srosLocked), wantLocked: true},
		"aborted":                            {err: status.Error(codes.Aborted, "commit in progress"), wantLocked: true},
		"other failed precondition":          {err: status.Error(codes.FailedPrecondition, "MINOR: MGMT_CORE #224: configure service vprn \"x\" - customer missing")},
		"unavailable is a transport problem": {err: status.Error(codes.Unavailable, "connection refused")},
		"invalid argument is a spec problem": {err: status.Error(codes.InvalidArgument, "bad path")},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := classifySetError(tc.err)
			if tc.err == nil {
				if got != nil {
					t.Fatalf("classifySetError(nil) = %v, want nil", got)
				}
				return
			}
			if !errors.Is(got, tc.err) {
				t.Errorf("classifySetError(%v) = %v, want it to wrap the original error", tc.err, got)
			}
			if isLocked := errors.Is(got, targetTypes.ErrDeviceLocked); isLocked != tc.wantLocked {
				t.Errorf("errors.Is(ErrDeviceLocked) = %t, want %t (err %v)", isLocked, tc.wantLocked, got)
			}
		})
	}
}
