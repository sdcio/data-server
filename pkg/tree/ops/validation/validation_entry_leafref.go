package validation

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sdcio/data-server/pkg/tree/api"
	"github.com/sdcio/data-server/pkg/tree/ops"
	"github.com/sdcio/data-server/pkg/tree/types"
	"github.com/sdcio/logger"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

func breadthSearch(ctx context.Context, e api.Entry, sdcpbPath *sdcpb.Path) ([]api.Entry, error) {
	var err error
	var resultEntries []api.Entry
	var processEntries []api.Entry

	sdcpbPath.StripPathElemPrefixPath()

	lrefPath := types.NewLrefPath(sdcpbPath)

	if sdcpbPath.GetIsRootBased() {
		processEntries = []api.Entry{ops.GetRoot(e)}
	} else {
		entry := e
		dotdotcount := 0
		sdcpbUp := []*sdcpb.PathElem{}
		// process the .. instructions
		for _, elem := range lrefPath {
			// if we've processed all the .., we're done here
			// break and continue
			if elem.Name != ".." {
				break
			}
			sdcpbUp = append(sdcpbUp, &sdcpb.PathElem{Name: ".."})
			dotdotcount++
		}
		// else navigate (basically up)
		entry, err = ops.NavigateSdcpbPath(ctx, entry, &sdcpb.Path{Elem: sdcpbUp})
		if err != nil {
			return nil, err
		}
		processEntries = []api.Entry{entry}
		lrefPath = lrefPath[dotdotcount:]
	}

	count := 0
	// forward the path by a single element
	for _, elem := range lrefPath {

		resultEntries = []api.Entry{}
		err := resolveLeafrefKeyPath(ctx, e, elem.Keys)
		if err != nil {
			return nil, err
		}

		var missing error
		// we need to do the forwarding for all the already lookedup paths
		for _, entry := range processEntries {
			entry, err = ops.NavigateSdcpbPath(ctx, entry, &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem(elem.Name, nil)}})
			if errors.Is(err, ops.ErrNavigateSdcpbPathNotFound) {
				// Not every list entry has to have the node, another one can still
				// hold the reference.
				missing = err
				continue
			}
			if err != nil {
				return nil, err
			}

			// if the entry is will be deleted by the actual operation, skip it.
			if !entry.RemainsToExist() {
				continue
			}
			// if we're at the final level, no child filtering is needed any more,
			// just return the result
			if count == len(lrefPath)-1 {
				resultEntries = append(resultEntries, entry)
				continue
			}
			var childs []api.Entry
			// if the entry is a list with keys, try filtering the entries based on the keys
			if len(ops.GetSchemaKeys(entry)) > 0 {
				// filter the keys
				childs, err = ops.FilterChilds(entry, elem.KeysToMap())
				if err != nil {
					return nil, err
				}
			} else {
				// if no keys are present,
				// add the entry to the childs list
				childs = append(childs, entry)
			}
			for _, c := range childs {
				if c.RemainsToExist() {
					resultEntries = append(resultEntries, c)
				}
			}
		}
		if len(resultEntries) == 0 && missing != nil {
			if len(processEntries) == 1 {
				return nil, missing
			}
			return nil, fmt.Errorf("%w: %s does not exist or is being deleted in all %d entries that were searched", ops.ErrNavigateSdcpbPathNotFound, elem.Name, len(processEntries))
		}
		processEntries = resultEntries
		count++
	}
	return resultEntries, nil
}

// navigateLeafRef
func navigateLeafRef(ctx context.Context, e api.Entry) ([]api.Entry, error) {

	// leafref path takes as an argument a string that MUST refer to a leaf or leaf-list node.
	// e.g.
	// leaf foo {
	//   type leafref {
	//     path "/bar/baz";
	//   }
	// }
	// the runtime semantics are:
	// If /bar/baz resolves to a leaf, then foo must have exactly the same value as that leaf.
	// If /bar/baz resolves to a leaf-list, then foo must have a value equal to one of the existing entries in that leaf-list.
	// Thus, the "pointer" is not to the entire leaf-list node, but to one instance of it, selected by value.

	var lref string
	switch {
	case e.GetSchema().GetField().GetType().GetLeafref() != "":
		lref = e.GetSchema().GetField().GetType().GetLeafref()
	case e.GetSchema().GetLeaflist().GetType().GetLeafref() != "":
		lref = e.GetSchema().GetLeaflist().GetType().GetLeafref()
	default:
		return nil, fmt.Errorf("error not a leafref %s", e.SdcpbPath())
	}

	lv := e.GetLeafVariants().GetRemaining()
	if lv == nil {
		return nil, fmt.Errorf("no leafvariant found")
	}
	// value of node with type leafref
	tv := lv.Value()

	lrefPath, err := sdcpb.ParsePath(lref)
	if err != nil {
		return nil, err
	}

	foundEntries, err := breadthSearch(ctx, e, lrefPath)
	if err != nil {
		return nil, err
	}

	var resultEntries []api.Entry

	for _, e := range foundEntries {
		r := e.GetLeafVariants().GetRemaining()
		if r == nil {
			return nil, fmt.Errorf("no leafvariant found for entry %s", e.SdcpbPath())
		}
		// Value of the resolved leafref
		refVal := r.Value()
		var vals []*sdcpb.TypedValue

		switch tVal := refVal.Value.(type) {
		case *sdcpb.TypedValue_LeaflistVal:
			vals = append(vals, tVal.LeaflistVal.GetElement()...)
		default:
			vals = append(vals, refVal)
		}
		// loop through possible values of found reference (leaf -> 1 value, leaf-list -> 1+ values)
		for _, val := range vals {
			if val.Equal(tv) {
				resultEntries = append(resultEntries, e)
				break
			}
		}
	}

	return resultEntries, nil
}

func resolveLeafrefKeyPath(ctx context.Context, e api.Entry, keys map[string]*types.LrefPathElemKeyValue) error {
	// resolve keys
	for k, v := range keys {
		if v.DoNotResolve || !strings.Contains(v.Value, "/") || !strings.Contains(v.Value, "current") {
			continue
		}
		isRootPath := true

		var keyp *sdcpb.Path
		keyp, err := sdcpb.ParsePath(v.Value)
		if err != nil {
			return err
		}

		// replace current() with its actual value
		if strings.ToLower(keyp.Elem[0].Name) == "current()" {
			keyp.Elem = keyp.Elem[1:]
			isRootPath = false
		}

		keyp.SetIsRootBased(isRootPath)
		keyValue, err := ops.NavigateSdcpbPath(ctx, e, keyp)
		if err != nil {
			return err
		}

		lv := keyValue.GetLeafVariants().GetRemaining()
		if lv == nil {
			return fmt.Errorf("no leafentry found")
		}
		tv := lv.Value()
		keys[k].Value = tv.GetStringVal()
		keys[k].DoNotResolve = true
	}
	return nil
}

func validateLeafRefs(ctx context.Context, e api.Entry, resultChan chan<- *types.ValidationResultEntry, stats *types.ValidationStats) {
	if e.ShouldDelete() {
		return
	}

	lref := e.GetSchema().GetField().GetType().GetLeafref()
	if e.GetSchema() == nil || lref == "" {
		return
	}

	entry, err := navigateLeafRef(ctx, e)
	if err != nil || len(entry) == 0 {
		// check if the OptionalInstance (!require-instances [https://datatracker.ietf.org/doc/html/rfc7950#section-9.9.3])
		if e.GetSchema().GetField().GetType().GetOptionalInstance() {
			generateOptionalWarning(ctx, e, lref, resultChan)
			return
		}

		pathStr := e.SdcpbPath().ToXPath(false)
		// if required, issue error
		sendToOwners(resultChan, leafOwners(e, e.GetLeafVariants().GetRemaining()), fmt.Errorf("missing leaf reference: failed resolving leafref %s for %s: %v", lref, pathStr, err), types.ValidationResultEntryTypeError)
		return
	}

	// Only if the value remains, even after the SetIntent made it through, the LeafRef can be considered resolved.
	if entry[0].ShouldDelete() {
		lv := e.GetLeafVariants().GetRemaining()
		if lv == nil {
			return
		}

		// check if the OptionalInstance (!require-instances [https://datatracker.ietf.org/doc/html/rfc7950#section-9.9.3])
		if e.GetSchema().GetField().GetType().GetOptionalInstance() {
			generateOptionalWarning(ctx, e, lref, resultChan)
			return
		}
		// if required, issue error
		sendToOwners(resultChan, leafOwners(e, lv), fmt.Errorf("missing leaf reference: failed resolving leafref %s for %s to path %s LeafVariant %v", lref, e.SdcpbPath().ToXPath(false), e.SdcpbPath().ToXPath(false), lv), types.ValidationResultEntryTypeError)
		return
	}
	stats.Add(types.StatTypeLeafRef, 1)
}

func generateOptionalWarning(ctx context.Context, s api.Entry, lref string, resultChan chan<- *types.ValidationResultEntry) {
	lrefval := s.GetLeafVariants().GetRemaining()
	if lrefval == nil {
		logger.FromContext(ctx).Error(ErrValidation, "optional leafref check skipped, no leafvariant found", "path", s.SdcpbPath().ToXPath(false))
		return
	}
	tvVal := lrefval.Value()
	sendToOwners(resultChan, leafOwners(s, lrefval), fmt.Errorf("leafref %s value %s unable to resolve non-mandatory reference %s", s.SdcpbPath().ToXPath(false), tvVal.ToString(), lref), types.ValidationResultEntryTypeWarning)
}
