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

// FailIntents marks every intent in failed FAILED with its reasons and every
// other intent ABORTED with abortReason; the transaction is FAILED.
func (r *TransactionResult) FailIntents(failed map[string][]string, abortReason string) {
	r.Status = TransactionStatusFailed
	for name, ir := range r.Intents {
		if reasons, ok := failed[name]; ok {
			ir.Status = TransactionIntentStatusFailed
			ir.Errors = reasons
			continue
		}
		ir.Status = TransactionIntentStatusAborted
		ir.Errors = []string{abortReason}
	}
}

// FailConversion marks every intent in rejected FAILED with its reason and
// every other intent ABORTED naming the rejected intents; the transaction is
// FAILED. It is for intents that cannot be handed to the Datastore.
func (r *TransactionResult) FailConversion(rejected map[string]string) {
	failed := make(map[string][]string, len(rejected))
	for name, msg := range rejected {
		failed[name] = []string{msg}
	}
	r.FailIntents(failed, fmt.Sprintf("aborted: invalid intent(s) %s", QuoteNames(slices.Sorted(maps.Keys(rejected)))))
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

// QuoteNames renders names quoted and comma-separated, in the given order.
func QuoteNames(names []string) string {
	quoted := make([]string, 0, len(names))
	for _, n := range names {
		quoted = append(quoted, fmt.Sprintf("%q", n))
	}
	return strings.Join(quoted, ", ")
}
