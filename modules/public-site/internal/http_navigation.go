package publicsite

import (
	"context"
	"encoding/json"
	"fmt"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

type HandleNavigationInput struct {
	Locale    string
	DataEpoch string
}
type HandleNavigationResult struct {
	Status int              `json:"status"`
	Tree   []NavigationNode `json:"tree"`
	ETag   string           `json:"etag"`
}

// HandleNavigation 每次都读取权威；HTTP 绑定可在此完成之后处理 If-None-Match。
func HandleNavigation(ctx context.Context, op platform.OperationContext, in HandleNavigationInput) (_ HandleNavigationResult, caught error) {
	defer try.Return(&caught)
	navigation := try.Value(BuildNavigation(ctx, op, BuildNavigationInput{in.Locale, in.DataEpoch, 10000}))
	encoded, err := json.Marshal(navigation)
	try.RejectIf(err != nil, platform.CodeInternal, false, "NAVIGATION_ENCODING_FAILED")
	return HandleNavigationResult{200, navigation.Tree, fmt.Sprintf("\"%s\"", platform.HashBytes(encoded))}, nil
}
