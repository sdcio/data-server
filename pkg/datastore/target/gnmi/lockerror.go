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
	"fmt"
	"strings"

	targetTypes "github.com/sdcio/data-server/pkg/datastore/target/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// srosExclusiveLockMsg is how SR OS rejects a gNMI Set while another
// management session (NETCONF, MD-CLI) holds the exclusive datastore lock.
const srosExclusiveLockMsg = "exclusive datastore access unavailable"

// classifySetError wraps err in targetTypes.ErrDeviceLocked when the device
// rejected the Set because another entity holds its datastore lock, currently
// the SR OS exclusive-lock FailedPrecondition. Such a Set applied nothing and
// is safe to repeat. Other errors, including Aborted, are returned unchanged:
// gNMI uses Aborted for any failed Set, validation errors included.
func classifySetError(err error) error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err)
	if !ok {
		return err
	}
	if st.Code() == codes.FailedPrecondition && strings.Contains(strings.ToLower(st.Message()), srosExclusiveLockMsg) {
		return fmt.Errorf("%w: %w", targetTypes.ErrDeviceLocked, err)
	}
	return err
}
