package netconf

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/sdcio/data-server/mocks/mockschemaclientbound"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"go.uber.org/mock/gomock"
	"google.golang.org/protobuf/proto"
)

func TestXML2sdcpbConfigAdapter_Transform_ChainedLeafref(t *testing.T) {
	leafref := func(path string, target *sdcpb.SchemaLeafType) *sdcpb.SchemaLeafType {
		return &sdcpb.SchemaLeafType{Type: "leafref", Leafref: path, LeafrefTargetType: target}
	}
	container := func(name string) *sdcpb.SchemaElem {
		return &sdcpb.SchemaElem{Schema: &sdcpb.SchemaElem_Container{Container: &sdcpb.ContainerSchema{Name: name}}}
	}
	field := func(name string, slt *sdcpb.SchemaLeafType) *sdcpb.SchemaElem {
		return &sdcpb.SchemaElem{Schema: &sdcpb.SchemaElem_Field{Field: &sdcpb.LeafSchema{Name: name, Type: slt}}}
	}
	leaflist := func(name string, slt *sdcpb.SchemaLeafType) *sdcpb.SchemaElem {
		return &sdcpb.SchemaElem{Schema: &sdcpb.SchemaElem_Leaflist{Leaflist: &sdcpb.LeafListSchema{Name: name, Type: slt}}}
	}

	intVal := &sdcpb.TypedValue{Value: &sdcpb.TypedValue_IntVal{IntVal: 123}}
	intListVal := &sdcpb.TypedValue{Value: &sdcpb.TypedValue_LeaflistVal{
		LeaflistVal: &sdcpb.ScalarArray{Element: []*sdcpb.TypedValue{intVal}},
	}}

	int32Type := &sdcpb.SchemaLeafType{Type: "int32"}

	tests := []struct {
		name string
		// midRef is the leafref path of /mid/nested/item, which targets /mid/nested/target.
		midRef  string
		refElem func(slt *sdcpb.SchemaLeafType) *sdcpb.SchemaElem
		// unresolved omits the target type from the referencing node.
		unresolved bool
		want       *sdcpb.TypedValue
		wantErr    bool
	}{
		{
			name:    "leaf, absolute chain",
			midRef:  "/mid/nested/target",
			refElem: func(slt *sdcpb.SchemaLeafType) *sdcpb.SchemaElem { return field("item", slt) },
			want:    intVal,
		},
		{
			name:    "leaf, relative second hop",
			midRef:  "../target",
			refElem: func(slt *sdcpb.SchemaLeafType) *sdcpb.SchemaElem { return field("item", slt) },
			want:    intVal,
		},
		{
			name:    "leaf-list, absolute chain",
			midRef:  "/mid/nested/target",
			refElem: func(slt *sdcpb.SchemaLeafType) *sdcpb.SchemaElem { return leaflist("item", slt) },
			want:    intListVal,
		},
		{
			name:    "leaf-list, relative second hop",
			midRef:  "../target",
			refElem: func(slt *sdcpb.SchemaLeafType) *sdcpb.SchemaElem { return leaflist("item", slt) },
			want:    intListVal,
		},
		{
			name:       "missing target type",
			midRef:     "../target",
			refElem:    func(slt *sdcpb.SchemaLeafType) *sdcpb.SchemaElem { return field("item", slt) },
			unresolved: true,
			wantErr:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()

			midType := leafref(tt.midRef, int32Type)
			refType := leafref("/mid/nested/item", midType)
			if tt.unresolved {
				refType.LeafrefTargetType = nil
			}
			schemas := map[string]*sdcpb.SchemaElem{
				"/ref":               container("ref"),
				"/ref/item":          tt.refElem(refType),
				"/mid/nested/item":   field("item", midType),
				"/mid/nested/target": field("target", int32Type),
			}

			schemaClient := mockschemaclientbound.NewMockSchemaClientBound(gomock.NewController(t))
			schemaClient.EXPECT().GetSchemaSdcpbPath(gomock.Any(), gomock.Any()).AnyTimes().DoAndReturn(
				func(ctx context.Context, path *sdcpb.Path) (*sdcpb.GetSchemaResponse, error) {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					p := &sdcpb.Path{Elem: path.GetElem(), IsRootBased: true}
					schema, ok := schemas[p.ToXPath(false)]
					if !ok {
						return nil, fmt.Errorf("no schema for %s", p.ToXPath(false))
					}
					return &sdcpb.GetSchemaResponse{Schema: schema}, nil
				},
			)

			doc := etree.NewDocument()
			doc.CreateElement("data").CreateElement("ref").CreateElement("item").SetText("123")

			got, err := NewXML2sdcpbConfigAdapter(schemaClient).Transform(ctx, doc)
			if ctx.Err() != nil {
				t.Fatalf("Transform() did not terminate: %v", err)
			}
			if tt.wantErr {
				if err == nil {
					t.Fatal("Transform() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("Transform() error = %v", err)
			}
			if len(got) != 1 || len(got[0].GetUpdate()) != 1 {
				t.Fatalf("Transform() = %v, want a single update", got)
			}
			if v := got[0].GetUpdate()[0].GetValue(); !proto.Equal(v, tt.want) {
				t.Errorf("value = %v, want %v", v, tt.want)
			}
		})
	}
}
