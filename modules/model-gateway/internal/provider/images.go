package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/model-gateway/internal/gen"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
	"os"
	"strconv"
)

// ServiceProviderContext只为media服务读取使用MG身份，不改本域原付费归属。
func ServiceProviderContext(ctx context.Context, op OperationContext) context.Context {
	op.CallerService = "model-gateway"
	op.Actor = platform.AuthContext{Kind: "service", SubjectID: "model-gateway", SiteID: op.Actor.SiteID, Grants: []string{}, ExpiresAt: op.Deadline}
	return platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op)
}
func AuthorizeImages(ctx context.Context, op OperationContext, messages []gen.GatewayMessage) (_ map[string]int, caught error) {
	defer try.Return(&caught)
	versions := make(map[string]int)
	options := try.Value(gatewayruntime.ExecutionDependencies())
	for _, message := range messages {
		if message.Parts == nil {
			continue
		}
		for _, part := range *message.Parts {
			if part.Kind == "text" {
				continue
			}
			asset := try.Value(MediaPartAsset(part))
			key := ImageKey(asset)
			if _, exists := versions[key]; exists {
				continue
			}
			try.RejectIf(options.Media == nil || options.Validators["MediaReadAssetResult"] == nil, platform.CodeDependencyUnavailable, false, "视觉资源权威未装配")
			raw := try.Value(options.Media.ReadAsset(ServiceProviderContext(ctx, op), asset.AssetId))
			var response struct {
				Asset struct {
					Ref struct {
						AssetID   string `json:"assetId"`
						Version   int    `json:"version"`
						Hash      string `json:"sha256"`
						MediaType string `json:"mediaType"`
						ByteSize  int    `json:"byteSize"`
					} `json:"ref"`
					SiteID string `json:"siteId"`
					State  string `json:"state"`
				} `json:"asset"`
			}
			try.RejectIf(options.Validators["MediaReadAssetResult"](raw) != nil || json.Unmarshal(raw, &response) != nil, platform.CodeIntegrityError, false, "视觉资源元数据不符合权威合同")
			ref := response.Asset.Ref
			if response.Asset.SiteID != op.Actor.SiteID || response.Asset.State != "ready" || ref.AssetID != asset.AssetId || ref.Hash != asset.Sha256 || ref.MediaType != asset.MediaType || ref.ByteSize != asset.ByteSize || ref.Version < 0 {
				if os.Getenv("NW_DEBUG") != "" {
					fmt.Fprintf(os.Stderr, "视觉资源核对不符 站点=%s/%s 状态=%s 引用=%+v 请求=%+v\n", response.Asset.SiteID, op.Actor.SiteID, response.Asset.State, ref, asset)
				}
				return nil, platform.NewError(platform.CodeStaleResult, false, "视觉资源内容、身份或授权已变化")
			}
			versions[key] = ref.Version
		}
	}
	return versions, nil
}
func LoadImages(ctx context.Context, op OperationContext, messages []gen.GatewayMessage, versions map[string]int) (_ map[string][]byte, caught error) {
	defer try.Return(&caught)
	result := make(map[string][]byte)
	options := try.Value(gatewayruntime.ExecutionDependencies())
	total := 0
	for _, message := range messages {
		if message.Parts == nil {
			continue
		}
		for _, part := range *message.Parts {
			if part.Kind == "text" {
				continue
			}
			asset := try.Value(MediaPartAsset(part))
			key := ImageKey(asset)
			if _, exists := result[key]; exists {
				continue
			}
			version, exists := versions[key]
			try.RejectIf(!exists, platform.CodeIntegrityError, false, "视觉资源没有accepted时固定的授权版本")
			try.RejectIf(asset.ByteSize < 1 || asset.ByteSize > 24<<20 || total+asset.ByteSize > 24<<20, platform.CodeBudgetExceeded, false, "内联视觉资源超过32MiB请求编码预算")
			try.RejectIf(options.MediaBytes == nil, platform.CodeDependencyUnavailable, false, "视觉资源字节权威未装配")
			response := try.Value(options.MediaBytes.ReadAssetBytes(ServiceProviderContext(ctx, op), asset.AssetId, url.Values{"version": {strconv.Itoa(version)}}))
			data := try.Value(ReadImageBytes(response, asset))
			result[key] = data
			total += len(data)
		}
	}
	return result, nil
}
func ReadImageBytes(response *http.Response, asset gen.AssetRef) (_ []byte, caught error) {
	defer try.Return(&caught)
	try.RejectIf(response == nil || response.Body == nil, platform.CodeIntegrityError, false, "视觉资源响应缺少正文")
	defer response.Body.Close()
	try.RejectIf(response.StatusCode != http.StatusOK, platform.CodeStaleResult, false, "视觉资源未返回完整授权字节")
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	try.RejectIf(err != nil || mediaType != asset.MediaType, platform.CodeIntegrityError, false, "视觉资源实际MIME不一致")
	data, err := io.ReadAll(io.LimitReader(response.Body, int64(asset.ByteSize)+1))
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, false, "视觉资源字节读取未完成")
	try.RejectIf(len(data) != asset.ByteSize || platform.HashBytes(data) != asset.Sha256, platform.CodeIntegrityError, false, "视觉资源实际字节/hash不一致")
	try.RejectIf(asset.MediaType == "application/pdf" && !bytes.HasPrefix(data, []byte("%PDF-")), platform.CodeIntegrityError, false, "原生PDF字节头不符合MIME，不能伪装其他附件")
	return data, nil
}

// MediaPartAsset仅接受真实图像或原生PDF引用，不将附件伪装成图像。
func MediaPartAsset(part gen.GatewayPart) (gen.AssetRef, error) {
	if part.Kind == "image" && part.Image != nil {
		return *part.Image, nil
	}
	if part.Kind == "file" && part.File != nil {
		if part.File.MediaType != "application/pdf" {
			return gen.AssetRef{}, platform.NewError(platform.CodeUnsupportedCapability, false, "当前原生文件仅支持application/pdf")
		}
		return *part.File, nil
	}
	return gen.AssetRef{}, platform.NewError(platform.CodeIntegrityError, false, "媒体片段缺少对应的唯一固定资源引用")
}
