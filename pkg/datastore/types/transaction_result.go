package types

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

// TransactionStatus is the outcome of a transaction as a whole.
type TransactionStatus int

const (
	TransactionStatusUnspecified TransactionStatus = iota
	// TransactionStatusSuccess means committed and awaiting confirm; on a dry run, would commit.
	TransactionStatusSuccess
	TransactionStatusFailed
)

func (s TransactionStatus) String() string {
	switch s {
	case TransactionStatusSuccess:
		return "SUCCESS"
	case TransactionStatusFailed:
		return "FAILED"
	default:
		return "UNSPECIFIED"
	}
}

// TransactionIntentStatus is the outcome of a single intent of a transaction.
type TransactionIntentStatus int

const (
	TransactionIntentStatusUnspecified TransactionIntentStatus = iota
	// TransactionIntentStatusSuccess means committed; on a dry run, would commit.
	TransactionIntentStatusSuccess
	// TransactionIntentStatusFailed means the intent itself is wrong; a retry of the same content fails again.
	TransactionIntentStatusFailed
	// TransactionIntentStatusAborted means not committed, but a retry may succeed.
	TransactionIntentStatusAborted
)

func (s TransactionIntentStatus) String() string {
	switch s {
	case TransactionIntentStatusSuccess:
		return "SUCCESS"
	case TransactionIntentStatusFailed:
		return "FAILED"
	case TransactionIntentStatusAborted:
		return "ABORTED"
	default:
		return "UNSPECIFIED"
	}
}

// TransactionResult is the Datastore's answer to a transaction: an outcome per
// intent of the request keyed by intent name, a status for the transaction as a
// whole, and the updates and deletes computed for the target. Only intents of
// the request appear. Request-level problems where nothing was attempted are
// returned as errors instead.
type TransactionResult struct {
	Status   TransactionStatus
	Intents  map[string]*TransactionIntentResult
	Update   []*sdcpb.Update
	Delete   []*sdcpb.Path
	Warnings []string
}

// TransactionIntentResult is the outcome of one intent. Errors carry the
// reasons for FAILED and ABORTED; Warnings are the intent's own warnings.
type TransactionIntentResult struct {
	Status   TransactionIntentStatus
	Warnings []string
	Errors   []string
}

func NewTransactionResult() *TransactionResult {
	return &TransactionResult{
		Intents:  map[string]*TransactionIntentResult{},
		Update:   []*sdcpb.Update{},
		Delete:   []*sdcpb.Path{},
		Warnings: []string{},
	}
}

// EnsureIntent returns the outcome entry for name, adding an empty one if absent.
func (r *TransactionResult) EnsureIntent(name string) *TransactionIntentResult {
	ir, ok := r.Intents[name]
	if !ok {
		ir = &TransactionIntentResult{}
		r.Intents[name] = ir
	}
	return ir
}

// Succeed marks the transaction and every intent SUCCESS.
func (r *TransactionResult) Succeed() {
	r.Status = TransactionStatusSuccess
	for _, ir := range r.Intents {
		ir.Status = TransactionIntentStatusSuccess
	}
}

// FailValidation marks every intent that carries errors FAILED and every other
// intent ABORTED; the transaction is FAILED. The abort reason names the failed
// intents and the owners in outside: owners that are not intents of the
// request (stored intents, running, the unattributed placeholder) and have
// validation errors.
func (r *TransactionResult) FailValidation(outside []string) {
	r.Status = TransactionStatusFailed
	var failed []string
	for name, ir := range r.Intents {
		if len(ir.Errors) > 0 {
			failed = append(failed, name)
		}
	}
	slices.Sort(failed)
	outside = slices.Sorted(slices.Values(outside))
	var causes []string
	if len(failed) > 0 {
		causes = append(causes, fmt.Sprintf("on intent(s) %s", quoteJoin(failed)))
	}
	if len(outside) > 0 {
		causes = append(causes, fmt.Sprintf("on %s outside the transaction", quoteJoin(outside)))
	}
	reason := fmt.Sprintf("aborted: validation failed %s", strings.Join(causes, " and "))
	for _, ir := range r.Intents {
		if len(ir.Errors) > 0 {
			ir.Status = TransactionIntentStatusFailed
			continue
		}
		ir.Status = TransactionIntentStatusAborted
		ir.Errors = []string{reason}
	}
}

// FailConversion marks every intent in rejected FAILED with its reason and
// every other intent ABORTED naming the rejected intents; the transaction is
// FAILED. It is for intents that cannot be handed to the Datastore.
func (r *TransactionResult) FailConversion(rejected map[string]string) {
	r.Status = TransactionStatusFailed
	reason := fmt.Sprintf("aborted: invalid intent(s) %s", quoteJoin(slices.Sorted(maps.Keys(rejected))))
	for name, ir := range r.Intents {
		if msg, ok := rejected[name]; ok {
			ir.Status = TransactionIntentStatusFailed
			ir.Errors = []string{msg}
			continue
		}
		ir.Status = TransactionIntentStatusAborted
		ir.Errors = []string{reason}
	}
}

// FailDevice marks every intent FAILED with the device error and the
// transaction FAILED; a device error cannot be attributed to a single intent.
func (r *TransactionResult) FailDevice(err error) {
	r.failAll(TransactionIntentStatusFailed, err.Error())
}

// AbortAfterDeviceSet marks every intent ABORTED with err and the transaction
// FAILED, for a failure to write the stores after the device accepted the set.
func (r *TransactionResult) AbortAfterDeviceSet(err error) {
	r.failAll(TransactionIntentStatusAborted, fmt.Sprintf("aborted: %v", err))
}

func (r *TransactionResult) failAll(status TransactionIntentStatus, reason string) {
	r.Status = TransactionStatusFailed
	for _, ir := range r.Intents {
		ir.Status = status
		ir.Errors = []string{reason}
	}
}

// String renders the transaction status and each intent's status and errors, sorted by intent name.
func (r *TransactionResult) String() string {
	sb := &strings.Builder{}
	sb.WriteString(r.Status.String())
	names := make([]string, 0, len(r.Intents))
	for name := range r.Intents {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		ir := r.Intents[name]
		fmt.Fprintf(sb, "; %q: %s", name, ir.Status)
		if len(ir.Errors) > 0 {
			fmt.Fprintf(sb, " %q", ir.Errors)
		}
	}
	return sb.String()
}

func quoteJoin(names []string) string {
	quoted := make([]string, 0, len(names))
	for _, n := range names {
		quoted = append(quoted, fmt.Sprintf("%q", n))
	}
	return strings.Join(quoted, ", ")
}
