package datastore

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	targettypes "github.com/sdcio/data-server/pkg/datastore/target/types"
	"github.com/sdcio/data-server/pkg/datastore/types"
	"github.com/sdcio/data-server/pkg/tree"
	"github.com/sdcio/data-server/pkg/tree/api"
	"github.com/sdcio/data-server/pkg/tree/api/adapter"
	"github.com/sdcio/data-server/pkg/tree/consts"
	treeproto "github.com/sdcio/data-server/pkg/tree/importer/proto"
	"github.com/sdcio/data-server/pkg/tree/ops"
	"github.com/sdcio/data-server/pkg/tree/ops/validation"
	"github.com/sdcio/data-server/pkg/tree/processors"
	treetypes "github.com/sdcio/data-server/pkg/tree/types"
	"github.com/sdcio/data-server/pkg/utils"
	"github.com/sdcio/logger"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"github.com/sdcio/sdc-protos/tree_persist"
)

var (
	ErrDatastoreLocked   = errors.New("datastore is locked, other action is ongoing")
	ErrValidation        = errors.New("validation error")
	ErrNoIntentsProvided = errors.New("no intents provided")
)

// SdcpbTransactionIntentToInternalTI converts sdcpb.TransactionIntent to types.TransactionIntent
func (d *Datastore) SdcpbTransactionIntentToInternalTI(ctx context.Context, req *sdcpb.TransactionIntent) (*types.TransactionIntent, error) {
	log := logger.FromContext(ctx)
	// create a new TransactionIntent with the given name and priority
	ti := types.NewTransactionIntent(req.GetIntent(), req.GetPriority())

	// setting the provided flags in the TransactionIntent
	if req.GetDelete() {
		ti.SetDeleteFlag()
	}
	if req.GetOrphan() {
		ti.SetDeleteOnlyIntendedFlag()
	}

	if req.GetDeleteIgnoreNoExist() {
		ti.SetDeleteIgnoreNonExisting()
	}
	if req.GetPreviouslyApplied() {
		ti.SetPreviouslyApplied()
	}

	if req.GetNonRevertive() {
		ti.SetNonRevertive()
	}
	if len(req.GetRevertPaths()) > 0 {
		if !req.GetNonRevertive() {
			log.Error(fmt.Errorf("revert paths provided without non-revertive flag set for intent %s", req.GetIntent()), "severity", "WARN")
		} else {
			ti.AddRevertPaths(req.GetRevertPaths()...)
		}
	}
	// convert the sdcpb.updates to tree.UpdateSlice
	Updates, err := treetypes.ExpandAndConvertIntent(ctx, d.schemaClient, req.GetIntent(), req.GetPriority(), req.GetUpdate(), time.Now().Unix())
	if err != nil {
		return nil, err
	}

	// add the intent to the TransactionIntent
	ti.AddUpdates(Updates)

	// add the deletes
	ti.AddExplicitDeletes(req.Deletes)

	return ti, nil
}

// replaceIntent applies the replace intent of transaction, replacing the whole
// device configuration with its content; with dryRun set it only validates.
// Its outcome is recorded in result under consts.ReplaceIntentName. Failures
// follow the contract of lowlevelTransactionSet; on success the outcome stays
// unclassified, since the rest of the transaction decides it.
func (d *Datastore) replaceIntent(ctx context.Context, transaction *types.Transaction, result *types.TransactionResult, dryRun bool) (*types.TransactionResult, error) {
	log := logger.FromContext(ctx).WithValues("transaction-type", "replace")
	ctx = logger.IntoContext(ctx, log)

	// create a new TreeContext
	tc := tree.NewTreeContext(d.schemaClient, d.taskPool)

	// create a new TreeRoot to collect validate and hand to SBI.Set()
	root, err := tree.NewTreeRoot(ctx, tc)
	if err != nil {
		return nil, err
	}

	// store the actual / old running in the transaction
	runningProto, err := d.cacheClient.IntentGet(ctx, consts.RunningIntentName)
	if err != nil {
		return nil, err
	}
	_, err = root.ImportConfig(ctx, nil, treeproto.NewProtoTreeImporter(runningProto), treetypes.NewUpdateInsertFlags(), d.taskPool)
	if err != nil {
		return nil, err
	}

	// creat a InsertFlags struct with the New flag set.
	flagNew := treetypes.NewUpdateInsertFlags()
	flagNew.SetNewFlag()

	// add all the replace transaction updates with the New flag set
	err = root.AddUpdatesRecursive(ctx, transaction.GetReplace().GetUpdates(), flagNew)
	if err != nil {
		return nil, err
	}

	log.V(logger.VDebug).Info("transaction finish tree insertion phase")
	err = root.FinishInsertionPhase(ctx)
	if err != nil {
		return nil, err
	}

	// log the tree in trace level, making it a func call to spare overhead in lower log levels.
	log.V(logger.VTrace).Info("populated tree", "tree", root.String())

	// perform validation
	validationResult, validationStats := validation.Validate(ctx, root.Entry, d.config.Validation, d.taskPool)

	for name := range transaction.GetNewIntents() {
		result.EnsureIntent(name)
	}
	ir := result.EnsureIntent(consts.ReplaceIntentName)
	isReplace := func(owner string) bool { return owner == consts.ReplaceIntentName }
	if err := recordValidation(result, validationResult, isReplace); err != nil {
		return result, err
	}

	log.Info("transaction validation passed", "transaction-id", transaction.GetTransactionId(), "stats", validationStats.String())

	if dryRun {
		return result, nil
	}

	// we use the TargetSourceReplace, that adjustes the tree results in a way
	// that the whole config tree is getting replaced.
	replaceRoot := types.NewTargetSourceReplace(adapter.NewEntryOutputAdapter(root.Entry))

	// apply the resulting config to the device
	dataResp, err := d.applyIntent(ctx, replaceRoot)
	if err != nil {
		if isRequestLevelDeviceError(err) {
			return nil, err
		}
		result.FailDevice(err)
		return result, err
	}
	ir.Warnings = append(ir.Warnings, dataResp.GetWarnings()...)

	log.Info("transaction applied")

	// retrieve the data that is meant to be send southbound (towards the device)
	updates := root.GetHighestPrecedence(true)
	deletes := treetypes.DeleteEntriesList{root}

	// OPTIMISTIC WRITEBACK TO RUNNING / syncTree
	err = d.writeBackSyncTree(ctx, updates, deletes)
	if err != nil {
		err = fmt.Errorf("failed writing back running: %w", err)
		result.AbortAfterDeviceSet(err)
		return result, err
	}

	return result, nil
}

func (d *Datastore) LoadAllButRunningIntents(ctx context.Context, root *tree.RootEntry) ([]string, error) {
	log := logger.FromContext(ctx)
	// Releases the cache producer when returning before all intents are consumed.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	intentNames := []string{}
	intentChan := make(chan *tree_persist.Intent)
	errChan := make(chan error, 1)

	go d.cacheClient.IntentGetAll(ctx, []string{consts.RunningIntentName}, intentChan, errChan)

	for intent := range intentChan {
		log.V(logger.VDebug).Info("adding intent to tree", "intent", intent.GetIntentName())
		log.V(logger.VTrace).Info("adding intent to tree", "intent", intent.GetIntentName(), "content", utils.ProtoJSON(intent))

		intentNames = append(intentNames, intent.GetIntentName())
		protoLoader := treeproto.NewProtoTreeImporter(intent)
		_, err := root.ImportConfig(ctx, nil, protoLoader, treetypes.NewUpdateInsertFlags(), d.taskPool)
		if err != nil {
			return nil, err
		}
	}
	if err, ok := <-errChan; ok {
		return nil, err
	}
	return intentNames, nil
}

// lowlevelTransactionSet applies the new intents of transaction and returns
// result with every intent classified; outcomes already in result are
// classified with them. A validation failure, a device rejection and a failure
// to write the stores after the device set return the FAILED result together
// with the causing error (ErrValidation for validation). An error without a
// result means the transaction produced no outcome, e.g. the target is not
// connected. When the computed updates and deletes are both empty, the device
// set is skipped and the stores are written without a southbound connection.
func (d *Datastore) lowlevelTransactionSet(ctx context.Context, transaction *types.Transaction, result *types.TransactionResult, dryRun bool) (*types.TransactionResult, error) {
	log := logger.FromContext(ctx)
	// create a new TreeRoot
	d.syncTreeMutex.RLock()
	root, err := d.syncTree.DeepCopy(ctx)
	d.syncTreeMutex.RUnlock()
	if err != nil {
		return nil, err
	}

	_, err = d.LoadAllButRunningIntents(ctx, root)
	if err != nil {
		return nil, err
	}

	// create a flags attribute
	flagNew := treetypes.NewUpdateInsertFlags()
	// where the New flag is set
	flagNew.SetNewFlag()
	flagExisting := treetypes.NewUpdateInsertFlags()

	treeContext := root.GetTreeContext()

	// iterate through all the intents
	for _, intent := range transaction.GetNewIntents() {
		// update the TreeContext to reflect the actual owner (intent name)
		lvs := ops.LeafsOfOwner(root.Entry, intent.GetName())

		oldIntentContent := lvs.ToPathAndUpdateSlice()

		ownerDeleteMarker := processors.NewOwnerDeleteMarker(&processors.OwnerDeleteMarkerProcessorParams{Owner: intent.GetName(), OnlyIntended: intent.GetOnlyIntended()})

		err := ownerDeleteMarker.Run(root.Entry, d.taskPool)
		if err != nil {
			return nil, err
		}

		// clear the owners existing explicit delete entries, retrieving the old entries for storing in the transaction for possible rollback
		oldExplicitDeletes := root.GetTreeContext().ExplicitDeletes().Remove(intent.GetName())

		priority := int32(math.MaxInt32)
		if len(oldIntentContent) > 0 {
			priority = oldIntentContent[0].GetUpdate().Priority()
		}

		// store the old intent content in the transaction as the old intent.
		err = transaction.AddIntentContent(intent.GetName(), types.TransactionIntentOld, priority, oldIntentContent, oldExplicitDeletes)
		if err != nil {
			return nil, err
		}

		if !intent.GetDeleteFlag() {
			flag := flagNew
			// determine the correct flag to use based on whether the intent is non-revertive and was previously applied
			if intent.NonRevertive() && intent.GetPreviouslyApplied() {
				flag = flagExisting
			}

			// add the content to the Tree
			err = root.AddUpdatesRecursive(ctx, intent.GetUpdates(), flag)
			if err != nil {
				return nil, err
			}

			// add the explicit delete entries
			treeContext.ExplicitDeletes().Add(intent.GetName(), intent.GetPriority(), intent.GetDeletes())
		}

		// add non-revertive info to tree context
		treeContext.NonRevertiveInfo().Add(intent.GetName(), intent.NonRevertive(), intent.GetRevertPaths()...)
	}

	log.V(logger.VDebug).Info("nonrevertive infos", "data", treeContext.NonRevertiveInfo().String())

	les := ops.LeafsOfOwner(root.Entry, consts.RunningIntentName)

	transaction.GetOldRunning().AddUpdates(les.ToPathAndUpdateSlice())

	log.V(logger.VDebug).Info("transaction finish tree insertion phase")
	// FinishInsertion Phase
	err = root.FinishInsertionPhase(ctx)
	if err != nil {
		return nil, err
	}

	log.V(logger.VTrace).Info("populated tree", "tree", root.String())

	// perform validation
	validationResult, validationStats := validation.Validate(ctx, root.Entry, d.config.Validation, d.taskPool)

	log.V(logger.VDebug).Info("transaction validation stats", "transaction-id", transaction.GetTransactionId(), "stats", validationStats.String())

	for name := range transaction.GetNewIntents() {
		result.EnsureIntent(name)
	}
	inRequest := func(owner string) bool {
		_, ok := transaction.GetNewIntents()[owner]
		return ok
	}
	validationErr := recordValidation(result, validationResult, inRequest)

	// retrieve the data that is meant to be send southbound (towards the device)
	updates := root.GetHighestPrecedence(true)
	deletes, err := root.GetDeletes()
	if err != nil {
		return nil, err
	}

	// convert updates from cache.Update to sdcpb.Update
	// adding them to the response
	result.Update, err = updateToSdcpbUpdate(updates)
	if err != nil {
		return nil, err
	}

	// add all the deletes to the setDataReq
	for _, u := range deletes {
		result.Delete = append(result.Delete, u.SdcpbPath())
	}

	if validationErr != nil {
		return result, validationErr
	}

	log.Info("transaction validation passed")

	// if it is a dry run, return now, skipping updating the device or the cache
	if dryRun {
		log.Info("transaction dry-run was successful")
		result.Succeed()
		return result, nil
	}

	if len(updates) > 0 || len(deletes) > 0 {
		dataResp, err := d.applyIntent(ctx, adapter.NewEntryOutputAdapter(root.Entry))
		if err != nil {
			if isRequestLevelDeviceError(err) {
				return nil, err
			}
			result.FailDevice(err)
			return result, err
		}
		result.Warnings = append(result.Warnings, dataResp.GetWarnings()...)
		log.Info("transaction applied")
	} else {
		log.Info("transaction has no device change, skipping the device set")
	}

	/////////////////////////////////////
	// update intent in intended store //
	/////////////////////////////////////

	// logging
	updStrSl := treetypes.Map(updates.ToUpdateSlice(), func(u *treetypes.Update) string { return u.String() })
	log.V(logger.VTrace).Info("generated updates", "updates", strings.Join(updStrSl, "\n"))
	log.V(logger.VTrace).Info("generated deletes", "deletes", strings.Join(deletes.SdcpbPaths().ToXPathSlice(), "\n"))

	// abort reports a failure to write the stores after the device accepted the set.
	abort := func(err error) (*types.TransactionResult, error) {
		result.AbortAfterDeviceSet(err)
		return result, err
	}

	for _, intent := range transaction.GetNewIntents() {
		log := log.WithValues("intent", intent.GetName())
		// retrieve the data that is meant to be send towards the cache
		updatesOwner := root.GetUpdatesForOwner(intent.GetName())
		deletesOwner := root.GetDeletesForOwner(intent.GetName())

		// logging
		strSl := treetypes.Map(updatesOwner, func(u *treetypes.Update) string { return u.String() })
		log.V(logger.VTrace).Info("updates owner", "updates-owner", strSl)

		delSl := deletesOwner.ToXPathSlice()
		log.V(logger.VTrace).Info("deletes owner", "deletes-owner", delSl)

		protoIntent, err := ops.TreeExport(root.Entry, intent.GetName(), intent.GetPriority(), intent.GetOnlyIntended())
		switch {
		case errors.Is(err, ops.ErrorIntentNotPresent):
			err = d.cacheClient.IntentDelete(ctx, intent.GetName(), intent.GetDeleteIgnoreNonExisting())
			if err != nil {
				return abort(fmt.Errorf("failed deleting intent %s from the intended store for %s: %w", intent.GetName(), d.Name(), err))
			}
			log.V(logger.VDebug).Info("delete intent from cache")
			continue
		case err != nil:
			return abort(fmt.Errorf("failed exporting intent %s for the intended store for %s: %w", intent.GetName(), d.Name(), err))
		}
		err = d.cacheClient.IntentModify(ctx, protoIntent)
		if err != nil {
			return abort(fmt.Errorf("failed updating intent %s in the intended store for %s: %w", intent.GetName(), d.Name(), err))
		}
	}

	// OPTIMISTIC WRITEBACK TO RUNNING / syncTree
	err = d.writeBackSyncTree(ctx, updates, deletes)
	if err != nil {
		return abort(fmt.Errorf("failed writing back running: %w", err))
	}

	log.Info("transaction completed")

	result.Succeed()
	return result, nil
}

// recordValidation puts the findings of every owner that reported accepts on
// that owner's outcome in result. Other owners are outside the request and not
// reported; their errors only abort the reported intents, their warnings are
// dropped. If validation found errors, result is classified and ErrValidation
// is returned.
func recordValidation(result *types.TransactionResult, validationResult treetypes.ValidationResults, reported func(owner string) bool) error {
	var failedOutside []string
	for owner, ownerValidationResult := range validationResult {
		if !reported(owner) {
			if len(ownerValidationResult.Errors()) > 0 {
				failedOutside = append(failedOutside, owner)
			}
			continue
		}
		ir := result.EnsureIntent(owner)
		ir.Warnings = ownerValidationResult.WarningsString()
		ir.Errors = ownerValidationResult.ErrorsString()
	}
	if !validationResult.HasErrors() {
		return nil
	}
	result.FailValidation(failedOutside)
	return ErrValidation
}

// isRequestLevelDeviceError reports whether a failed device set is a request-level
// condition rather than a device rejection: the target is not connected, or
// its datastore stayed locked by another session. Such errors answer the
// transaction without a result.
func isRequestLevelDeviceError(err error) bool {
	return errors.Is(err, targettypes.ErrNotConnected) || errors.Is(err, targettypes.ErrDeviceLocked)
}

// writeBackSyncTree applies updates and deletes as running to the syncTree and
// writes the result to the running store. The changes are made on a copy that
// replaces the syncTree only once the running store is written, so on error
// the syncTree is unchanged.
func (d *Datastore) writeBackSyncTree(ctx context.Context, updates api.LeafVariantSlice, deletes treetypes.DeleteEntriesList) error {
	log := logger.FromContext(ctx)
	runningUpdates := updates.ToUpdateSlice().CopyWithNewOwnerAndPrio(consts.RunningIntentName, consts.RunningValuesPrio)

	d.syncTreeMutex.Lock()
	defer d.syncTreeMutex.Unlock()

	newSyncTree, err := d.syncTree.DeepCopy(ctx)
	if err != nil {
		return err
	}

	err = newSyncTree.DeleteBranchPaths(ctx, deletes, consts.RunningIntentName)
	if err != nil {
		return err
	}

	err = newSyncTree.AddUpdatesRecursive(ctx, runningUpdates, treetypes.NewUpdateInsertFlags())
	if err != nil {
		return err
	}

	newRunningIntent, err := ops.TreeExport(newSyncTree.Entry, consts.RunningIntentName, consts.RunningValuesPrio, false)
	switch {
	case errors.Is(err, ops.ErrorIntentNotPresent):
		// the transaction deleted all of running; the replace path reads the
		// store, so the empty running is stored rather than the old content kept
		newRunningIntent = &tree_persist.Intent{IntentName: consts.RunningIntentName, Priority: consts.RunningValuesPrio}
	case err != nil:
		return err
	}

	// conditional trace logging
	if log := log.V(logger.VTrace); log.Enabled() {
		log.Info("writeback synctree", "content", utils.ProtoJSON(newRunningIntent))
	}

	if err := d.cacheClient.IntentModify(ctx, newRunningIntent); err != nil {
		return fmt.Errorf("failed updating the running store for %s: %w", d.Name(), err)
	}
	d.syncTree = newSyncTree
	return nil
}

// TransactionSet applies transactionIntents (and replaceIntent, if set) as one
// transaction; the replace intent is reported under consts.ReplaceIntentName
// like any other intent. A failed transaction (validation, device rejection,
// store write after the device set) answers with a FAILED result and a nil
// error; it is not committed and awaits no confirm. An error means the
// transaction did not produce a result. Once the replace intent reached the
// device, every later error aborts all intents instead.
func (d *Datastore) TransactionSet(ctx context.Context, transactionId string, transactionIntents []*types.TransactionIntent, replaceIntent *types.TransactionIntent, transactionTimeout time.Duration, dryRun bool) (*types.TransactionResult, error) {
	log := logger.FromContext(ctx)
	var err error
	var transaction *types.Transaction
	var transactionGuard *types.TransactionGuard

	log.Info("transaction start")

	// create a new Transaction with the given transaction id
	transaction = types.NewTransaction(transactionId, d.transactionManager)
	// set the timeout on the transaction
	transaction.SetTimeout(ctx, transactionTimeout)

	if !dryRun {
		// try locking the datastore if it is locked return the specific ErrDatastoreLocked error.
		if !d.dmutex.TryLock() {
			log.Error(ErrDatastoreLocked, "transaction abort")
			return nil, ErrDatastoreLocked
		}
		defer d.dmutex.Unlock()

		// Register the Transaction in the TransactionManager, only a single transaction can be registered (implicitly being active).
		// If anything fails before the transaction is committed, the guard unregisters it again.
		transactionGuard, err = d.transactionManager.RegisterTransaction(ctx, transaction)
		if err != nil {
			return nil, err
		}
		defer transactionGuard.Done()
	}

	// add the replaceIntent to the transaction
	transaction.SetReplace(replaceIntent)

	err = transaction.AddTransactionIntents(transactionIntents, types.TransactionIntentNew)
	if err != nil {
		log.Error(err, "error adding intents to transaction")
		return nil, err
	}

	// no-op transaction
	if transaction.IsNoOp() {
		if !dryRun {
			// we expect a transaction confirm from the client
			if err := commitTransaction(ctx, transaction, transactionGuard); err != nil {
				return nil, err
			}
		}
		result := types.NewTransactionResult()
		result.Warnings = append(result.Warnings, "no intents provided")
		result.Succeed()
		return result, nil
	}

	result, err := d.applyTransaction(ctx, transaction, dryRun)
	switch {
	case err != nil && result != nil:
		// a classified failure is reported in the result; the transaction guard is not marked successful
		log.Error(err, "transaction failed", "outcome", result.String())
		return result, nil
	case err != nil:
		log.Error(err, "error executing transaction")
		return nil, err
	}

	// Mark the transaction as successfully committed
	if !dryRun {
		if err := commitTransaction(ctx, transaction, transactionGuard); err != nil {
			return nil, err
		}

		log.Info("transaction success")
	}
	return result, nil
}

// applyTransaction applies the replace intent of transaction, if any, and then
// its new intents, which build on the replace outcome. It follows the contract
// of lowlevelTransactionSet, except that once the replace intent reached the
// device every error comes with a result that aborts all intents.
func (d *Datastore) applyTransaction(ctx context.Context, transaction *types.Transaction, dryRun bool) (*types.TransactionResult, error) {
	result := types.NewTransactionResult()
	if transaction.GetReplace() == nil {
		return d.lowlevelTransactionSet(ctx, transaction, result, dryRun)
	}

	result, err := d.replaceIntent(ctx, transaction, result, dryRun)
	if err != nil {
		return result, err
	}

	lowlevelResult, err := d.lowlevelTransactionSet(ctx, transaction, result, dryRun)
	if err != nil && lowlevelResult == nil && !dryRun {
		result.AbortAfterDeviceSet(err)
		return result, err
	}
	return lowlevelResult, err
}

// commitTransaction starts the auto rollback timer of the transaction and keeps it registered,
// awaiting the client's Confirm. On error the guard still unregisters the transaction.
func commitTransaction(ctx context.Context, transaction *types.Transaction, guard *types.TransactionGuard) error {
	if err := transaction.StartRollbackTimer(ctx); err != nil {
		return err
	}
	guard.Success()
	return nil
}

func updateToSdcpbUpdate(lvs api.LeafVariantSlice) ([]*sdcpb.Update, error) {
	result := make([]*sdcpb.Update, 0, len(lvs))
	for _, lv := range lvs {
		path := lv.GetEntry().SdcpbPath()
		value := lv.Value()
		upd := &sdcpb.Update{
			Path:  path,
			Value: value,
		}
		result = append(result, upd)
	}
	return result, nil
}

func (d *Datastore) TransactionConfirm(ctx context.Context, transactionId string) error {
	log := logger.FromContext(ctx)
	log.Info("transaction confirm")

	// Confirm never touches the device, so it does not take dmutex and cannot be
	// refused while Sync Revert or another set-path holder owns it.
	return d.transactionManager.Confirm(transactionId)
}

func (d *Datastore) TransactionCancel(ctx context.Context, transactionId string) error {
	log := logger.FromContext(ctx)
	log.Info("transaction cancel")

	if !d.dmutex.TryLock() {
		return ErrDatastoreLocked
	}
	defer d.dmutex.Unlock()

	return d.transactionManager.Cancel(ctx, transactionId)
}
