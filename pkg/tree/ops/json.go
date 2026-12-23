package ops

import (
	"context"
	"fmt"
	"slices"

	"github.com/sdcio/data-server/pkg/tree/api"
	"github.com/sdcio/data-server/pkg/tree/sensitive"
	"github.com/sdcio/data-server/pkg/tree/types"
	"github.com/sdcio/data-server/pkg/utils"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

func ToJson(ctx context.Context, e api.Entry, opts RenderOpts) (any, error) {
	result, err := toJsonInternal(ctx, e, opts, false)
	if err != nil {
		return nil, err
	}
	return result, err
}

func ToJsonIETF(ctx context.Context, e api.Entry, opts RenderOpts) (any, error) {
	result, err := toJsonInternal(ctx, e, opts, true)
	if err != nil {
		return nil, err
	}
	return result, err
}

// toJsonInternal builds the JSON-shaped tree branch. ietf selects JSON_IETF encoding.
func toJsonInternal(ctx context.Context, e api.Entry, opts RenderOpts, ietf bool) (any, error) {
	switch e.GetSchema().GetSchema().(type) {
	case nil:
		// we're operating on a key level, no schema attached, but the
		// ancestor is a list with keys.
		if !e.RemainsToExist() {
			return nil, nil
		}
		result := map[string]any{}

		for key, c := range e.GetChilds(types.DescendMethodActiveChilds) {
			ancest, _ := GetFirstAncestorWithSchema(e)
			prefixedKey := jsonGetIetfPrefixConditional(key, c, ancest, ietf)
			// recurse the call
			js, err := toJsonInternal(ctx, c, opts, ietf)
			if err != nil {
				return nil, err
			}
			if js != nil {
				result[prefixedKey] = js
			}
		}
		if len(result) == 0 {
			return nil, nil
		}
		jsonAddKeyElements(e, result)
		return result, nil
	case *sdcpb.SchemaElem_Container:
		switch {
		case len(GetSchemaKeys(e)) > 0:
			// if the container contains keys, then it is a list
			// hence must be rendered as an array
			childs, err := FilterChilds(e, nil)
			if err != nil {
				return nil, err
			}

			// Apply sorting of child entries
			slices.SortFunc(childs, getListEntrySortFunc(e))

			result := make([]any, 0, len(childs))
			for _, c := range childs {
				j, err := toJsonInternal(ctx, c, opts, ietf)
				if err != nil {
					return nil, err
				}
				if j != nil {
					result = append(result, j)
				}
			}
			if len(result) == 0 {
				return nil, nil
			}
			return result, nil
		case e.GetSchema().GetContainer().IsPresence && ContainsOnlyDefaults(e):
			// Presence container without any childs
			if opts.OnlyNewOrUpdated {
				// presence containers have leafvariantes with typedValue_Empty, so check that
				if e.GetLeafVariants().ShouldDelete() {
					return nil, nil
				}
				le := e.GetLeafVariants().GetHighestPrecedence(false, false, false)
				if le == nil || opts.OnlyNewOrUpdated && !le.GetNewFlag() && !le.GetUpdateFlag() {
					return nil, nil
				}
			}
			return map[string]any{}, nil
		default:
			// otherwise this is a map
			result := map[string]any{}
			for key, c := range e.GetChilds(types.DescendMethodActiveChilds) {
				prefixedKey := jsonGetIetfPrefixConditional(key, c, e, ietf)
				js, err := toJsonInternal(ctx, c, opts, ietf)
				if err != nil {
					return nil, err
				}
				if js != nil {
					result[prefixedKey] = js
				}
			}
			if len(result) == 0 {
				return nil, nil
			}
			return result, nil
		}

	case *sdcpb.SchemaElem_Leaflist:
		if e.GetLeafVariants().CanDelete() {
			return nil, nil
		}
		le := e.GetLeafVariants().GetHighestPrecedence(opts.OnlyNewOrUpdated, false, false)
		if le == nil {
			return nil, nil
		}
		if opts.ShouldRedact(e) {
			return []any{sensitive.RedactedStringValue}, nil
		}
		return utils.GetJsonValue(le.Value(), ietf)
	case *sdcpb.SchemaElem_Field:
		if e.GetLeafVariants().CanDelete() {
			return nil, nil
		}
		le := e.GetLeafVariants().GetHighestPrecedence(opts.OnlyNewOrUpdated, false, false)
		if le == nil {
			return nil, nil
		}
		return utils.GetJsonValue(opts.TypedValue(e, le.Value()), ietf)
	}
	return nil, fmt.Errorf("unable to convert to json (%s)", e.SdcpbPath().ToXPath(false))
}

// jsonAddIetfPrefixConditional adds the module name
func jsonGetIetfPrefixConditional(key string, a api.Entry, b api.Entry, ietf bool) string {
	// if not ietf, then we do not need module prefixes
	if !ietf {
		return key
	}
	aModule := utils.GetSchemaElemModuleName(a.GetSchema())
	if aModule == utils.GetSchemaElemModuleName(b.GetSchema()) {
		return key
	}
	return fmt.Sprintf("%s:%s", aModule, key)
}

// jsonAddKeyElements adds the list key/value pairs for entry s to dict.
//
// Tree key levels are ordered alphabetically by key name, so we pair each level
// with the sorted key names to keep values matched to the right key. JSON member
// order is insignificant (RFC 7951), so no schema-order emission is needed.
func jsonAddKeyElements(s api.Entry, dict map[string]any) {
	parentSchema, levelsUp := GetFirstAncestorWithSchema(s)

	alphaKeys := GetSchemaKeysAlphabeticalOrder(parentSchema)

	treeElem := s
	for i := levelsUp - 1; i >= 0; i-- {
		if _, exists := dict[alphaKeys[i]]; !exists {
			dict[alphaKeys[i]] = treeElem.PathName()
		}
		treeElem = treeElem.GetParent()
	}
}
