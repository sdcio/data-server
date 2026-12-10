package datastore

import (
	"context"
	"errors"
	"fmt"
	"testing"

	sdccache "github.com/sdcio/cache/pkg/cache"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"go.uber.org/mock/gomock"

	"github.com/sdcio/data-server/mocks/mockcacheclient"
	"github.com/sdcio/data-server/mocks/mockschema"
	"github.com/sdcio/data-server/pkg/config"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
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
