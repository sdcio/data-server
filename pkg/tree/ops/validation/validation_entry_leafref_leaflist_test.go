package validation_test

import (
	"context"
	"runtime"
	"slices"
	"testing"

	"github.com/sdcio/data-server/pkg/config"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/pool"
	"github.com/sdcio/data-server/pkg/tree"
	jsonImporter "github.com/sdcio/data-server/pkg/tree/importer/json"
	"github.com/sdcio/data-server/pkg/tree/ops/validation"
	"github.com/sdcio/data-server/pkg/tree/processors"
	"github.com/sdcio/data-server/pkg/utils/testhelper"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

func TestValidateLeafRefs_LeafList(t *testing.T) {
	interfaces := func(names ...string) map[string]any {
		list := make([]any, 0, len(names))
		for _, n := range names {
			list = append(list, map[string]any{"name": n})
		}
		return map[string]any{"interface": list}
	}

	missing := func(leaflist, value, path string) string {
		return "missing leaf reference: failed resolving leafref " + path + " for /" + leaflist + " value " + value
	}

	tests := []struct {
		name string
		// targets is owned by a separate intent.
		targets       map[string]any
		deleteTargets bool
		refs          map[string]any
		wantErrors    []string
		wantWarnings  []string
	}{
		{
			name:    "all elements resolve",
			targets: interfaces("ethernet-1/1", "ethernet-1/2"),
			refs:    map[string]any{"leafref-list": []any{"ethernet-1/1", "ethernet-1/2"}},
		},
		{
			name:       "one element unresolved",
			targets:    interfaces("ethernet-1/1", "ethernet-1/2"),
			refs:       map[string]any{"leafref-list": []any{"ethernet-1/1", "ethernet-1/9", "ethernet-1/2"}},
			wantErrors: []string{missing("leafref-list", "ethernet-1/9", "/interface/name")},
		},
		{
			name:    "one finding per unresolved element",
			targets: interfaces("ethernet-1/1"),
			refs:    map[string]any{"leafref-list": []any{"ethernet-1/8", "ethernet-1/1", "ethernet-1/9"}},
			wantErrors: []string{
				missing("leafref-list", "ethernet-1/8", "/interface/name"),
				missing("leafref-list", "ethernet-1/9", "/interface/name"),
			},
		},
		{
			name:          "targets deleted",
			targets:       interfaces("ethernet-1/1"),
			deleteTargets: true,
			refs:          map[string]any{"leafref-list": []any{"ethernet-1/1"}},
			wantErrors:    []string{missing("leafref-list", "ethernet-1/1", "/interface/name")},
		},
		{
			name:    "optional instance warns per unresolved element",
			targets: interfaces("ethernet-1/1"),
			refs:    map[string]any{"leafref-list-optional": []any{"ethernet-1/1", "ethernet-1/9"}},
			wantWarnings: []string{
				"leafref /leafref-list-optional value ethernet-1/9 unable to resolve non-mandatory reference /interface/name",
			},
		},
		{
			name:    "leaf-list target",
			targets: interfaces("ethernet-1/1", "ethernet-1/2"),
			refs: map[string]any{
				"leafref-list-optional": []any{"ethernet-1/1", "ethernet-1/2"},
				"leafref-list-to-list":  []any{"ethernet-1/2", "ethernet-1/9"},
			},
			wantErrors: []string{missing("leafref-list-to-list", "ethernet-1/9", "/leafref-list-optional")},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			sc, schema, err := testhelper.InitSDCIOSchema()
			if err != nil {
				t.Fatal(err)
			}
			p := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			root, err := tree.NewTreeRoot(ctx, tree.NewTreeContext(schemaClient.NewSchemaClientBound(schema, sc), p))
			if err != nil {
				t.Fatal(err)
			}

			if _, err := root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(tt.targets, "targets", 10, false), testhelper.FlagsExisting, p); err != nil {
				t.Fatal(err)
			}
			if _, err := root.ImportConfig(ctx, &sdcpb.Path{}, jsonImporter.NewJsonTreeImporter(tt.refs, "refs", 20, false), testhelper.FlagsNew, p); err != nil {
				t.Fatal(err)
			}
			if tt.deleteTargets {
				if err := processors.NewOwnerDeleteMarker(&processors.OwnerDeleteMarkerProcessorParams{Owner: "targets", OnlyIntended: false}).Run(root.Entry, p); err != nil {
					t.Fatal(err)
				}
			}
			if err := root.FinishInsertionPhase(ctx); err != nil {
				t.Fatal(err)
			}

			valConf := config.NewValidationConfig()
			valConf.DisabledValidators.DisableAll()
			valConf.DisabledValidators.Leafref = false
			valConf.DisableConcurrency = true

			result, _ := validation.Validate(ctx, root.Entry, valConf, p)

			var gotErrors, gotWarnings []string
			if r, ok := result["refs"]; ok {
				gotErrors, gotWarnings = r.ErrorsString(), r.WarningsString()
			}
			if len(result.ErrorsStr()) != len(gotErrors) || len(result.WarningsStr()) != len(gotWarnings) {
				t.Errorf("findings attributed to an owner other than refs: %v", result)
			}
			slices.Sort(gotErrors)
			if !slices.Equal(gotErrors, tt.wantErrors) {
				t.Errorf("errors = %q, want %q", gotErrors, tt.wantErrors)
			}
			if !slices.Equal(gotWarnings, tt.wantWarnings) {
				t.Errorf("warnings = %q, want %q", gotWarnings, tt.wantWarnings)
			}
		})
	}
}
