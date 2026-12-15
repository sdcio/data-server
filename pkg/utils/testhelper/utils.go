package testhelper

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/sdcio/data-server/mocks/mockschemaclientbound"
	"github.com/sdcio/data-server/pkg/tree/types"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"go.uber.org/mock/gomock"
)

const (
	pathSep = "/"
)

// diffCacheUpdates takes two []*cache.Update and compares the diff
func DiffUpdates(a []*types.PathAndUpdate, b []*types.Update) string {
	aSlice := make([]string, 0, len(a))
	for _, x := range a {
		aSlice = append(aSlice, x.String())
	}
	slices.Sort(aSlice)
	bSlice := UpdateSliceToStringSlice(b)
	slices.Sort(bSlice)
	return cmp.Diff(aSlice, bSlice)
}

// UpdateSliceToStringSlice converts a []*Update to []string
func UpdateSliceToStringSlice(s []*types.Update) []string {
	result := make([]string, 0, len(s))
	for _, e := range s {
		result = append(result, fmt.Sprintf("%v", e))
	}
	// sort the result lexically
	slices.Sort(result)
	return result
}

// GetStringTvProto takes a string and returns the sdcpb.TypedValue for it in proto encoding as []byte
func GetStringTvProto(s string) *sdcpb.TypedValue {
	return &sdcpb.TypedValue{Value: &sdcpb.TypedValue_StringVal{StringVal: s}}
}

func GetLeafListTvProto(tvs []*sdcpb.TypedValue) *sdcpb.TypedValue {
	result := &sdcpb.TypedValue{Value: &sdcpb.TypedValue_LeaflistVal{LeaflistVal: &sdcpb.ScalarArray{Element: tvs}}}
	return result
}

// GetStringTvProto takes a string and returns the sdcpb.TypedValue for it in proto encoding as []byte
func GetUIntTvProto(i uint64) *sdcpb.TypedValue {
	return &sdcpb.TypedValue{Value: &sdcpb.TypedValue_UintVal{UintVal: uint64(i)}}
}

// PathMapIndex calculates a common map index for string slice based paths
func PathMapIndex(elems []string) string {
	return strings.Join(elems, pathSep)
}

// DiffStringSlice compares two string slices returning the
func DiffStringSlice(s1, s2 []string, forceNoSideEffect bool) string {
	// to avoid side effects we copy the slices before sorting them
	if forceNoSideEffect {
		s1 = slices.Clone(s1)
		s2 = slices.Clone(s2)
	}

	slices.Sort(s1)
	slices.Sort(s2)
	return cmp.Diff(s1, s2, cmpopts.EquateEmpty())
}

func DiffDoubleStringPathSlice(s1, s2 [][]string) string {
	s1StringSlice := make([]string, 0, len(s1))
	s2StringSlice := make([]string, 0, len(s2))

	y := []struct {
		Double [][]string
		Single []string
	}{
		{
			Double: s1,
			Single: s1StringSlice,
		},
		{
			Double: s2,
			Single: s2StringSlice,
		},
	}

	for idx, x := range y {
		for _, entry := range x.Double {
			y[idx].Single = append(y[idx].Single, PathMapIndex(entry))
		}
	}
	return DiffStringSlice(y[0].Single, y[1].Single, false)
}

// GetSchemaClientBound creates a SchemaClientBound mock that responds to certain GetSchema requests
func GetSchemaClientBound(t *testing.T, mockCtrl *gomock.Controller) (*mockschemaclientbound.MockSchemaClientBound, error) {

	x, schema, err := InitSDCIOSchema()
	if err != nil {
		return nil, err
	}

	sdcpbSchema := &sdcpb.Schema{
		Name:    schema.Name,
		Vendor:  schema.Vendor,
		Version: schema.Version,
	}

	mockscb := mockschemaclientbound.NewMockSchemaClientBound(mockCtrl)

	// make the mock respond to GetSchema requests
	mockscb.EXPECT().GetSchemaSdcpbPath(gomock.Any(), gomock.Any()).AnyTimes().DoAndReturn(
		func(ctx context.Context, path *sdcpb.Path) (*sdcpb.GetSchemaResponse, error) {
			return x.GetSchema(ctx, &sdcpb.GetSchemaRequest{
				Path:   path,
				Schema: sdcpbSchema,
			})
		},
	)

	// return the mock
	return mockscb, nil
}

// GetSchemaClientBoundMarkingLeafSensitive creates a SchemaClientBound mock that behaves
// like GetSchemaClientBound but marks the leaf with the given name as Sensitive=true in
// its returned schema. Use in tests that need to exercise sensitive-data redaction paths.
func GetSchemaClientBoundMarkingLeafSensitive(t *testing.T, mockCtrl *gomock.Controller, sensitiveLeafName string) (*mockschemaclientbound.MockSchemaClientBound, error) {
	t.Helper()
	x, schema, err := InitSDCIOSchema()
	if err != nil {
		return nil, err
	}

	sdcpbSchema := &sdcpb.Schema{
		Name:    schema.Name,
		Vendor:  schema.Vendor,
		Version: schema.Version,
	}

	mockscb := mockschemaclientbound.NewMockSchemaClientBound(mockCtrl)
	mockscb.EXPECT().GetSchemaSdcpbPath(gomock.Any(), gomock.Any()).AnyTimes().DoAndReturn(
		func(ctx context.Context, path *sdcpb.Path) (*sdcpb.GetSchemaResponse, error) {
			resp, err := x.GetSchema(ctx, &sdcpb.GetSchemaRequest{
				Path:   path,
				Schema: sdcpbSchema,
			})
			if err != nil || resp == nil {
				return resp, err
			}
			elems := path.GetElem()
			if len(elems) > 0 && elems[len(elems)-1].GetName() == sensitiveLeafName {
				if field := resp.GetSchema().GetField(); field != nil {
					field.Sensitive = true
				}
			}
			return resp, nil
		},
	)
	return mockscb, nil
}

type ImportStatsInterface interface {
	Changed() bool
	GetNewCount() int64
	GetUpdatedCount() int64
	IncrementNew()
	IncrementUpdated()
	String() string
}

// SplitStringSortDiff split the two strings a and b on sep, sort alphabetical and return the diff
func SplitStringSortDiff(a, b string, sep string) string {

	splits := make([][]string, 0, 2)

	for _, txt := range []string{a, b} {
		// split
		split := strings.Split(txt, sep)
		// sort
		slices.Sort(split)
		splits = append(splits, split)
	}
	return cmp.Diff(splits[0], splits[1])
}
