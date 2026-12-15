package validation

import (
	"context"
	"fmt"
	"math"

	"github.com/sdcio/data-server/pkg/tree/api"
	"github.com/sdcio/data-server/pkg/tree/ops"
	"github.com/sdcio/data-server/pkg/tree/types"
	"github.com/sdcio/logger"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
)

func validateMinMaxElements(ctx context.Context, e api.Entry, resultChan chan<- *types.ValidationResultEntry, stats *types.ValidationStats) {
	var contSchema *sdcpb.ContainerSchema
	if contSchema = e.GetSchema().GetContainer(); contSchema == nil {
		// if it is not a container, return
		return
	}
	if len(contSchema.GetKeys()) == 0 {
		// if it is not a list, return
		return
	}

	intMin := int(contSchema.GetMinElements())
	intMax := int(contSchema.GetMaxElements())

	// early exit if no specific min/max defined
	if intMin <= 0 && intMax <= 0 {
		return
	}

	// get all the childs, skipping the key levels
	childs, err := ops.GetListChilds(e)
	if err != nil {
		logger.FromContext(ctx).Error(err, "min/max-elements check skipped", "path", e.SdcpbPath().ToXPath(false))
		return
	}

	if len(childs) < intMin {
		sendToOwners(resultChan, findingOwners(e), fmt.Errorf("Min-Elements violation on %s expected %d actual %d", e.SdcpbPath().ToXPath(false), intMin, len(childs)), types.ValidationResultEntryTypeError)
	}
	if intMax > 0 && len(childs) > intMax {
		sendToOwners(resultChan, findingOwners(e), fmt.Errorf("Max-Elements violation on %s expected %d actual %d", e.SdcpbPath().ToXPath(false), intMax, len(childs)), types.ValidationResultEntryTypeError)
	}
	stats.Add(types.StatTypeMinMaxElementsList, 1)
}

// validateLeafListMinMaxAttributes validates the Min-, and Max-Elements attribute of the Entry if it is a Leaflists.
func validateLeafListMinMaxAttributes(_ context.Context, e api.Entry, resultChan chan<- *types.ValidationResultEntry, stats *types.ValidationStats) {
	if schema := e.GetSchema().GetLeaflist(); schema != nil {
		if schema.GetMinElements() > 0 || schema.GetMaxElements() < math.MaxUint64 {
			if lv := e.GetLeafVariants().GetRemaining(); lv != nil {
				tv := lv.Value()

				if val := tv.GetLeaflistVal(); val != nil {
					// check minelements if set
					if schema.GetMinElements() > 0 && len(val.GetElement()) < int(schema.GetMinElements()) {
						sendToOwners(resultChan, leafOwners(e, lv), fmt.Errorf("leaflist %s defines %d min-elements but only %d elements are present", e.SdcpbPath().ToXPath(false), schema.MinElements, len(val.GetElement())), types.ValidationResultEntryTypeError)
					}
					// check maxelements if set
					if uint64(len(val.GetElement())) > uint64(schema.GetMaxElements()) {
						sendToOwners(resultChan, leafOwners(e, lv), fmt.Errorf("leaflist %s defines %d max-elements but %d elements are present", e.SdcpbPath().ToXPath(false), schema.GetMaxElements(), len(val.GetElement())), types.ValidationResultEntryTypeError)
					}
				}
				stats.Add(types.StatTypeMinMaxElementsLeaflist, 1)
			}
		}
	}
}
