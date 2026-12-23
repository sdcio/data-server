package validation

import (
	"context"
	"testing"

	mockTreeEntry "github.com/sdcio/data-server/mocks/mocktreeentry"
	"github.com/sdcio/data-server/pkg/tree/api"
	"github.com/sdcio/data-server/pkg/tree/types"
	"go.uber.org/mock/gomock"
)

func TestValidateMandatoryOnInstance_moduleQualifiedChildMapKey(t *testing.T) {
	ctrl := gomock.NewController(t)

	parent := mockTreeEntry.NewMockEntry(ctrl)
	mandatoryChild := mockTreeEntry.NewMockEntry(ctrl)

	id := api.NodeIdentity{Local: "mandato", Module: "sdcio_model"}
	childs := map[string]api.Entry{
		id.MapKey(): mandatoryChild,
	}

	parent.EXPECT().GetChilds(types.DescendMethodActiveChilds).Return(childs)
	mandatoryChild.EXPECT().RemainsToExist().Return(true)

	resultChan := make(chan *types.ValidationResultEntry, 1)
	validateMandatoryOnInstance(context.Background(), parent, []string{"mandato"}, "", resultChan)
	close(resultChan)

	if len(resultChan) != 0 {
		t.Fatalf("expected no mandatory errors, got %#v", <-resultChan)
	}
}
