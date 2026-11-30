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

package types

import (
	"errors"
	"fmt"

	targettypes "github.com/sdcio/data-server/pkg/datastore/target/types"
)

// ErrCapabilitiesChanged marks an rpc-error with severity error, error-tag
// resource-denied, and error-app-tag capabilities-changed: the device rejects
// RPCs on the current session because its capability set changed after hello.
var ErrCapabilitiesChanged = errors.New("device capabilities changed")

// ErrLockHeld marks a lock rpc-error carrying error-info/session-id: another
// NETCONF session or non-NETCONF management entity holds the target lock.
// It wraps targettypes.ErrDeviceLocked so callers outside the NETCONF package
// can classify it.
var ErrLockHeld = fmt.Errorf("%w: held by another entity", targettypes.ErrDeviceLocked)

// ErrLockHeldBySelf marks a lock rpc-error whose error-info/session-id is this
// session's own id: the session already holds the lock, which only happens
// after an earlier unlock was lost. Waiting never resolves it.
var ErrLockHeldBySelf = errors.New("datastore lock already held by this session")
