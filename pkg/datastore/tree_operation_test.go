// Copyright 2024 Nokia
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package datastore

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/openconfig/ygot/ygot"
	"github.com/sdcio/data-server/pkg/config"
	schemaClient "github.com/sdcio/data-server/pkg/datastore/clients/schema"
	"github.com/sdcio/data-server/pkg/pool"
	"github.com/sdcio/data-server/pkg/tree"
	"github.com/sdcio/data-server/pkg/tree/consts"
	jsonImporter "github.com/sdcio/data-server/pkg/tree/importer/json"
	"github.com/sdcio/data-server/pkg/tree/ops/validation"
	"github.com/sdcio/data-server/pkg/tree/processors"
	"github.com/sdcio/data-server/pkg/tree/types"
	"github.com/sdcio/data-server/pkg/utils/testhelper"
	sdcio_schema "github.com/sdcio/data-server/tests/sdcioygot"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"go.uber.org/mock/gomock"
)

var (
	// TypedValue Bool True and false
	TypedValueTrue   = &sdcpb.TypedValue{Value: &sdcpb.TypedValue_BoolVal{BoolVal: true}}
	TypedValueFalse  = &sdcpb.TypedValue{Value: &sdcpb.TypedValue_BoolVal{BoolVal: false}}
	validationConfig = config.NewValidationConfig()
)

func init() {
	validationConfig.SetDisableConcurrency(true)
}

// choiceListPath returns the path below /choice-list[name=name], whose ipv4
// container holds the address-type choice.
func choiceListPath(name string, elems ...string) *sdcpb.Path {
	p := &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("choice-list", map[string]string{"name": name})}, IsRootBased: true}
	for _, e := range elems {
		p.Elem = append(p.Elem, sdcpb.NewPathElem(e, nil))
	}
	return p
}

func TestDatastore_populateTree(t *testing.T) {
	prio15 := int32(15)
	prio10 := int32(10)
	prio5 := int32(5)
	owner1 := "owner1"
	owner2 := "owner2"
	owner3 := "owner3"

	_ = prio15
	_ = prio10
	_ = prio5
	_ = owner1
	_ = owner2
	_ = owner3

	tests := []struct {
		name                 string
		intentReqValue       func() (string, error) // depending on the path, this should be *testhelper.TestConfig or any sub-value
		intentReqPath        *sdcpb.Path
		intentName           string
		intentPrio           int32
		intentDelete         bool
		onlyIntended         bool // orphan delete: remove the intent from the intended store only
		expectedModify       []*types.PathAndUpdate
		expectedDeletes      []string // xpath deletes
		expectedOwnerDeletes []string // xpath deletes
		expectedOwnerUpdates []*types.PathAndUpdate
		intendedStoreUpdates []*types.PathAndUpdate
		runningStoreUpdates  []*types.PathAndUpdate
		NotOnlyNewOrUpdated  bool // it negated when used in the call, usually we want it to be true
		nonRevertive         bool
	}{
		{
			name:          "DoubleKey - Delete Single item",
			intentName:    owner2,
			intentPrio:    prio10,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				d := &sdcio_schema.Device{
					Doublekey: map[sdcio_schema.SdcioModel_Doublekey_Key]*sdcio_schema.SdcioModel_Doublekey{
						{
							Key1: "k11.1",
							Key2: "k21.2",
						}: {
							Key1:    ygot.String("k11.1"),
							Key2:    ygot.String("k21.2"),
							Mandato: ygot.String("TheMandatoryValueOther"),
							Cont: &sdcio_schema.SdcioModel_Doublekey_Cont{
								Value1: ygot.String("containerval1.1"),
								Value2: ygot.String("containerval1.2"),
							},
						},
						{
							Key1: "k12.1",
							Key2: "k22.2",
						}: {
							Key1:    ygot.String("k12.1"),
							Key2:    ygot.String("k22.2"),
							Mandato: ygot.String("TheMandatoryValue2"),
							Cont: &sdcio_schema.SdcioModel_Doublekey_Cont{
								Value1: ygot.String("containerval2.1"),
								Value2: ygot.String("containerval2.2"),
							},
						},
					},
				}
				return ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
			},
			runningStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(
					&sdcpb.Path{Elem: []*sdcpb.PathElem{
						sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
						sdcpb.NewPathElem("key1", nil),
					}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k11.1"), consts.RunningValuesPrio, consts.RunningIntentName, 0),
				),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("key2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k21.2"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("mandato", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValue1"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.1"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.2"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("key1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k11.1"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("key2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k21.3"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("mandato", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValue1"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.1"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.2"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("key1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k12.1"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("key2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k22.2"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("mandato", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValue2"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval2.1"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval2.2"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
			},

			expectedDeletes: []string{
				"/doublekey[key1=k11.1][key2=k21.3]",
			},

			expectedModify: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("mandato", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValueOther"), prio10, owner2, 0)),
			},

			expectedOwnerUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("mandato", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValueOther"), prio10, owner2, 0)),
			},
			expectedOwnerDeletes: []string{
				"/doublekey[key1=k11.1][key2=k21.3]/key1",
				"/doublekey[key1=k11.1][key2=k21.3]/key2",
				"/doublekey[key1=k11.1][key2=k21.3]/mandato",
				"/doublekey[key1=k11.1][key2=k21.3]/cont/value1",
				"/doublekey[key1=k11.1][key2=k21.3]/cont/value2",
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("key1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k11.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("key2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k21.2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("mandato", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValue1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("key1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k11.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("key2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k21.3"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("mandato", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValue1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("key1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k12.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("key2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k22.2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("mandato", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValue2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval2.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval2.2"), prio10, owner2, 0)),
			},
		},
		{
			name:          "DoubleKey - New Data",
			intentName:    owner2,
			intentPrio:    prio10,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				d := &sdcio_schema.Device{
					Doublekey: map[sdcio_schema.SdcioModel_Doublekey_Key]*sdcio_schema.SdcioModel_Doublekey{
						{
							Key1: "k11.1",
							Key2: "k21.2",
						}: {
							Key1:    ygot.String("k11.1"),
							Key2:    ygot.String("k21.2"),
							Mandato: ygot.String("TheMandatoryValue1"),
							Cont: &sdcio_schema.SdcioModel_Doublekey_Cont{
								Value1: ygot.String("containerval1.1"),
								Value2: ygot.String("containerval1.2"),
							},
						},
						{
							Key1: "k12.1",
							Key2: "k22.2",
						}: {
							Key1:    ygot.String("k12.1"),
							Key2:    ygot.String("k22.2"),
							Mandato: ygot.String("TheMandatoryValue2"),
							Cont: &sdcio_schema.SdcioModel_Doublekey_Cont{
								Value1: ygot.String("containerval2.1"),
								Value2: ygot.String("containerval2.2"),
							},
						},
						{
							Key1: "k11.1",
							Key2: "k21.3",
						}: {
							Key1:    ygot.String("k11.1"),
							Key2:    ygot.String("k21.3"),
							Mandato: ygot.String("TheMandatoryValue1"),
							Cont: &sdcio_schema.SdcioModel_Doublekey_Cont{
								Value1: ygot.String("containerval1.1"),
								Value2: ygot.String("containerval1.2"),
							},
						},
					},
				}
				return ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
			},
			expectedModify: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("key1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k11.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("key2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k21.2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("mandato", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValue1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("key1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k11.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("key2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k21.3"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("mandato", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValue1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("key1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k12.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("key2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k22.2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("mandato", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValue2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval2.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval2.2"), prio10, owner2, 0)),
			},

			expectedOwnerUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("key1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k11.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("key2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k21.2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("mandato", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValue1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("key1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k11.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("key2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k21.3"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("mandato", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValue1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k11.1", "key2": "k21.3"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval1.2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("key1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k12.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("key2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("k22.2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("mandato", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("TheMandatoryValue2"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value1", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval2.1"), prio10, owner2, 0)),

				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("doublekey", map[string]string{"key1": "k12.1", "key2": "k22.2"}),
					sdcpb.NewPathElem("cont", nil),
					sdcpb.NewPathElem("value2", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("containerval2.2"), prio10, owner2, 0)),
			},

			intendedStoreUpdates: []*types.PathAndUpdate{},
		},
		{
			name:          "Simple add to root path",
			intentName:    owner1,
			intentPrio:    prio10,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				d := &sdcio_schema.Device{
					Interface: map[string]*sdcio_schema.SdcioModel_Interface{},
				}
				d.Interface["ethernet-1/1"] = &sdcio_schema.SdcioModel_Interface{
					Name:        ygot.String("ethernet-1/1"),
					Description: ygot.String("MyDescription"),
				}
				return ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
			},

			expectedModify: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio10, owner1, 0)),
			},
			expectedOwnerUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio10, owner1, 0)),
			},
			intendedStoreUpdates: nil,
		},
		{
			name:          "Simple add with a specific path",
			intentName:    owner1,
			intentPrio:    prio10,
			intentReqPath: &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", nil)}},

			intentReqValue: func() (string, error) {
				i := &sdcio_schema.SdcioModel_Interface{
					Name:        ygot.String("ethernet-1/1"),
					Description: ygot.String("MyDescription"),
				}
				return ygot.EmitJSON(i, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
			},
			expectedModify: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio10, owner1, 0)),
			},
			expectedOwnerUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio10, owner1, 0)),
			},
			intendedStoreUpdates: nil,
		},
		{
			name:          "Add with existing better prio same intent name",
			intentName:    owner1,
			intentPrio:    prio10,
			intentReqPath: &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", nil)}},
			intentReqValue: func() (string, error) {
				i := &sdcio_schema.SdcioModel_Interface{
					Name:        ygot.String("ethernet-1/1"),
					Description: ygot.String("MyDescription"),
				}
				return ygot.EmitJSON(i, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
			},
			expectedModify: []*types.PathAndUpdate{
				// Right now, although the value stays the same, but the priority changes, we'll receive an update for these values.
				// This maybe needs to be mitigated, but is not considered harmfull atm.
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio10, owner1, 0)),
			},
			expectedOwnerUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio10, owner1, 0)),
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio5, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio5, owner1, 0)),
			},
		},
		{
			name:          "Delete the highes priority values, making shadowed values become active",
			intentName:    owner1,
			intentPrio:    prio5,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				return "{}", nil
			},
			intentDelete: true,
			expectedModify: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescriptionOwner2"), prio10, owner2, 0)),
			},
			expectedOwnerDeletes: []string{
				"/interface[name=ethernet-1/1]/name",
				"/interface[name=ethernet-1/1]/description",
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio5, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio5, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescriptionOwner2"), prio10, owner2, 0)),
			},
		},
		{
			name:          "Delete - aggregate branch via keys",
			intentName:    owner2,
			intentPrio:    prio10,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				return "{}", nil
			},
			intentDelete: true,
			expectedOwnerDeletes: []string{
				"/interface[name=ethernet-1/1]/name",
				"/interface[name=ethernet-1/1]/description",
				"/interface[name=ethernet-1/1]/admin-state",
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescriptionOwner2"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("admin-state", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("enable"), prio10, owner2, 0)),
			},
		},
		{
			name:          "Delete - aggregate branch via keys, multiple entries (different keys)",
			intentName:    owner2,
			intentPrio:    prio10,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				d := &sdcio_schema.Device{
					Interface: map[string]*sdcio_schema.SdcioModel_Interface{
						"ethernet-1/1": {
							Name:        ygot.String("ethernet-1/1"),
							Description: ygot.String("MyNonappliedDescription"),
						},
					},
				}
				return ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
			},
			intentDelete:        true,
			runningStoreUpdates: []*types.PathAndUpdate{
				// cache.NewUpdate([]string{"interface", "ethernet-1/1", "name"}, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner2, 0),
				// cache.NewUpdate([]string{"interface", "ethernet-1/1", "description"}, testhelper.GetStringTvProto("MyDescriptionOwner2"), prio10, owner2, 0),
				// cache.NewUpdate([]string{"interface", "ethernet-1/1", "admin-state"}, testhelper.GetStringTvProto("enable"), prio10, owner2, 0),
				// cache.NewUpdate([]string{"interface", "ethernet-1/2", "name"}, testhelper.GetStringTvProto("ethernet-1/2"), prio10, owner2, 0),
				// cache.NewUpdate([]string{"interface", "ethernet-1/2", "description"}, testhelper.GetStringTvProto("MyDescriptionOwner2"), prio10, owner2, 0),
				// cache.NewUpdate([]string{"interface", "ethernet-1/2", "admin-state"}, testhelper.GetStringTvProto("enable"), prio10, owner2, 0),
				// cache.NewUpdate([]string{"interface", "ethernet-1/3", "name"}, testhelper.GetStringTvProto("ethernet-1/3"), prio10, owner2, 0),
				// cache.NewUpdate([]string{"interface", "ethernet-1/3", "description"}, testhelper.GetStringTvProto("MyDescriptionOwner2"), prio10, owner2, 0),
				// cache.NewUpdate([]string{"interface", "ethernet-1/3", "admin-state"}, testhelper.GetStringTvProto("enable"), prio10, owner2, 0),
			},
			expectedOwnerDeletes: []string{
				"/interface[name=ethernet-1/1]/admin-state",
				"/interface[name=ethernet-1/2]/name",
				"/interface[name=ethernet-1/2]/description",
				"/interface[name=ethernet-1/2]/admin-state",
				"/interface[name=ethernet-1/3]/name",
				"/interface[name=ethernet-1/3]/description",
				"/interface[name=ethernet-1/3]/admin-state",
			},
			expectedOwnerUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyNonappliedDescription"), prio10, owner2, 0)),
			},
			expectedModify: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyNonappliedDescription"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner2, 0)),
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescriptionOwner2"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("admin-state", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("enable"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/2"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescriptionOwner2"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}), sdcpb.NewPathElem("admin-state", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("enable"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/3"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/3"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/3"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescriptionOwner2"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/3"}), sdcpb.NewPathElem("admin-state", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("enable"), prio10, owner2, 0)),
			},
		},
		{
			name:          "Add lower precedence intent, every value already shadowed",
			intentName:    owner2,
			intentPrio:    prio10,
			intentReqPath: &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", nil)}},
			intentReqValue: func() (string, error) {
				i := &sdcio_schema.SdcioModel_Interface{
					Name:        ygot.String("ethernet-1/1"),
					Description: ygot.String("MyNonappliedDescription"),
				}
				return ygot.EmitJSON(i, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
			},
			runningStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
			},
			expectedOwnerUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyNonappliedDescription"), prio10, owner2, 0)),
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio5, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio5, owner1, 0)),
			},
		},
		{
			name:          "choices delete",
			intentReqPath: &sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", nil)}},
			intentReqValue: func() (string, error) {
				i := &sdcio_schema.SdcioModel_Interface{
					Name:        ygot.String("ethernet-1/1"),
					Description: ygot.String("MyDescription"),
				}
				return ygot.EmitJSON(i, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
			},
			intentPrio: 10,
			intentName: owner1,
			runningStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("choices", nil), sdcpb.NewPathElem("case1", nil), sdcpb.NewPathElem("case-elem", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Foobar"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
			},
			expectedOwnerUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio10, owner1, 0)),
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("choices", nil), sdcpb.NewPathElem("case1", nil), sdcpb.NewPathElem("case-elem", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Foobar"), prio10, owner1, 0)),
			},
			expectedModify: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("name", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}), sdcpb.NewPathElem("description", nil)}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio10, owner1, 0)),
			},
			expectedDeletes: []string{
				"/choices",
			},
			expectedOwnerDeletes: []string{
				"/choices/case1/case-elem",
			},
		},
		{
			name:          "Mixed, new entry, higher and lower precedence",
			intentName:    owner2,
			intentPrio:    prio10,
			intentReqPath: nil,

			intentReqValue: func() (string, error) {
				d := &sdcio_schema.Device{
					Interface: map[string]*sdcio_schema.SdcioModel_Interface{},
				}
				d.Interface["ethernet-1/1"] = &sdcio_schema.SdcioModel_Interface{
					Name:        ygot.String("ethernet-1/1"),
					Description: ygot.String("MyOtherDescription"),
					Subinterface: map[uint32]*sdcio_schema.SdcioModel_Interface_Subinterface{
						1: {
							Index:       ygot.Uint32(1),
							Description: ygot.String("Subinterface Desc"),
						},
					},
				}

				d.Interface["ethernet-1/2"] = &sdcio_schema.SdcioModel_Interface{
					Name:        ygot.String("ethernet-1/2"),
					Description: ygot.String("MyOtherDescription"),
					Subinterface: map[uint32]*sdcio_schema.SdcioModel_Interface_Subinterface{
						1: {
							Index:       ygot.Uint32(1),
							Description: ygot.String("Subinterface Desc"),
						},
					},
				}
				return ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
			},
			runningStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/2"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Owner3 Description"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "2"}),
					sdcpb.NewPathElem("index", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetUIntTvProto(2), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "2"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Subinterface Desc"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
			},
			expectedModify: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("index", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetUIntTvProto(1), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Subinterface Desc"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/2"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyOtherDescription"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("index", nil),
				}, IsRootBased: true}, types.NewUpdate(nil, testhelper.GetUIntTvProto(1), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Subinterface Desc"), prio10, owner2, 0)),
			},
			expectedOwnerUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyOtherDescription"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("index", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetUIntTvProto(1), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Subinterface Desc"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/2"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyOtherDescription"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("index", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetUIntTvProto(1), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Subinterface Desc"), prio10, owner2, 0)),
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio5, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio5, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/2"), prio15, owner3, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Owner3 Description"), prio15, owner3, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "2"}),
					sdcpb.NewPathElem("index", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetUIntTvProto(2), prio15, owner3, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "2"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Subinterface Desc"), prio15, owner3, 0)),
			},
		},
		{
			name:                "Mixed, new entry, higher and lower precedence. notOnlyUpdated set to TRUE",
			intentName:          owner2,
			intentPrio:          prio10,
			intentReqPath:       nil,
			NotOnlyNewOrUpdated: true,

			intentReqValue: func() (string, error) {
				d := &sdcio_schema.Device{
					Interface: map[string]*sdcio_schema.SdcioModel_Interface{},
				}
				d.Interface["ethernet-1/1"] = &sdcio_schema.SdcioModel_Interface{
					Name:        ygot.String("ethernet-1/1"),
					Description: ygot.String("MyOtherDescription"),
					Subinterface: map[uint32]*sdcio_schema.SdcioModel_Interface_Subinterface{
						1: {
							Index:       ygot.Uint32(1),
							Description: ygot.String("Subinterface Desc"),
						},
					},
				}

				d.Interface["ethernet-1/2"] = &sdcio_schema.SdcioModel_Interface{
					Name:        ygot.String("ethernet-1/2"),
					Description: ygot.String("MyOtherDescription"),
					Subinterface: map[uint32]*sdcio_schema.SdcioModel_Interface_Subinterface{
						1: {
							Index:       ygot.Uint32(1),
							Description: ygot.String("Subinterface Desc"),
						},
					},
				}
				return ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
			},
			runningStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/2"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Owner3 Description"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "2"}),
					sdcpb.NewPathElem("index", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetUIntTvProto(1), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "2"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Subinterface Desc"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
			},
			expectedModify: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio5, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio5, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("index", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetUIntTvProto(1), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Subinterface Desc"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/2"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyOtherDescription"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("index", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetUIntTvProto(1), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Subinterface Desc"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "2"}),
					sdcpb.NewPathElem("index", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetUIntTvProto(1), prio15, owner3, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "2"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Subinterface Desc"), prio15, owner3, 0)),
			},
			expectedOwnerUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyOtherDescription"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("index", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetUIntTvProto(1), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Subinterface Desc"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/2"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyOtherDescription"), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("index", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetUIntTvProto(1), prio10, owner2, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Subinterface Desc"), prio10, owner2, 0)),
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/1"), prio5, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/1"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("MyDescription"), prio5, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("name", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("ethernet-1/2"), prio15, owner3, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Owner3 Description"), prio15, owner3, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "2"}),
					sdcpb.NewPathElem("index", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetUIntTvProto(1), prio15, owner3, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("interface", map[string]string{"name": "ethernet-1/2"}),
					sdcpb.NewPathElem("subinterface", map[string]string{"index": "2"}),
					sdcpb.NewPathElem("description", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("Subinterface Desc"), prio15, owner3, 0)),
			},
		},
		{
			name:          "ChoiceCase - new highest case",
			intentName:    owner2,
			intentPrio:    prio10,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				d := &sdcio_schema.Device{
					Choices: &sdcio_schema.SdcioModel_Choices{
						Case2: &sdcio_schema.SdcioModel_Choices_Case2{
							Log: ygot.Bool(true),
						},
					},
				}
				return ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
			},
			expectedModify: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case2", nil),
					sdcpb.NewPathElem("log", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, TypedValueTrue, prio10, owner2, 0)),
			},
			expectedDeletes: []string{
				"/choices/case1",
			},
			expectedOwnerUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case2", nil),
					sdcpb.NewPathElem("log", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, TypedValueTrue, prio10, owner2, 0)),
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("case-elem", nil),
					sdcpb.NewPathElem("elem", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("case1-content"), prio15, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("log", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, TypedValueFalse, prio15, owner1, 0)),
			},
			runningStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("case-elem", nil),
					sdcpb.NewPathElem("elem", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("case1-content"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("log", nil),
				}, IsRootBased: true}, types.NewUpdate(nil, TypedValueFalse, consts.RunningValuesPrio, consts.RunningIntentName, 0)),
			},
		},
		{
			name:          "ChoiceCase - old highest case",
			intentName:    owner2,
			intentPrio:    prio10,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				d := &sdcio_schema.Device{
					Choices: &sdcio_schema.SdcioModel_Choices{
						Case2: &sdcio_schema.SdcioModel_Choices_Case2{
							Log: ygot.Bool(true),
						},
					},
				}
				return ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
			},
			expectedModify: []*types.PathAndUpdate{
				// no mods expected
			},
			expectedOwnerUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case2", nil),
					sdcpb.NewPathElem("log", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, TypedValueTrue, prio10, owner2, 0)),
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("case-elem", nil),
					sdcpb.NewPathElem("elem", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("case1-content"), prio5, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("log", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, TypedValueFalse, prio5, owner1, 0)),
			},
			runningStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("case-elem", nil),
					sdcpb.NewPathElem("elem", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("case1-content"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("log", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, TypedValueFalse, consts.RunningValuesPrio, consts.RunningIntentName, 0)),
			},
		},
		{
			name:          "ChoiceCase - add first case",
			intentName:    owner2,
			intentPrio:    prio10,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				d := &sdcio_schema.Device{
					Choices: &sdcio_schema.SdcioModel_Choices{
						Case2: &sdcio_schema.SdcioModel_Choices_Case2{
							Log: ygot.Bool(true),
						},
					},
				}
				return ygot.EmitJSON(d, &ygot.EmitJSONConfig{
					Format:         ygot.RFC7951,
					SkipValidation: false,
				})
			},
			expectedModify: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case2", nil),
					sdcpb.NewPathElem("log", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, TypedValueTrue, prio10, owner2, 0)),
			},
			expectedOwnerUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case2", nil),
					sdcpb.NewPathElem("log", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, TypedValueTrue, prio10, owner2, 0)),
			},
			intendedStoreUpdates: []*types.PathAndUpdate{},
			runningStoreUpdates:  []*types.PathAndUpdate{},
		},
		{
			name:          "ChoiceCase - orphan delete of a case absent from the device",
			intentName:    owner1,
			intentPrio:    prio5,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				return "{}", nil
			},
			intentDelete: true,
			onlyIntended: true,
			expectedOwnerDeletes: []string{
				"/choices/case1/case-elem/elem",
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("case-elem", nil),
					sdcpb.NewPathElem("elem", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("case1-content"), prio5, owner1, 0)),
			},
			runningStoreUpdates: []*types.PathAndUpdate{},
		},
		{
			name:          "ChoiceCase - orphan delete of a case present on the device",
			intentName:    owner1,
			intentPrio:    prio5,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				return "{}", nil
			},
			intentDelete: true,
			onlyIntended: true,
			expectedOwnerDeletes: []string{
				"/choices/case1/case-elem/elem",
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("case-elem", nil),
					sdcpb.NewPathElem("elem", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("case1-content"), prio5, owner1, 0)),
			},
			runningStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("case-elem", nil),
					sdcpb.NewPathElem("elem", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("case1-content"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
			},
		},
		{
			name:          "ChoiceCase - orphan delete of a case while the device holds another case",
			intentName:    owner1,
			intentPrio:    prio5,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				return "{}", nil
			},
			intentDelete: true,
			onlyIntended: true,
			expectedOwnerDeletes: []string{
				"/choices/case1/case-elem/elem",
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("case-elem", nil),
					sdcpb.NewPathElem("elem", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("case1-content"), prio5, owner1, 0)),
			},
			runningStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case2", nil),
					sdcpb.NewPathElem("log", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, TypedValueTrue, consts.RunningValuesPrio, consts.RunningIntentName, 0)),
			},
		},
		{
			name:          "ChoiceCase - orphan delete of a case does not shadow a remaining intent's case",
			intentName:    owner1,
			intentPrio:    prio5,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				return "{}", nil
			},
			intentDelete: true,
			onlyIntended: true,
			expectedModify: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case2", nil),
					sdcpb.NewPathElem("log", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, TypedValueTrue, prio10, owner2, 0)),
			},
			expectedDeletes: []string{
				"/choices/case1",
			},
			expectedOwnerDeletes: []string{
				"/choices/case1/case-elem/elem",
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("case-elem", nil),
					sdcpb.NewPathElem("elem", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("case1-content"), prio5, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case2", nil),
					sdcpb.NewPathElem("log", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, TypedValueTrue, prio10, owner2, 0)),
			},
			runningStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("case-elem", nil),
					sdcpb.NewPathElem("elem", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("case1-content"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
			},
		},
		{
			name:          "ChoiceCase - delete of a case absent from the device",
			intentName:    owner1,
			intentPrio:    prio5,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				return "{}", nil
			},
			intentDelete: true,
			expectedOwnerDeletes: []string{
				"/choices/case1/case-elem/elem",
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("case-elem", nil),
					sdcpb.NewPathElem("elem", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("case1-content"), prio5, owner1, 0)),
			},
			runningStoreUpdates: []*types.PathAndUpdate{},
		},
		{
			name:          "ChoiceCase - delete of a case absent from the device activates a remaining intent's case",
			intentName:    owner1,
			intentPrio:    prio5,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				return "{}", nil
			},
			intentDelete: true,
			expectedModify: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case2", nil),
					sdcpb.NewPathElem("log", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, TypedValueTrue, prio10, owner2, 0)),
			},
			expectedOwnerDeletes: []string{
				"/choices/case1/case-elem/elem",
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case1", nil),
					sdcpb.NewPathElem("case-elem", nil),
					sdcpb.NewPathElem("elem", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, testhelper.GetStringTvProto("case1-content"), prio5, owner1, 0)),
				types.NewPathAndUpdate(&sdcpb.Path{Elem: []*sdcpb.PathElem{
					sdcpb.NewPathElem("choices", nil),
					sdcpb.NewPathElem("case2", nil),
					sdcpb.NewPathElem("log", nil),
				}, IsRootBased: true},
					types.NewUpdate(nil, TypedValueTrue, prio10, owner2, 0)),
			},
			runningStoreUpdates: []*types.PathAndUpdate{},
		},
		{
			name:          "ChoiceCase in list entry - delete of an entry absent from the device",
			intentName:    owner1,
			intentPrio:    prio5,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				return "{}", nil
			},
			intentDelete: true,
			expectedOwnerDeletes: []string{
				"/choice-list[name=apn-10]/name",
				"/choice-list[name=apn-10]/ipv4/address",
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(choiceListPath("apn-10", "name"),
					types.NewUpdate(nil, testhelper.GetStringTvProto("apn-10"), prio5, owner1, 0)),
				types.NewPathAndUpdate(choiceListPath("apn-10", "ipv4", "address"),
					types.NewUpdate(nil, testhelper.GetStringTvProto("10.0.0.1"), prio5, owner1, 0)),
			},
			runningStoreUpdates: []*types.PathAndUpdate{},
		},
		{
			name:          "ChoiceCase in list entry - delete of an entry present on the device",
			intentName:    owner1,
			intentPrio:    prio5,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				return "{}", nil
			},
			intentDelete: true,
			expectedDeletes: []string{
				"/choice-list[name=apn-10]",
			},
			expectedOwnerDeletes: []string{
				"/choice-list[name=apn-10]/name",
				"/choice-list[name=apn-10]/ipv4/address",
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(choiceListPath("apn-10", "name"),
					types.NewUpdate(nil, testhelper.GetStringTvProto("apn-10"), prio5, owner1, 0)),
				types.NewPathAndUpdate(choiceListPath("apn-10", "ipv4", "address"),
					types.NewUpdate(nil, testhelper.GetStringTvProto("10.0.0.1"), prio5, owner1, 0)),
			},
			runningStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(choiceListPath("apn-10", "name"),
					types.NewUpdate(nil, testhelper.GetStringTvProto("apn-10"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
				types.NewPathAndUpdate(choiceListPath("apn-10", "ipv4", "address"),
					types.NewUpdate(nil, testhelper.GetStringTvProto("10.0.0.1"), consts.RunningValuesPrio, consts.RunningIntentName, 0)),
			},
		},
		{
			name:          "ChoiceCase in list entry - orphan delete of an entry absent from the device",
			intentName:    owner1,
			intentPrio:    prio5,
			intentReqPath: nil,
			intentReqValue: func() (string, error) {
				return "{}", nil
			},
			intentDelete: true,
			onlyIntended: true,
			expectedOwnerDeletes: []string{
				"/choice-list[name=apn-10]/name",
				"/choice-list[name=apn-10]/ipv4/address",
			},
			intendedStoreUpdates: []*types.PathAndUpdate{
				types.NewPathAndUpdate(choiceListPath("apn-10", "name"),
					types.NewUpdate(nil, testhelper.GetStringTvProto("apn-10"), prio5, owner1, 0)),
				types.NewPathAndUpdate(choiceListPath("apn-10", "ipv4", "address"),
					types.NewUpdate(nil, testhelper.GetStringTvProto("10.0.0.1"), prio5, owner1, 0)),
			},
			runningStoreUpdates: []*types.PathAndUpdate{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// create a gomock controller
			controller := gomock.NewController(t)
			defer controller.Finish()

			ctx := context.Background()

			sc, schema, err := testhelper.InitSDCIOSchema()
			if err != nil {
				t.Fatal(err)
			}
			scb := schemaClient.NewSchemaClientBound(schema, sc)
			tc := tree.NewTreeContext(scb, pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0)))

			root, err := tree.NewTreeRoot(ctx, tc)
			if err != nil {
				t.Error(err)
			}

			jconfStr, err := tt.intentReqValue()
			if err != nil {
				t.Error(err)
			}

			var jsonConfAny any
			err = json.Unmarshal([]byte(jconfStr), &jsonConfAny)
			if err != nil {
				t.Error(err)
			}

			existingFlag := types.NewUpdateInsertFlags()

			// add intended content
			err = root.AddUpdatesRecursive(ctx, tt.intendedStoreUpdates, existingFlag)
			if err != nil {
				t.Error(err)
			}

			// add running content
			err = root.AddUpdatesRecursive(ctx, tt.runningStoreUpdates, existingFlag)
			if err != nil {
				t.Error(err)
			}

			sharedTaskPool := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			ownerDeleteMarker := processors.NewOwnerDeleteMarker(&processors.OwnerDeleteMarkerProcessorParams{Owner: tt.intentName, OnlyIntended: tt.onlyIntended})
			err = ownerDeleteMarker.Run(root.Entry, sharedTaskPool)
			if err != nil {
				t.Error(err)
				return
			}

			newFlag := types.NewUpdateInsertFlags().SetNewFlag()

			sharedPool := pool.NewSharedTaskPool(ctx, runtime.GOMAXPROCS(0))
			_, err = root.ImportConfig(ctx, tt.intentReqPath, jsonImporter.NewJsonTreeImporter(jsonConfAny, tt.intentName, tt.intentPrio, tt.nonRevertive), newFlag, sharedPool)
			if err != nil {
				t.Error(err)
			}

			fmt.Println(root.String())
			err = root.FinishInsertionPhase(ctx)
			if err != nil {
				t.Error(err)
			}
			fmt.Println(root.String())

			validationResult, _ := validation.Validate(ctx, root.Entry, validationConfig, sharedPool)

			fmt.Printf("Validation Errors:\n%v\n", strings.Join(validationResult.ErrorsStr(), "\n"))
			fmt.Printf("Tree:%s\n", root.String())

			// get the updates that are meant to be send down towards the device
			updates := root.GetHighestPrecedence(!tt.NotOnlyNewOrUpdated)
			if diff := testhelper.DiffUpdates(tt.expectedModify, updates.ToUpdateSlice()); diff != "" {
				t.Errorf("root.GetHighestPrecedence(%t) mismatch (-want +got):\n%s", !tt.NotOnlyNewOrUpdated, diff)
			}

			// get the deletes that are meant to be send down towards the device
			deletes, err := root.GetDeletes()
			if err != nil {
				t.Error(err)
			}

			deletePathSlice := make(sdcpb.Paths, 0, len(deletes))
			for _, del := range deletes {
				deletePathSlice = append(deletePathSlice, del.SdcpbPath())
			}

			if diff := testhelper.DiffStringSlice(tt.expectedDeletes, deletePathSlice.ToXPathSlice(), true); diff != "" {
				t.Errorf("root.GetDeletes() mismatch (-want +got):\n%s", diff)
			}

			// get the updates that are meant to be send down towards the cache (INTENDED)
			updatesOwner := root.GetUpdatesForOwner(tt.intentName)
			if diff := testhelper.DiffUpdates(tt.expectedOwnerUpdates, updatesOwner); diff != "" {
				t.Errorf("root.GetUpdatesForOwner mismatch (-want +got):\n%s", diff)
			}

			// get the deletes that are meant to be send down towards the cache (INTENDED)
			deletesOwner := root.GetDeletesForOwner(tt.intentName)
			if diff := testhelper.DiffStringSlice(tt.expectedOwnerDeletes, deletesOwner.ToXPathSlice(), true); diff != "" {
				t.Errorf("root.GetDeletesForOwner mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
