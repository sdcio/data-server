package datastore

import (
	"context"
	"errors"
	"fmt"
	"testing"

	sdccache "github.com/sdcio/cache/pkg/cache"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"github.com/sdcio/sdc-protos/tree_persist"
	"go.uber.org/mock/gomock"

	"github.com/sdcio/data-server/mocks/mockcacheclient"
	"github.com/sdcio/data-server/mocks/mockschema"
	"github.com/sdcio/data-server/pkg/config"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/tree/importer"
	treeproto "github.com/sdcio/data-server/pkg/tree/importer/proto"
	treetypes "github.com/sdcio/data-server/pkg/tree/types"
)

func TestDeleteReleasesSchemaOnlyAfterCacheCleanup(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	cache := mockcacheclient.NewMockCacheClientBound(ctrl)
	sc := mockschema.NewMockClient(ctrl)
	registry := schemaClient.NewRegistry(sc)
	cfg := &config.SchemaConfig{Name: "test"}
	ds := &Datastore{cacheClient: cache, schemaClient: registry.GetOrCreate(cfg)}
	t.Cleanup(ds.schemaClient.Close)

	path := &sdcpb.Path{Elem: []*sdcpb.PathElem{{Name: "interface"}}}
	original, fresh := &sdcpb.GetSchemaResponse{}, &sdcpb.GetSchemaResponse{}
	gomock.InOrder(
		sc.EXPECT().GetSchema(gomock.Any(), gomock.Any()).Return(original, nil),
		sc.EXPECT().GetSchema(gomock.Any(), gomock.Any()).Return(fresh, nil),
	)
	readSchema := func(h *schemaClient.Handle, want *sdcpb.GetSchemaResponse) {
		t.Helper()
		if got, err := h.GetSchemaSdcpbPath(ctx, path); err != nil || got != want {
			t.Fatalf("schema lookup = (%p, %v), want (%p, nil)", got, err, want)
		}
	}
	readSchema(ds.schemaClient, original)

	deleteErr := errors.New("temporary cache error")
	gomock.InOrder(
		cache.EXPECT().InstanceDelete(ctx).Return(deleteErr),
		cache.EXPECT().InstanceDelete(ctx).Return(fmt.Errorf("cache delete: %w", sdccache.ErrorCacheInstanceNotFound)),
	)
	if err := ds.Delete(ctx); !errors.Is(err, deleteErr) {
		t.Fatalf("first Delete = %v, want %v", err, deleteErr)
	}
	probe := registry.GetOrCreate(cfg)
	t.Cleanup(probe.Close)
	readSchema(probe, original)
	probe.Close()

	if err := ds.Delete(ctx); err != nil {
		t.Fatalf("retry Delete = %v, want nil", err)
	}
	probe = registry.GetOrCreate(cfg)
	t.Cleanup(probe.Close)
	readSchema(probe, fresh)
}

// TestPopulateSensitivePathIndex_NarrowIntentReader verifies
// populateSensitivePathIndex loads sensitive_paths from every intent that
// declares them, skipping intents with none. It is built against a
// MockBoundIntentReader — not the full MockCacheClientBound — since
// populateSensitivePathIndex only ever reads real Intents via forEachIntent.
func TestPopulateSensitivePathIndex_NarrowIntentReader(t *testing.T) {
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	sensitivePaths := []*sdcpb.Path{
		{Elem: []*sdcpb.PathElem{{Name: "bgp"}, {Name: "neighbors"}, {Name: "auth-password"}}, IsRootBased: true},
	}
	withPaths := &tree_persist.Intent{IntentName: "marker-intent", Priority: 10, SensitivePaths: sensitivePaths}
	withoutPaths := &tree_persist.Intent{IntentName: "plain-intent", Priority: 20}

	reader := mockcacheclient.NewMockBoundIntentReader(ctrl)
	reader.EXPECT().
		IntentGetAll(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ []string, intentChan chan<- importer.ImportConfigAdapter, errChan chan<- error) {
			intentChan <- treeproto.NewProtoTreeImporter(withPaths)
			intentChan <- treeproto.NewProtoTreeImporter(withoutPaths)
			close(intentChan)
			close(errChan)
		})

	s := treetypes.NewSensitivePathIndex()
	if err := populateSensitivePathIndex(ctx, s, reader); err != nil {
		t.Fatalf("populateSensitivePathIndex() error = %v", err)
	}

	if !s.Contains(sensitivePaths[0]) {
		t.Errorf("expected %s to be marked sensitive after populateSensitivePathIndex", sensitivePaths[0].ToXPath(true))
	}
}
