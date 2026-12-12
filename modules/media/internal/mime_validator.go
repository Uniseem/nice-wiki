package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

type SniffAssetTypeInput struct {
	UploadID         Identifier `json:"uploadId"`
	ClaimedMediaType string     `json:"claimedMediaType"`
}

type SniffAssetTypeResult struct {
	MediaType string `json:"mediaType"`
	Animated  bool   `json:"animated"`
	Kind      string `json:"kind"`
	Width     *int   `json:"width"`
	Height    *int   `json:"height"`
}

const maxMetadataBytes = 16 << 20

// SniffAssetType 读取签名、容器元数据和图片尺寸，不解码像素或视频帧。
func SniffAssetType(ctx context.Context, op OperationContext, input SniffAssetTypeInput) (result SniffAssetTypeResult, caught error) {
	defer try.Return(&caught)
	s, ok := currentBlobStore().(*localBlobStore)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, true, "媒体私有存储未装配")
	record, found := try.Pair(readUploadRow(ctx, s.db, input.UploadID, s.validateUpload))
	try.RejectIf(!found, platform.CodeNotFound, false, "上传不存在")
	reader := try.Value(s.OpenUpload(ctx, input.UploadID))
	defer reader.Close()
	file := reader.(*os.File)
	info, err := file.Stat()
	try.Detail(err, mapMediaDBError, "读取上传大小失败")
	result.Kind = string(record.session.Kind)
	if result.Kind == "attachment" {
		result.MediaType = "application/octet-stream"
		return result, nil
	}
	head := make([]byte, 512)
	n, readErr := file.ReadAt(head, 0)
	try.RejectIf(readErr != nil && !errors.Is(readErr, io.EOF), platform.CodeValidation, false, "读取上传签名失败")
	head = head[:n]
	ext := strings.ToLower(filepath.Ext(record.session.OriginalName))
	trimmed := bytes.TrimSpace(head)
	if result.Kind == "drawing_scene" {
		try.RejectIf(ext != ".excalidraw" && ext != ".json", platform.CodeValidation, false, "画板场景须使用excalidraw或json扩展")
		try.RejectIf(!bytes.HasPrefix(trimmed, []byte("{")), platform.CodeValidation, false, "画板场景不是JSON对象")
		result.MediaType = "application/vnd.excalidraw+json"
		return result, nil
	}
	if ext == ".svg" || result.Kind == "drawing_svg" || bytes.HasPrefix(trimmed, []byte("<svg")) || bytes.HasPrefix(trimmed, []byte("<?xml")) {
		try.RejectIf(ext != ".svg" || (result.Kind != "image" && result.Kind != "drawing_svg"), platform.CodeValidation, false, "SVG签名、类别与扩展不一致")
		result.MediaType = "image/svg+xml"
		return result, nil
	}
	result.MediaType = detectMediaType(head)
	if err := validateMediaExtension(ext, result.MediaType, result.Kind); err != nil {
		return result, err
	}
	var width, height int
	switch result.MediaType {
	case "image/png":
		width, height, result.Animated, err = inspectPNG(ctx, file, info.Size())
	case "image/jpeg":
		var config image.Config
		config, _, err = image.DecodeConfig(io.LimitReader(chunkContextReader{ctx, file}, maxMetadataBytes))
		width, height = config.Width, config.Height
		if err == nil {
			var tail [2]byte
			if _, tailErr := file.ReadAt(tail[:], info.Size()-2); tailErr != nil || tail != [2]byte{0xff, 0xd9} {
				err = invalidMedia("JPEG缺少结束标记")
			}
		}
	case "image/gif":
		width, height, result.Animated, err = inspectGIF(ctx, file, info.Size())
	case "image/webp":
		width, height, result.Animated, err = inspectWebP(ctx, file, info.Size())
	case "image/avif":
		_, result.Animated, err = inspectBrands(file, info.Size())
		if err == nil {
			width, height, err = inspectBMFF(ctx, file, info.Size(), true)
		}
	case "video/mp4":
		_, _, err = inspectBMFF(ctx, file, info.Size(), false)
	case "video/webm":
		err = inspectWebM(ctx, file, info.Size())
	}
	try.Check(err)
	if strings.HasPrefix(result.MediaType, "image/") {
		try.RejectIf(width < 1 || height < 1 || width > 100000 || height > 100000, platform.CodeValidation, false, "图片尺寸不受支持")
		result.Width, result.Height = &width, &height
	}
	return result, nil
}

func invalidMedia(message string) error {
	return platform.NewError(platform.CodeValidation, false, "%s", message)
}

func detectMediaType(head []byte) string {
	switch {
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return "image/webp"
	case len(head) >= 12 && string(head[4:8]) == "ftyp":
		if bytes.Contains(head[8:], []byte("avif")) || bytes.Contains(head[8:], []byte("avis")) {
			return "image/avif"
		}
		return "video/mp4"
	case len(head) >= 4 && bytes.Equal(head[:4], []byte{0x1a, 0x45, 0xdf, 0xa3}):
		return "video/webm"
	default:
		return http.DetectContentType(head)
	}
}

func validateMediaExtension(ext, mediaType, kind string) error {
	var extensions []string
	switch mediaType {
	case "image/png":
		extensions = []string{".png"}
	case "image/jpeg":
		extensions = []string{".jpg", ".jpeg", ".jpe"}
	case "image/gif":
		extensions = []string{".gif"}
	case "image/webp":
		extensions = []string{".webp"}
	case "image/avif":
		extensions = []string{".avif", ".avifs"}
	case "video/mp4":
		extensions = []string{".mp4"}
	case "video/webm":
		extensions = []string{".webm"}
	default:
		return invalidMedia("资源格式不受支持；图片使用PNG/JPEG/GIF/WebP/AVIF，视频使用MP4或WebM")
	}
	if (kind == "video") != strings.HasPrefix(mediaType, "video/") {
		return invalidMedia("资源类别与字节格式不一致")
	}
	for _, allowed := range extensions {
		if ext == allowed {
			return nil
		}
	}
	return invalidMedia("资源签名与扩展不一致")
}

func readMediaSection(r io.ReaderAt, size int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(io.NewSectionReader(r, 0, size), maxMetadataBytes+1))
	if err != nil || int64(len(raw)) > maxMetadataBytes {
		return nil, invalidMedia("媒体元数据不可读或超过上限")
	}
	return raw, nil
}

func inspectPNG(ctx context.Context, r io.ReaderAt, size int64) (_ int, _ int, _ bool, caught error) {
	defer try.Return(&caught)
	try.Check(ctx.Err())
	raw, err := readMediaSection(r, size)
	try.Check(err)
	try.RejectIf(len(raw) < 45 || !bytes.Equal(raw[:8], []byte("\x89PNG\r\n\x1a\n")), platform.CodeValidation, false, "PNG头部不完整")
	config, _, err := image.DecodeConfig(bytes.NewReader(raw))
	try.Check(err)
	try.RejectIf(string(raw[12:16]) != "IHDR" || !bytes.Contains(raw, []byte("IDAT")), platform.CodeValidation, false, "PNG缺少图像块")
	try.RejectIf(len(raw) < 12 || !bytes.Equal(raw[len(raw)-8:], []byte("IEND\xaeB`\x82")), platform.CodeValidation, false, "PNG缺少有效结尾")
	return config.Width, config.Height, bytes.Contains(raw, []byte("acTL")), nil
}

func inspectGIF(ctx context.Context, r io.ReaderAt, size int64) (_ int, _ int, _ bool, caught error) {
	defer try.Return(&caught)
	try.Check(ctx.Err())
	raw, err := readMediaSection(r, size)
	try.Check(err)
	try.RejectIf(len(raw) < 14 || raw[len(raw)-1] != 0x3b, platform.CodeValidation, false, "GIF缺少有效结尾")
	config, _, err := image.DecodeConfig(bytes.NewReader(raw))
	try.Check(err)
	frames := bytes.Count(raw, []byte{0x2c})
	return config.Width, config.Height, frames > 1, nil
}

func inspectWebP(ctx context.Context, r io.ReaderAt, size int64) (_ int, _ int, _ bool, caught error) {
	defer try.Return(&caught)
	try.Check(ctx.Err())
	var header [12]byte
	try.Value(r.ReadAt(header[:], 0))
	try.RejectIf(string(header[:4]) != "RIFF" || string(header[8:]) != "WEBP" || int64(binary.LittleEndian.Uint32(header[4:]))+8 != size, platform.CodeValidation, false, "WebP长度或签名不一致")
	width, height, frames, payload := 0, 0, 0, false
	for offset := int64(12); offset+8 <= size; {
		var chunk [8]byte
		try.Value(r.ReadAt(chunk[:], offset))
		length := int64(binary.LittleEndian.Uint32(chunk[4:]))
		try.RejectIf(length > size-offset-8, platform.CodeValidation, false, "WebP块超出边界")
		payloadStart := offset + 8
		switch string(chunk[:4]) {
		case "VP8X":
			try.RejectIf(offset != 12 || length != 10, platform.CodeValidation, false, "WebP扩展头不合法")
			var p [10]byte
			try.Value(r.ReadAt(p[:], payloadStart))
			width = 1 + int(p[4]) + int(p[5])<<8 + int(p[6])<<16
			height = 1 + int(p[7]) + int(p[8])<<8 + int(p[9])<<16
		case "VP8 ":
			var p [10]byte
			try.Value(r.ReadAt(p[:], payloadStart))
			if width == 0 {
				width = int(binary.LittleEndian.Uint16(p[6:8]) & 0x3fff)
				height = int(binary.LittleEndian.Uint16(p[8:10]) & 0x3fff)
			}
			payload = true
		case "VP8L":
			var p [5]byte
			try.Value(r.ReadAt(p[:], payloadStart))
			if width == 0 {
				bits := binary.LittleEndian.Uint32(p[1:])
				width, height = int(bits&0x3fff)+1, int((bits>>14)&0x3fff)+1
			}
			payload = true
		case "ANMF":
			frames++
		}
		offset = payloadStart + length + length&1
		try.RejectIf(offset <= payloadStart || offset > size, platform.CodeValidation, false, "WebP块对齐越界")
	}
	try.RejectIf(width < 1 || height < 1 || (frames == 0 && !payload) || (frames > 0 && width == 0), platform.CodeValidation, false, "WebP缺少图像或动画帧")
	return width, height, frames > 0, nil
}

type mediaBox struct {
	kind       string
	start, end int64
}

func readMediaBox(r io.ReaderAt, offset, end int64) (_ mediaBox, caught error) {
	defer try.Return(&caught)
	var header [16]byte
	try.RejectIf(end-offset < 8, platform.CodeValidation, false, "媒体box头被截断")
	try.Value(r.ReadAt(header[:8], offset))
	length := int64(binary.BigEndian.Uint32(header[:4]))
	headerSize := int64(8)
	if length == 1 {
		try.RejectIf(end-offset < 16, platform.CodeValidation, false, "媒体扩展box头被截断")
		try.Value(r.ReadAt(header[8:], offset+8))
		length = int64(binary.BigEndian.Uint64(header[8:]))
		headerSize = 16
	} else if length == 0 {
		length = end - offset
	}
	try.RejectIf(length < headerSize || length > end-offset, platform.CodeValidation, false, "媒体box边界不合法")
	return mediaBox{string(header[4:8]), offset + headerSize, offset + length}, nil
}

func inspectBrands(r io.ReaderAt, size int64) (_ bool, _ bool, caught error) {
	defer try.Return(&caught)
	box := try.Value(readMediaBox(r, 0, size))
	try.RejectIf(box.kind != "ftyp" || box.end-box.start < 4 || box.end-box.start > 4096, platform.CodeValidation, false, "媒体品牌头不合法")
	brands, err := readMediaSection(io.NewSectionReader(r, box.start, box.end-box.start), box.end-box.start)
	try.Check(err)
	return bytes.Contains(brands, []byte("avif")) || bytes.Contains(brands, []byte("avis")), bytes.Contains(brands, []byte("avis")), nil
}

// inspectBMFF 只核对 AVIF 尺寸或 MP4 主容器；编码播放能力由浏览器决定。
func inspectBMFF(ctx context.Context, r io.ReaderAt, size int64, avif bool) (int, int, error) {
	width, height, data, metadata := 0, 0, false, false
	var walk func(int64, int64, int) error
	walk = func(start, end int64, depth int) error {
		if depth > 8 || ctx.Err() != nil {
			return invalidMedia("媒体容器嵌套超限或检查已取消")
		}
		for offset := start; offset+8 <= end; {
			box, err := readMediaBox(r, offset, end)
			if err != nil {
				return err
			}
			switch box.kind {
			case "mdat", "idat":
				data = true
			case "moov":
				metadata = true
			case "meta":
				if err := walk(box.start+4, box.end, depth+1); err != nil {
					return err
				}
			case "ispe":
				if box.end-box.start != 12 {
					return invalidMedia("AVIF尺寸头不完整")
				}
				var p [8]byte
				if _, err := r.ReadAt(p[:], box.start+4); err != nil {
					return invalidMedia("AVIF尺寸读取失败")
				}
				width, height = int(binary.BigEndian.Uint32(p[:4])), int(binary.BigEndian.Uint32(p[4:]))
			}
			offset = box.end
		}
		return nil
	}
	if err := walk(0, size, 0); err != nil {
		return 0, 0, err
	}
	if avif && (width < 1 || height < 1) {
		return 0, 0, invalidMedia("AVIF缺少尺寸声明")
	}
	if !avif && (!data || !metadata) {
		return 0, 0, invalidMedia("MP4缺少数据或元数据容器")
	}
	return width, height, nil
}

func inspectWebM(ctx context.Context, r io.ReaderAt, size int64) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var header [4]byte
	if _, err := r.ReadAt(header[:], 0); err != nil || !bytes.Equal(header[:], []byte{0x1a, 0x45, 0xdf, 0xa3}) {
		return invalidMedia("WebM头部不合法")
	}
	raw, err := readMediaSection(io.NewSectionReader(r, 0, min(size, 1<<20)), min(size, 1<<20))
	if err != nil || !bytes.Contains(raw, []byte("webm")) || !bytes.Contains(raw, []byte{0x1f, 0x43, 0xb6, 0x75}) {
		return invalidMedia("WebM缺少类型或帧容器")
	}
	return nil
}
