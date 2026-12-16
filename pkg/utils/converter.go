package utils

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sdcio/logger"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"google.golang.org/protobuf/proto"
)

// SchemaClientBound provides access to a certain vendor + model + version based schema
type SchemaClientBound interface {
	// GetSchema retrieves the schema for the given path
	GetSchemaSdcpbPath(ctx context.Context, path *sdcpb.Path) (*sdcpb.GetSchemaResponse, error)
	// GetSchemaElements retrieves the Schema Elements for all levels of the given path
	GetSchemaElements(ctx context.Context, p *sdcpb.Path, done chan struct{}) (chan *sdcpb.GetSchemaResponse, error)
}

type Converter struct {
	schemaClientBound SchemaClientBound
}

func NewConverter(scb SchemaClientBound) *Converter {
	return &Converter{
		schemaClientBound: scb,
	}
}

func (c *Converter) ExpandUpdates(ctx context.Context, updates []*sdcpb.Update) ([]*sdcpb.Update, error) {
	outUpdates := make([]*sdcpb.Update, 0, len(updates))
	for idx, upd := range updates {
		_ = idx
		expUpds, err := c.ExpandUpdate(ctx, upd)
		if err != nil {
			return nil, err
		}
		outUpdates = append(outUpdates, expUpds...)
	}
	return outUpdates, nil
}

// expandUpdate Expands the value, in case of json to single typed value updates
func (c *Converter) ExpandUpdate(ctx context.Context, upd *sdcpb.Update) ([]*sdcpb.Update, error) {
	log := logger.FromContext(ctx)
	upds := make([]*sdcpb.Update, 0)

	var jsonDecoded any
	var hasJSON bool
	if upd.GetValue() != nil {
		switch upd.GetValue().Value.(type) {
		case *sdcpb.TypedValue_JsonIetfVal, *sdcpb.TypedValue_JsonVal:
			var err error
			jsonDecoded, hasJSON, err = decodeJSONValue(upd.GetValue())
			if err != nil {
				return nil, err
			}
			if m, ok := jsonDecoded.(map[string]any); ok {
				if err := anchorRootModuleFromJSONIETF(upd.GetPath(), m); err != nil {
					return nil, err
				}
			}
		}
	}

	lookupPath := PathForSchemaLookup(upd.GetPath())
	rsp, err := c.schemaClientBound.GetSchemaSdcpbPath(ctx, lookupPath)
	if err != nil {
		LogIngressExpandFailure(ctx, upd, jsonDecoded, err)
		return nil, err
	}

	p := upd.GetPath()
	_ = p

	// skip state
	if rsp.GetSchema().IsState() {
		return nil, nil
	}

	switch rsp := rsp.GetSchema().Schema.(type) {
	case *sdcpb.SchemaElem_Container:
		if upd.Value == nil {
			// if it is a presence container and no value is set, set upd value to EmptyVal
			if rsp.Container.GetIsPresence() {
				upd.Value = &sdcpb.TypedValue{
					Value: &sdcpb.TypedValue_EmptyVal{},
				}
				return append(upds, upd), nil
			}
			if len(upd.Path.Elem) > 0 && len(upd.Path.Elem[len(upd.Path.Elem)-1].Key) > 0 {
				newUpd := &sdcpb.Update{}
				// if value is nil but the last path elem contains keys
				for k, v := range upd.Path.Elem[len(upd.Path.Elem)-1].Key {

					// deepcopy via marshall unmarshall
					newUpd = proto.Clone(upd).(*sdcpb.Update)

					// adjust path
					newUpd.Path.Elem = append(newUpd.Path.Elem, &sdcpb.PathElem{Name: k})
					rsp, err := c.schemaClientBound.GetSchemaSdcpbPath(ctx, PathForSchemaLookup(newUpd.GetPath()))
					if err != nil {
						return nil, err
					}
					// convert key string value to real typedvalue
					newUpd.Value, err = sdcpb.SchemaElemToTV(rsp.GetSchema(), v, 0)
					if err != nil {
						return nil, err
					}
				}
				upds = append(upds, newUpd)
				return upds, nil
			}
			return nil, nil
		}
		var v any
		if hasJSON {
			v = jsonDecoded
		} else {
			var isJSON bool
			var err error
			v, isJSON, err = decodeJSONValue(upd.GetValue())
			if err != nil {
				return nil, err
			}
			if !isJSON {
				return []*sdcpb.Update{upd}, nil
			}
		}
		if v == nil {
			return nil, nil
		}
		rs, err := c.ExpandContainerValue(ctx, upd.GetPath(), v, rsp)
		if err != nil {
			return nil, err
		}
		upds := append(upds, rs...)
		return upds, nil

	case *sdcpb.SchemaElem_Field:
		if upd.GetValue() == nil {
			log.Error(nil, "value is nil", "path", upd.Path.ToXPath(false))
			return nil, nil
		}
		v, isJSON, err := decodeJSONValue(upd.GetValue())
		if err != nil {
			return nil, err
		}
		if isJSON {
			if v == nil {
				return nil, nil
			}
			upd.Value, err = sdcpb.ConvertJsonValueToTv(v, rsp.Field.GetType())
			if err != nil {
				return nil, err
			}
		}

		// We expect that all identityrefs are sent by schema-server as a identityref type now, not string
		if upd.GetValue().GetStringVal() != "" {
			switch {
			case rsp.Field.GetType().GetTypeName() != "string",
				rsp.Field.GetType().Type == "identityref":

				upd.Value, err = sdcpb.TVFromString(rsp.Field.GetType(), upd.GetValue().GetStringVal(), 0)
				if err != nil {
					return nil, err
				}
			}
		}

		upds = append(upds, upd)
		return upds, nil
	case *sdcpb.SchemaElem_Leaflist:
		v, isJSON, err := decodeJSONValue(upd.GetValue())
		if err != nil {
			return nil, err
		}
		if isJSON && v == nil {
			return nil, nil
		}
		upds = append(upds, upd)
		return upds, nil
	}
	return nil, nil
}

func (c *Converter) ExpandUpdateKeysAsLeaf(ctx context.Context, upd *sdcpb.Update) ([]*sdcpb.Update, error) {
	upds := make([]*sdcpb.Update, 0)
	var err error
	var schemaRsp *sdcpb.GetSchemaResponse
	// expand update path if it contains keys
	for i, pe := range upd.GetPath().GetElem() {
		if len(pe.GetKey()) == 0 {
			continue
		}

		for k, v := range pe.GetKey() {
			intUpd := &sdcpb.Update{
				Path: &sdcpb.Path{
					Elem: make([]*sdcpb.PathElem, 0, i+1+1),
				},
			}
			for j := 0; j <= i; j++ {
				intUpd.Path.Elem = append(intUpd.Path.Elem,
					&sdcpb.PathElem{
						Name: upd.GetPath().GetElem()[j].GetName(),
						Key:  upd.GetPath().GetElem()[j].GetKey(),
					},
				)
			}
			intUpd.Path.Elem = append(intUpd.Path.Elem, &sdcpb.PathElem{Name: k})

			schemaRsp, err = c.schemaClientBound.GetSchemaSdcpbPath(ctx, intUpd.Path)
			if err != nil {
				return nil, err
			}

			intUpd.Value, err = sdcpb.SchemaElemToTV(schemaRsp.GetSchema(), v, 0)
			if err != nil {
				return nil, err
			}

			upds = append(upds, intUpd)
		}
	}

	return upds, nil
}

func (c *Converter) ExpandContainerValue(ctx context.Context, p *sdcpb.Path, jv any, cs *sdcpb.SchemaElem_Container) ([]*sdcpb.Update, error) {
	log := logger.FromContext(ctx)
	// log.Debugf("expanding jsonVal %T | %v | %v", jv, jv, p)
	switch jv := jv.(type) {
	case nil:
		return nil, nil
	case string:
		v := strings.Trim(jv, "\"")
		return []*sdcpb.Update{
			{
				Path: p,
				Value: &sdcpb.TypedValue{
					Value: &sdcpb.TypedValue_StringVal{StringVal: v},
				},
			},
		}, nil
	case map[string]any:
		// RFC 7951 top-level wrapping: some targets (e.g. SONiC translib) encode
		// the value of a top-level container as a single module-qualified entry
		// naming itself, e.g. a GET on .../sonic-srv6 returns
		// {"sonic-srv6:sonic-srv6": {...actual content...}} instead of the bare
		// content. Unwrap that self-reference so it is treated as this
		// container's own value rather than an (unknown) child object.
		//
		// Only do this when the single key does NOT already resolve as a real
		// schema-defined member (field, leaf-list, child container, or key) of
		// this container via getItem — a container never lists itself as one of
		// its own children, so a true self-reference is guaranteed to fail that
		// lookup. This keeps the unwrap scoped to the exact translib quirk it
		// was added for, without a device-profile/vendor check here: any target
		// whose single remaining populated key legitimately resolves as a real
		// child (the common case for every non-SONiC vendor) is left untouched.
		if len(jv) == 1 {
			selfQName := fmt.Sprintf("%s:%s", cs.Container.GetModuleName(), cs.Container.GetName())
			for k, v := range jv {
				if k == selfQName {
					if _, ok := getItem(ctx, k, cs, c.schemaClientBound); !ok {
						return c.ExpandContainerValue(ctx, p, v, cs)
					}
				}
			}
		}
		upds := make([]*sdcpb.Update, 0)
		// make sure all keys are present
		// and append them to path
		var keysInPath map[string]string
		if numElems := len(p.GetElem()); numElems > 0 {
			keysInPath = p.GetElem()[numElems-1].GetKey()
		}
		keySet := map[string]string{}
		for _, k := range cs.Container.GetKeys() {
			val, err := resolveListKey(k, jv, keysInPath, cs.Container.GetName())
			if err != nil {
				return nil, err
			}
			keySet[k.Name] = val
		}
		// Normalized keys overwrite the last path element so stripped prefixes apply uniformly.
		if len(cs.Container.GetKeys()) > 0 && len(p.GetElem()) > 0 {
			p.GetElem()[len(p.GetElem())-1].Key = keySet
		}
		for k, v := range jv {
			// TODO remove the statement_annotate again ...
			if k == "_annotate" {
				continue
			}
			item, ok := getItem(ctx, k, cs, c.schemaClientBound)
			if !ok {
				return nil, fmt.Errorf("unknown object %q under container %q", k, cs.Container.Name)
			}
			if v == nil {
				continue
			}
			switch item := item.(type) {
			case *sdcpb.LeafSchema: // field
				// log.Debugf("handling field %s", item.Name)
				np := proto.Clone(p).(*sdcpb.Path)
				np.Elem = append(np.Elem, &sdcpb.PathElem{Name: item.Name})
				// Fetch schema once; use it for the state check and value conversion.
				schemaRsp, err := c.schemaClientBound.GetSchemaSdcpbPath(ctx, np)
				if err != nil {
					return nil, err
				}
				// Skip state (config false) leaves — they must not enter the
				// running-owner tree because they are read-only device data.
				if schemaRsp.GetSchema().IsState() {
					continue
				}
				upd := &sdcpb.Update{Path: np}
				switch item.GetType().GetType() {
				case "empty":
					upd.Value = &sdcpb.TypedValue{
						Value: &sdcpb.TypedValue_EmptyVal{},
					}
				default:
					schemaRsp, err := c.schemaClientBound.GetSchemaSdcpbPath(ctx, PathForSchemaLookup(np))
					if err != nil {
						return nil, err
					}
					upd.Value, err = sdcpb.SchemaElemToTV(schemaRsp.GetSchema(), fmt.Sprintf("%v", v), 0)
					if err != nil {
						return nil, err
					}
				}
				upds = append(upds, upd)
			case *sdcpb.LeafListSchema: // leaflist
				// log.Debugf("TODO: handling leafList %s", item.Name)
				np := proto.Clone(p).(*sdcpb.Path)
				np.Elem = append(np.Elem, &sdcpb.PathElem{Name: item.Name})

				// Skip state leaf-lists.
				llSchemaRsp, err := c.schemaClientBound.GetSchemaSdcpbPath(ctx, np)
				if err != nil {
					return nil, err
				}
				if llSchemaRsp.GetSchema().IsState() {
					continue
				}

				se := &sdcpb.SchemaElem{
					Schema: &sdcpb.SchemaElem_Leaflist{
						Leaflist: item,
					},
				}

				list := []*sdcpb.TypedValue{}
				// iterate through the elements
				// ATTENTION: assuming its all strings
				// add them to the Leaflist value
				switch x := v.(type) {
				case []any:
					for _, e := range x {
						if e == nil {
							continue
						}
						tvYangType, err := sdcpb.SchemaElemToTV(se, fmt.Sprintf("%v", e), 0)
						if err != nil {
							return nil, err
						}
						list = append(list, tvYangType)
					}
				default:
					return nil, fmt.Errorf("leaflist %s expects array as input, but %v of type %T was given", np.String(), x, x)
				}

				upd := &sdcpb.Update{
					Path: np,
					Value: &sdcpb.TypedValue{
						Timestamp: 0,
						Value:     &sdcpb.TypedValue_LeaflistVal{LeaflistVal: &sdcpb.ScalarArray{Element: list}},
					},
				}
				upds = append(upds, upd)

			case string: // child container
				// log.Debugf("handling child container %s", item)
				np := pathForChildContainer(p, cs, k, item)
				rsp, err := c.schemaClientBound.GetSchemaSdcpbPath(ctx, PathForSchemaLookup(np))
				if err != nil {
					return nil, err
				}
				anchorOriginFromSchemaOnRootChild(np, cs, rsp.GetSchema())
				// Skip entire state sub-trees (e.g. a "state" grouping container).
				if rsp.GetSchema().IsState() {
					continue
				}
				switch rsp := rsp.GetSchema().Schema.(type) {
				case *sdcpb.SchemaElem_Container:
					rs, err := c.ExpandContainerValue(ctx, np, v, rsp)
					if err != nil {
						return nil, err
					}
					if len(rs) == 0 && rsp.Container.IsPresence {
						if _, ok := v.(map[string]any); ok {
							rs = []*sdcpb.Update{{
								Path: np,
								Value: &sdcpb.TypedValue{
									Value: &sdcpb.TypedValue_EmptyVal{},
								},
							}}
						}
					}
					upds = append(upds, rs...)
				default:
					// should not happen
					return nil, fmt.Errorf("object %q is not a container", item)
				}
			default:
				return nil, fmt.Errorf("unknown object %q under container %q", k, cs.Container.Name)
			}
		}
		return upds, nil
	case []any:
		upds := make([]*sdcpb.Update, 0)
		for _, v := range jv {
			np := proto.Clone(p).(*sdcpb.Path)
			r, err := c.ExpandContainerValue(ctx, np, v, cs)
			if err != nil {
				return nil, err
			}
			upds = append(upds, r...)
		}
		return upds, nil
	default:
		log.Error(nil, "unexpected json type cast", "type", fmt.Sprintf("%T", jv))
		return nil, nil
	}
}

// decodeJSONValue decodes JSON or JSON_IETF TypedValues with UseNumber enabled.
// It reports isJSON=false for non-JSON variants, and returns (nil, true, nil)
// when the JSON payload is empty, whitespace-only, or literal null.
func decodeJSONValue(tv *sdcpb.TypedValue) (any, bool, error) {
	var raw []byte
	switch tv.GetValue().(type) {
	case *sdcpb.TypedValue_JsonVal:
		raw = tv.GetJsonVal()
	case *sdcpb.TypedValue_JsonIetfVal:
		raw = tv.GetJsonIetfVal()
	default:
		return nil, false, nil
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, true, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, true, err
	}
	return v, true, nil
}

// resolveListKey resolves the canonical value of list key k across jv (bare and
// module-qualified names, ignoring JSON null) and keysInPath. It strips module
// prefixes on identityref keys and errors when k is missing or values disagree.
func resolveListKey(k *sdcpb.LeafSchema, jv map[string]any, keysInPath map[string]string, containerName string) (string, error) {
	idRefType := resolveIdentityRefType(k.GetType())
	var resolved string
	var explicitMod string
	haveValue := false

	merge := func(raw string) error {
		norm := raw
		if idRefType != nil {
			if mod, local, hasMod := strings.Cut(raw, ":"); hasMod {
				if !validIdentityQualifier(idRefType, mod, local) {
					return fmt.Errorf("invalid qualifier %q for identityref key %q", mod, k.Name)
				}
				if explicitMod != "" && explicitMod != mod && !sameIdentityDifferentForm(idRefType, explicitMod, mod, local) {
					return fmt.Errorf("conflicting qualifiers for key %q (%q vs %q)", k.Name, explicitMod, mod)
				}
				explicitMod = mod
				norm = local
			}
		}
		if haveValue && norm != resolved {
			return fmt.Errorf("conflicting values for key %q (%q vs %q)", k.Name, resolved, norm)
		}
		resolved = norm
		haveValue = true
		return nil
	}

	if v, ok := jv[k.Name]; ok && v != nil {
		if err := merge(fmt.Sprintf("%v", v)); err != nil {
			return "", err
		}
	}
	if k.ModuleName != "" {
		if v, ok := jv[k.ModuleName+":"+k.Name]; ok && v != nil {
			if err := merge(fmt.Sprintf("%v", v)); err != nil {
				return "", err
			}
		}
	}
	if v, ok := keysInPath[k.Name]; ok {
		if err := merge(v); err != nil {
			return "", err
		}
	}
	if !haveValue {
		return "", fmt.Errorf("missing key %s in element %s", k.Name, containerName)
	}
	return resolved, nil
}

func resolveIdentityRefType(slt *sdcpb.SchemaLeafType) *sdcpb.SchemaLeafType {
	for slt != nil {
		if slt.GetType() == "identityref" {
			return slt
		}
		slt = slt.GetLeafrefTargetType()
	}
	return nil
}

// validIdentityQualifier reports whether qualifier names the module or prefix
// defining identity local. Identities absent from both prefix maps accept any
// qualifier, since the schema cannot contradict it.
func validIdentityQualifier(slt *sdcpb.SchemaLeafType, qualifier, local string) bool {
	mod := slt.GetModulePrefixMap()[local]
	pfx := slt.GetIdentityPrefixesMap()[local]
	if mod == "" && pfx == "" {
		return true
	}
	return qualifier == mod || qualifier == pfx
}

func sameIdentityDifferentForm(slt *sdcpb.SchemaLeafType, q1, q2, local string) bool {
	mod := slt.GetModulePrefixMap()[local]
	pfx := slt.GetIdentityPrefixesMap()[local]
	return mod != "" && pfx != "" && ((q1 == mod && q2 == pfx) || (q1 == pfx && q2 == mod))
}

func getItem(ctx context.Context, s string, cs *sdcpb.SchemaElem_Container, scb SchemaClientBound) (any, bool) {
	f, ok := getField(s, cs)
	if ok {
		return f, true
	}
	lfl, ok := getLeafList(s, cs)
	if ok {
		return lfl, true
	}
	c, ok := getChild(ctx, s, cs, scb)
	if ok {
		return c, true
	}
	k, ok := getKey(s, cs)
	if ok {
		return k, true
	}
	return nil, false
}

func getKey(s string, cs *sdcpb.SchemaElem_Container) (*sdcpb.LeafSchema, bool) {
	for _, f := range cs.Container.GetKeys() {
		if f.Name == s {
			return f, true
		}
		if fmt.Sprintf("%s:%s", f.ModuleName, f.Name) == s {
			return f, true
		}
	}
	return nil, false
}

func getField(s string, cs *sdcpb.SchemaElem_Container) (*sdcpb.LeafSchema, bool) {
	for _, f := range cs.Container.GetFields() {
		if f.Name == s {
			return f, true
		}
		if fmt.Sprintf("%s:%s", f.ModuleName, f.Name) == s {
			return f, true
		}
	}
	return nil, false
}

func getLeafList(s string, cs *sdcpb.SchemaElem_Container) (*sdcpb.LeafListSchema, bool) {
	for _, lfl := range cs.Container.GetLeaflists() {
		if lfl.Name == s {
			return lfl, true
		}
		if fmt.Sprintf("%s:%s", lfl.ModuleName, lfl.Name) == s {
			return lfl, true
		}
	}
	return nil, false
}

// anchorOriginFromSchemaOnRootChild sets Path.Origin from the defining YANG module
// when a bare JSON key expands under __root__, so intent paths align with JSON_IETF
// sync nodes that use the same module-qualified identity.
func anchorOriginFromSchemaOnRootChild(np *sdcpb.Path, cs *sdcpb.SchemaElem_Container, schema *sdcpb.SchemaElem) {
	if np == nil || cs.Container.GetName() != "__root__" || np.GetOrigin() != "" || schema == nil {
		return
	}
	var mod string
	switch s := schema.Schema.(type) {
	case *sdcpb.SchemaElem_Container:
		mod = s.Container.GetModuleName()
	case *sdcpb.SchemaElem_Field:
		mod = s.Field.GetModuleName()
	case *sdcpb.SchemaElem_Leaflist:
		mod = s.Leaflist.GetModuleName()
	}
	if mod != "" {
		np.Origin = mod
	}
}

func pathForChildContainer(p *sdcpb.Path, cs *sdcpb.SchemaElem_Container, jsonKey, localName string) *sdcpb.Path {
	np := proto.Clone(p).(*sdcpb.Path)
	id := parseJSONIETFKey(jsonKey)
	if id.local == "" {
		id.local = localName
	}
	np.Elem = append(np.Elem, &sdcpb.PathElem{Name: id.local})
	applyModuleToSchemaLookupPath(np, id, cs.Container.GetName() == "__root__")
	return np
}

// jsonIETFChildIdentity mirrors tree/api.NodeIdentity for JSON_IETF keys (utils cannot import api: import cycle).
type jsonIETFChildIdentity struct {
	local  string
	module string
}

func parseJSONIETFKey(key string) jsonIETFChildIdentity {
	if key == "" {
		return jsonIETFChildIdentity{}
	}
	module, local, ok := strings.Cut(key, ":")
	if !ok {
		return jsonIETFChildIdentity{local: key}
	}
	return jsonIETFChildIdentity{local: local, module: module}
}

// applyModuleToSchemaLookupPath mirrors tree/api.ApplyModuleToSchemaLookupPath.
func applyModuleToSchemaLookupPath(path *sdcpb.Path, id jsonIETFChildIdentity, parentIsRoot bool) {
	if path == nil || id.module == "" {
		return
	}
	elems := path.GetElem()
	if len(elems) == 0 {
		return
	}
	if parentIsRoot {
		path.Origin = id.module
		return
	}
	last := elems[len(elems)-1]
	if !strings.Contains(last.GetName(), ":") {
		last.Name = id.module + ":" + id.local
	}
}

func getChild(ctx context.Context, name string, cs *sdcpb.SchemaElem_Container, scb SchemaClientBound) (any, bool) {
	log := logger.FromContext(ctx)

	if cs.Container.Name == "__root__" {
		id := parseJSONIETFKey(name)
		if id.local == "" {
			return "", false
		}
		lookupPath := &sdcpb.Path{
			Elem: []*sdcpb.PathElem{sdcpb.NewPathElem(id.local, nil)},
		}
		applyModuleToSchemaLookupPath(lookupPath, id, true)
		rsp, err := scb.GetSchemaSdcpbPath(ctx, lookupPath)
		if err != nil {
			log.Error(err, "failed to get schema object", "local", id.local, "module", id.module)
			return "", false
		}
		// __root__ does not inline fields; its children are module names.
		// A top-level leaf or leaf-list is only visible via this lookup.
		switch schema := rsp.GetSchema().GetSchema().(type) {
		case *sdcpb.SchemaElem_Container:
			return id.local, true
		case *sdcpb.SchemaElem_Field:
			return schema.Field, true
		case *sdcpb.SchemaElem_Leaflist:
			return schema.Leaflist, true
		default:
			return "", false
		}
	}

	searchNames := []string{name}
	if i := strings.Index(name, ":"); i >= 0 {
		searchNames = append(searchNames, name[i+1:])
	}
	for _, s := range searchNames {
		for _, c := range cs.Container.GetChildren() {
			if c == s {
				return c, true
			}
		}
	}
	return "", false
}
