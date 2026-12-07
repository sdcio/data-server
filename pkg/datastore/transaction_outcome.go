package datastore

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sdcio/data-server/pkg/datastore/types"
	"github.com/sdcio/data-server/pkg/tree/consts"
	treetypes "github.com/sdcio/data-server/pkg/tree/types"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

// transactionOutcome builds the outcome of one transaction. Its passes record
// validation findings and run the device set through it and otherwise return
// plain errors; finish classifies the error that ended the transaction by the
// phase it occurred in. Before the commit, an error other than a validation
// failure or a device rejection is a request-level failure. Once a device set
// succeeded or was skipped, the transaction is committing and every such
// error aborts all intents.
type transactionOutcome struct {
	result     *types.TransactionResult
	committing bool
	// classified is set once a validation failure or device rejection decided result.
	classified bool
}

// newTransactionOutcome reports every new intent of transaction, and the
// replace intent if set, under its name.
func newTransactionOutcome(transaction *types.Transaction) *transactionOutcome {
	result := types.NewTransactionResult()
	for name := range transaction.GetNewIntents() {
		result.EnsureIntent(name)
	}
	if transaction.GetReplace() != nil {
		result.EnsureIntent(consts.ReplaceIntentName)
	}
	return &transactionOutcome{result: result}
}

// validated puts the findings of every owner that reported accepts on that
// owner's outcome. Other owners are outside the request and not reported;
// their errors only abort the reported intents, their warnings are dropped.
// If validation found errors, every intent with errors is FAILED, the others
// ABORTED, and ErrValidation is returned.
func (o *transactionOutcome) validated(findings treetypes.ValidationResults, reported func(owner string) bool) error {
	var outside []string
	for owner, ownerFindings := range findings {
		if !reported(owner) {
			if len(ownerFindings.Errors()) > 0 {
				outside = append(outside, owner)
			}
			continue
		}
		ir := o.result.EnsureIntent(owner)
		ir.Warnings = ownerFindings.WarningsString()
		ir.Errors = ownerFindings.ErrorsString()
	}
	if !findings.HasErrors() {
		return nil
	}
	failed := map[string][]string{}
	for name, ir := range o.result.Intents {
		if len(ir.Errors) > 0 {
			failed[name] = ir.Errors
		}
	}
	var causes []string
	if len(failed) > 0 {
		causes = append(causes, fmt.Sprintf("on intent(s) %s", types.QuoteNames(slices.Sorted(maps.Keys(failed)))))
	}
	if len(outside) > 0 {
		causes = append(causes, fmt.Sprintf("on %s outside the transaction", types.QuoteNames(slices.Sorted(slices.Values(outside)))))
	}
	o.result.FailIntents(failed, fmt.Sprintf("aborted: validation failed %s", strings.Join(causes, " and ")))
	o.classified = true
	return ErrValidation
}

// applyToDevice runs set, the device set of a pass, and returns the device's
// warnings; a nil set means the pass has no device change. Afterwards the
// transaction is committing. A device rejection fails every intent, since it
// cannot be attributed to one; a request-level device error is left to finish.
func (o *transactionOutcome) applyToDevice(set func() (*sdcpb.SetDataResponse, error)) ([]string, error) {
	if set == nil {
		o.committing = true
		return nil, nil
	}
	rsp, err := set()
	if err != nil {
		if !isRequestLevelDeviceError(err) {
			o.failAll(types.TransactionIntentStatusFailed, err.Error())
		}
		return nil, err
	}
	o.committing = true
	return rsp.GetWarnings(), nil
}

// finish answers the transaction ended by err. A nil err marks every intent
// SUCCESS. Otherwise err is returned with the FAILED result, or without a
// result for a request-level failure before the commit.
func (o *transactionOutcome) finish(err error) (*types.TransactionResult, error) {
	switch {
	case err == nil:
		o.result.Status = types.TransactionStatusSuccess
		for _, ir := range o.result.Intents {
			ir.Status = types.TransactionIntentStatusSuccess
		}
		return o.result, nil
	case o.classified:
		return o.result, err
	case o.committing:
		o.failAll(types.TransactionIntentStatusAborted, fmt.Sprintf("aborted: %v", err))
		return o.result, err
	default:
		return nil, err
	}
}

func (o *transactionOutcome) failAll(status types.TransactionIntentStatus, reason string) {
	o.result.Status = types.TransactionStatusFailed
	for _, ir := range o.result.Intents {
		ir.Status = status
		ir.Errors = []string{reason}
	}
	o.classified = true
}
