package validation

import (
	"context"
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

		// we need to do the forwarding for all the already lookedup paths
		for _, entry := range processEntries {
			entry, err = ops.NavigateSdcpbPath(ctx, entry, &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem(elem.Name, nil)}})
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
		processEntries = resultEntries
		count++
	}
	return resultEntries, nil
}

// leafrefType returns the type of a leaf or leaf-list that is a leafref, else nil.
func leafrefType(e api.Entry) *sdcpb.SchemaLeafType {
	for _, slt := range []*sdcpb.SchemaLeafType{
		e.GetSchema().GetField().GetType(),
		e.GetSchema().GetLeaflist().GetType(),
	} {
		if slt.GetLeafref() != "" {
			return slt
		}
	}
	return nil
}

// navigateLeafRef returns the entries that the leafref e points to, selected by
// the remaining value of e.
func navigateLeafRef(ctx context.Context, e api.Entry) ([]api.Entry, error) {
	slt := leafrefType(e)
	if slt == nil {
		return nil, fmt.Errorf("error not a leafref %s", e.SdcpbPath())
	}

	lv := e.GetLeafVariants().GetRemaining()
	if lv == nil {
		return nil, fmt.Errorf("no leafvariant found")
	}

	candidates, err := leafrefCandidates(ctx, e, slt.GetLeafref())
	if err != nil {
		return nil, err
	}
	return matchLeafrefValue(candidates, lv.Value())
}

// leafrefCandidates returns every remaining entry the leafref path lref of e
// leads to, regardless of its value.
func leafrefCandidates(ctx context.Context, e api.Entry, lref string) ([]api.Entry, error) {
	lrefPath, err := sdcpb.ParsePath(lref)
	if err != nil {
		return nil, err
	}
	return breadthSearch(ctx, e, lrefPath)
}

// matchLeafrefValue returns the candidates holding the single value tv. A
// leaf-list candidate matches if any of its elements equals tv.
func matchLeafrefValue(candidates []api.Entry, tv *sdcpb.TypedValue) ([]api.Entry, error) {
	var resultEntries []api.Entry

	for _, c := range candidates {
		r := c.GetLeafVariants().GetRemaining()
		if r == nil {
			return nil, fmt.Errorf("no leafvariant found for entry %s", c.SdcpbPath())
		}
		refVal := r.Value()
		vals := []*sdcpb.TypedValue{refVal}
		if ll := refVal.GetLeaflistVal(); ll != nil {
			vals = ll.GetElement()
		}
		for _, val := range vals {
			if val.Equal(tv) {
				resultEntries = append(resultEntries, c)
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

	if e.GetSchema().GetLeaflist() != nil {
		validateLeafListLeafRefs(ctx, e, resultChan, stats)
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

// validateLeafListLeafRefs checks each element of a leafref leaf-list on its own
// and reports one finding per element without a remaining target.
func validateLeafListLeafRefs(ctx context.Context, e api.Entry, resultChan chan<- *types.ValidationResultEntry, stats *types.ValidationStats) {
	slt := leafrefType(e)
	if slt == nil {
		return
	}
	lv := e.GetLeafVariants().GetRemaining()
	if lv == nil {
		return
	}
	elements := lv.Value().GetLeaflistVal().GetElement()
	if len(elements) == 0 {
		return
	}

	path := e.SdcpbPath().ToXPath(false)
	lref := slt.GetLeafref()
	candidates, lookupErr := leafrefCandidates(ctx, e, lref)

	resolved := true
	for _, element := range elements {
		var matches []api.Entry
		err := lookupErr
		if err == nil {
			matches, err = matchLeafrefValue(candidates, element)
		}
		if err == nil && len(matches) > 0 && !matches[0].ShouldDelete() {
			continue
		}
		resolved = false

		if slt.GetOptionalInstance() {
			sendToOwners(resultChan, leafOwners(e, lv), optionalLeafrefError(path, element, lref), types.ValidationResultEntryTypeWarning)
			continue
		}
		finding := fmt.Errorf("missing leaf reference: failed resolving leafref %s for %s value %s", lref, path, element.ToString())
		if err != nil {
			finding = fmt.Errorf("%w: %w", finding, err)
		}
		sendToOwners(resultChan, leafOwners(e, lv), finding, types.ValidationResultEntryTypeError)
	}
	if resolved {
		stats.Add(types.StatTypeLeafRef, 1)
	}
}

func optionalLeafrefError(path string, value *sdcpb.TypedValue, lref string) error {
	return fmt.Errorf("leafref %s value %s unable to resolve non-mandatory reference %s", path, value.ToString(), lref)
}

func generateOptionalWarning(ctx context.Context, s api.Entry, lref string, resultChan chan<- *types.ValidationResultEntry) {
	lrefval := s.GetLeafVariants().GetRemaining()
	if lrefval == nil {
		logger.FromContext(ctx).Error(ErrValidation, "optional leafref check skipped, no leafvariant found", "path", s.SdcpbPath().ToXPath(false))
		return
	}
	sendToOwners(resultChan, leafOwners(s, lrefval), optionalLeafrefError(s.SdcpbPath().ToXPath(false), lrefval.Value(), lref), types.ValidationResultEntryTypeWarning)
}
