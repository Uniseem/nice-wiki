// Package chunk 提供索引入库前的确定性文本处理规则。
package chunk

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
)

// ContextBatch 是一次背景短句调用：一组连续片段，以及给模型参考的“全文目录 + 所在章节原文”。
type ContextBatch struct {
	Chunks  []gen.Chunk
	Context string
}

// 一批最多的片段数（与 EnrichChunkContext 的上限一致），目录最多占的字节数。
const (
	contextBatchChunks  = 16
	contextOutlineBytes = 4000
)

// section 是正文里一个标题到下一个标题之间的内容；文档开头没有标题的部分也算一节。
type section struct {
	heading string
	chunks  []int // 属于这一节的片段下标（按文内顺序）
}

// PlanContextBatches 把片段按章节分批：连续片段凑成一批（最多 16 段），只要“目录 + 涉及章节的原文”放得进 room 给出的字节数；
// 一节原文本身放不下时，只取这批片段前后相邻的片段原文。room 由调用方按背景模型窗口、提示词和这批片段本身的大小算出。
// source 是发布正文树（JSON），用来认出标题和每个块属于哪一节；读不出来时整篇当作一节。
func PlanContextBatches(source string, chunks []gen.Chunk, room func(batch []gen.Chunk) int) []ContextBatch {
	sections, owner := splitSections(source, chunks)
	headings := []string{}
	for _, s := range sections {
		if s.heading != "" {
			headings = append(headings, s.heading)
		}
	}
	outline := ""
	if len(headings) > 0 {
		outline = clipBytes("全文目录：\n"+strings.Join(headings, "\n"), contextOutlineBytes) + "\n\n"
	}
	sectionText := func(index int, from, to int) string {
		var text strings.Builder
		if heading := sections[index].heading; heading != "" {
			text.WriteString("## " + heading + "\n")
		}
		for _, i := range sections[index].chunks[from:to] {
			text.WriteString(chunks[i].Text)
			text.WriteString("\n")
		}
		return text.String()
	}
	// contextFor 给一批片段组出参考原文：先试整节，放不下就以这批片段为中心向两边扩展同节片段。
	contextFor := func(batch []int) string {
		limit := room(pick(chunks, batch))
		var full strings.Builder
		full.WriteString(outline)
		seen := map[int]bool{}
		for _, i := range batch {
			if !seen[owner[i]] {
				seen[owner[i]] = true
				full.WriteString(sectionText(owner[i], 0, len(sections[owner[i]].chunks)))
			}
		}
		if full.Len() <= limit {
			return full.String()
		}
		home := sections[owner[batch[0]]].chunks
		first, last := position(home, batch[0]), position(home, batch[len(batch)-1])
		from, to := first, last+1
		for {
			grown := false
			if from > 0 && len(outline)+len(sectionText(owner[batch[0]], from-1, to)) <= limit {
				from--
				grown = true
			}
			if to < len(home) && len(outline)+len(sectionText(owner[batch[0]], from, to+1)) <= limit {
				to++
				grown = true
			}
			if !grown {
				break
			}
		}
		return clipBytes(outline+sectionText(owner[batch[0]], from, to), max(limit, 0))
	}
	// fits 判断一批片段的整节原文能不能放下；放不下也允许单独成批（由 contextFor 截取）。
	fits := func(batch []int) bool {
		size := len(outline)
		seen := map[int]bool{}
		for _, i := range batch {
			if !seen[owner[i]] {
				seen[owner[i]] = true
				size += len(sectionText(owner[i], 0, len(sections[owner[i]].chunks)))
			}
		}
		return size <= room(pick(chunks, batch))
	}
	batches := []ContextBatch{}
	current := []int{}
	flush := func() {
		if len(current) > 0 {
			batches = append(batches, ContextBatch{Chunks: pick(chunks, current), Context: contextFor(current)})
			current = []int{}
		}
	}
	for i := range chunks {
		next := append(append([]int{}, current...), i)
		// 换到新的一节且整节放不下，或已满 16 段，就先把这一批发出去；同一节内放不下的由 contextFor 截取。
		if len(current) > 0 && (len(current) == contextBatchChunks || (owner[i] != owner[current[len(current)-1]] && !fits(next)) || room(pick(chunks, next)) <= len(outline)) {
			flush()
			next = []int{i}
		}
		current = next
	}
	flush()
	return batches
}

// splitSections 按正文树顶层的标题切节，返回各节和每个片段所属的节；块不在树里的片段跟随前一个片段。
func splitSections(source string, chunks []gen.Chunk) ([]section, []int) {
	type node struct {
		Type    string         `json:"type"`
		Attrs   map[string]any `json:"attrs"`
		Text    string         `json:"text"`
		Content []node         `json:"content"`
	}
	var root node
	sections := []section{{}}
	blockSection := map[string]int{}
	if json.Unmarshal([]byte(source), &root) == nil {
		var text func(n node) string
		text = func(n node) string {
			parts := []string{n.Text}
			for _, child := range n.Content {
				parts = append(parts, text(child))
			}
			return strings.Join(parts, "")
		}
		var mark func(n node, index int)
		mark = func(n node, index int) {
			if id, ok := n.Attrs["blockId"].(string); ok {
				blockSection[id] = index
			}
			for _, child := range n.Content {
				mark(child, index)
			}
		}
		for _, top := range root.Content {
			if top.Type == "heading" {
				if heading := strings.TrimSpace(text(top)); heading != "" {
					sections = append(sections, section{heading: clipBytes(heading, 200)})
				}
			}
			mark(top, len(sections)-1)
		}
	}
	owner := make([]int, len(chunks))
	for i, value := range chunks {
		index, ok := blockSection[value.Block.BlockId]
		if !ok && i > 0 {
			index = owner[i-1]
		}
		owner[i] = index
		sections[index].chunks = append(sections[index].chunks, i)
	}
	return sections, owner
}

func pick(chunks []gen.Chunk, indexes []int) []gen.Chunk {
	result := make([]gen.Chunk, len(indexes))
	for i, index := range indexes {
		result[i] = chunks[index]
	}
	return result
}

func position(values []int, value int) int {
	for i, v := range values {
		if v == value {
			return i
		}
	}
	return 0
}

// clipBytes 按 UTF-8 字节截断，不切开多字节字符。
func clipBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

// ContextRoom 算出一批片段之外还能放多少字节参考原文：按网关的估算口径（libs/platform 的 EstimateInputTokens）
// 让整次请求留在背景模型窗口的九成以内。
func ContextRoom(window int, fixed []string, batch []gen.Chunk) int {
	if window <= 0 {
		return 0
	}
	used := 0
	for _, text := range fixed {
		used += len(text)
	}
	used += len(ContextRequestBatch(batch))
	// 四条消息（任务说明、记忆、参考原文、片段）：EstimateInputTokens(bytes, 4) ≤ window*0.9 ⇔ bytes ≤ (window*0.9/1.2 - 4*32)*2。
	return (window*3/4-4*32)*2 - used
}

// ContextRequestBatch 是一批片段发给模型的 JSON（与 EnrichChunkContext 发出的一致）。
func ContextRequestBatch(batch []gen.Chunk) string {
	items := make([]struct {
		ID   string `json:"chunkId"`
		Text string `json:"text"`
	}, len(batch))
	for i, value := range batch {
		items[i].ID = value.ChunkId
		items[i].Text = value.Text
	}
	raw, _ := json.Marshal(items)
	return string(raw)
}

// SourceBlock 已按固定预处理版本规范化。TokenEnds 由所选嵌入模型的
// tokenizer 提供每个 token 排他 UTF-8 字节终点，不推测模型分词。
type SourceBlock struct {
	Block              gen.BlockRef  `json:"block"`
	Normalized         string        `json:"normalized"`
	SourceOffsets      []int         `json:"sourceOffsets"`
	SourceByteEnd      int           `json:"sourceByteEnd"`
	SourceByteStart    int           `json:"sourceByteStart"`
	SourcePath         string        `json:"sourcePath,omitempty"`
	TokenEnds          []int         `json:"tokenEnds"`
	ContextVersionHash string        `json:"contextVersionHash"`
	Asset              *gen.AssetRef `json:"asset,omitempty"`
}
type SplitChunksInput struct {
	BuildID       string                   `json:"buildId"`
	Document      gen.PublishedRevisionRef `json:"document"`
	Blocks        []SourceBlock            `json:"blocks"`
	ChunkTokens   int                      `json:"chunkTokens"`
	OverlapTokens int                      `json:"overlapTokens"`
	Cursor        *SplitCursor             `json:"cursor,omitempty"`
}
type SplitCursor struct {
	BlockIndex int `json:"blockIndex"`
	TokenIndex int `json:"tokenIndex"`
	Ordinal    int `json:"ordinal"`
}
type SplitChunksResult struct {
	Chunks     []gen.Chunk  `json:"chunks"`
	NextCursor *SplitCursor `json:"nextCursor,omitempty"`
}

// SplitChunks 不跨源块或权限合并；长块按模型 token 边界切分并完整保留来源映射。
func SplitChunks(ctx context.Context, op OperationContext, input SplitChunksInput) (_ SplitChunksResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.ChunkTokens < 128 || input.ChunkTokens > 1024 || input.OverlapTokens < 0 || input.OverlapTokens > 128 || input.OverlapTokens >= input.ChunkTokens, platform.CodeValidation, false, "分块或重叠预算不合法")
	result := SplitChunksResult{Chunks: make([]gen.Chunk, 0)}
	seen := make(map[string]bool)
	cursor := SplitCursor{}
	if input.Cursor != nil {
		cursor = *input.Cursor
	}
	try.RejectIf(cursor.BlockIndex < 0 || cursor.BlockIndex > len(input.Blocks) || cursor.TokenIndex < 0 || cursor.Ordinal < 0, platform.CodeValidation, false, "分块游标不合法")
	for blockIndex, source := range input.Blocks {
		identity, _ := platform.CanonicalJSON([]any{source.Block, source.SourcePath, source.SourceByteStart, source.SourceByteEnd})
		key := platform.HashBytes(identity)
		try.RejectIf(source.Block.Document != input.Document || seen[key] || len(source.SourceOffsets) != len(source.Normalized) || !utf8.ValidString(source.Normalized) || source.SourceByteStart < 0 || source.SourceByteStart > source.SourceByteEnd, platform.CodeIntegrityError, false, "源片段身份或偏移映射不一致")
		seen[key] = true
		if source.Normalized == "" {
			try.RejectIf(len(source.TokenEnds) != 0, platform.CodeIntegrityError, false, "空源片段含分词边界")
			continue
		}
		end := 0
		for _, next := range source.TokenEnds {
			// BPE token可切开UTF8码点；只要求真实字节覆盖，不能伪造rune=token。
			try.RejectIf(next <= end || next > len(source.Normalized), platform.CodeIntegrityError, false, "模型分词字节边界不合法")
			end = next
		}
		try.RejectIf(end != len(source.Normalized), platform.CodeIntegrityError, false, "模型分词未覆盖完整片段")
		for j, offset := range source.SourceOffsets {
			try.RejectIf(offset < source.SourceByteStart || offset >= source.SourceByteEnd || (j > 0 && offset < source.SourceOffsets[j-1]), platform.CodeIntegrityError, false, "原片段偏移不是有效单调映射")
		}
		if blockIndex < cursor.BlockIndex {
			continue
		}
		first := 0
		if blockIndex == cursor.BlockIndex {
			first = cursor.TokenIndex
		}
		try.RejectIf(first > len(source.TokenEnds), platform.CodeValidation, false, "分块游标超出原分词范围")
		for first < len(source.TokenEnds) {
			startByte := 0
			if first > 0 {
				startByte = source.TokenEnds[first-1]
			}
			try.RejectIf(startByte < len(source.Normalized) && !utf8.RuneStart(source.Normalized[startByte]), platform.CodeIntegrityError, false, "分块游标不在完整UTF8边界")
			last := min(first+input.ChunkTokens, len(source.TokenEnds))
			for last > first {
				at := source.TokenEnds[last-1]
				if at-startByte <= 65536 && (at == len(source.Normalized) || utf8.RuneStart(source.Normalized[at])) {
					break
				}
				last--
			}
			try.RejectIf(last == first, platform.CodeValidation, false, "模型分词无法在分块字节预算内保持完整UTF8")
			endByte := source.TokenEnds[last-1]
			text := source.Normalized[startByte:endByte]
			endOffset := source.SourceByteEnd
			next := sort.Search(len(source.SourceOffsets), func(j int) bool { return source.SourceOffsets[j] > source.SourceOffsets[endByte-1] })
			if next < len(source.SourceOffsets) {
				endOffset = source.SourceOffsets[next]
			}
			legacy := struct {
				Block      gen.BlockRef
				Asset      *gen.AssetRef
				Context    string
				Start, End int
				TextHash   string
			}{source.Block, source.Asset, source.ContextVersionHash, startByte, endByte, platform.HashBytes([]byte(text))}
			encoded, _ := platform.CanonicalJSON(legacy)
			var sourcePath *string
			if source.SourcePath != "" {
				path := source.SourcePath
				sourcePath = &path
				encoded, _ = platform.CanonicalJSON(struct {
					Identity               any
					SourcePath             string
					SourceStart, SourceEnd int
				}{legacy, path, source.SourceByteStart, source.SourceByteEnd})
			}
			result.Chunks = append(result.Chunks, gen.Chunk{ChunkId: "chunk." + platform.HashBytes(encoded), Document: input.Document, Block: source.Block, Ordinal: cursor.Ordinal + len(result.Chunks), ChunkHash: platform.HashBytes([]byte(text)), Text: text, TokenCount: last - first, ByteStart: source.SourceOffsets[startByte], ByteEnd: endOffset, SourceOffsets: append([]int{}, source.SourceOffsets[startByte:endByte]...), SourcePath: sourcePath, Asset: source.Asset})
			nextToken := max(first+1, last-input.OverlapTokens)
			for nextToken < last {
				at := source.TokenEnds[nextToken-1]
				if at == len(source.Normalized) || utf8.RuneStart(source.Normalized[at]) {
					break
				}
				nextToken++
			}
			if len(result.Chunks) == 256 {
				nextBlock := blockIndex
				if last == len(source.TokenEnds) {
					nextBlock++
					nextToken = 0
				}
				if nextBlock < len(input.Blocks) {
					result.NextCursor = &SplitCursor{BlockIndex: nextBlock, TokenIndex: nextToken, Ordinal: cursor.Ordinal + len(result.Chunks)}
				}
				return result, nil
			}
			if last == len(source.TokenEnds) {
				break
			}
			first = nextToken
		}
	}
	return result, nil
}

const (
	maxNormalizedSourceBytes = 4 << 20
	maxNormalizedSourceRunes = 1 << 20
	normalizeBudget          = 5 * time.Second
)

// OperationContext 是服务间调用的可信操作上下文。
type OperationContext = platform.OperationContext

// NormalizeSourceInput 是规范化纯文本的封闭输入。
type NormalizeSourceInput struct {
	Source               string `json:"source"`
	PreprocessingVersion string `json:"preprocessingVersion"`
	StartByte            int64  `json:"startByte,omitempty"`
}

// NormalizeSourceResult 是规范化文本及其源 UTF-8 字节偏移映射。
// SourceOffsets[i] 是 Normalized 的第 i 个 UTF-8 字节对应的原文起点。
type NormalizeSourceResult struct {
	Normalized      string  `json:"normalized"`
	SourceOffsets   []int64 `json:"sourceOffsets"`
	SourceStartByte int64   `json:"sourceStartByte"`
	SourceByteEnd   int64   `json:"sourceByteEnd"`
	NextByte        *int64  `json:"nextByte,omitempty"`
}

// NormalizeSource 对真实源叶执行固定NFKC和换行统一，并在稳定源边界返回有界片段。
// 非空NextByte必须续读，不能把首片冒充整个原叶的规范化结果。
//
// 处理只作用于派生的检索文本，不改变 content 的人工正文。规范化按
// norm.Iter 的稳定边界进行，每个输出字节都保留其来源片段的最早原始
// UTF-8 偏移；因此组合字符和兼容字符折叠时不会丢失引用位置。
func NormalizeSource(ctx context.Context, op OperationContext, input NormalizeSourceInput) (_ NormalizeSourceResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(ctx == nil, platform.CodeValidation, false, "规范化上下文缺失")
	// 截止 = min(ctx deadline, op.deadline, 本函数 5000ms)（合同步骤5）。
	limit := time.Now().Add(normalizeBudget)
	if op.Deadline != "" {
		deadline, err := platform.ParseTimestamp(op.Deadline)
		try.RejectIf(err != nil, platform.CodeValidation, false, "规范化截止时间不合法")
		if deadline.Before(limit) {
			limit = deadline
		}
	}
	ctx, cancel := context.WithDeadline(ctx, limit)
	defer cancel()
	try.Check(checkContext(ctx))
	try.RejectIf(!validBoundedText(input.Source) || input.StartByte < 0 || input.StartByte > int64(len(input.Source)), platform.CodeValidation, false, "规范化正文不合法")
	try.RejectIf(!validBoundedText(input.PreprocessingVersion), platform.CodeValidation, false, "预处理版本不合法")

	canonical, sourceMap := try.Pair(canonicalizeLineEndings(input.Source))

	var iterator norm.Iter
	iterator.InitString(norm.NFKC, string(canonical))
	normalized := make([]byte, 0, len(canonical))
	offsets := make([]int64, 0, min(len(canonical), maxNormalizedSourceBytes))
	sourceEnd := input.StartByte
	runeCount := 0
	var nextByte *int64
	for !iterator.Done() {
		try.Check(checkContext(ctx))

		start := iterator.Pos()
		segment := iterator.Next()
		end := iterator.Pos()
		try.RejectIf(start < 0 || end <= start || end > len(sourceMap), platform.CodeUnsupportedSchema, false, "规范化边界不合法")

		sourceOffset := sourceMap[start]
		for _, candidate := range sourceMap[start:end] {
			if candidate < sourceOffset {
				sourceOffset = candidate
			}
		}
		rawEnd := int64(len(input.Source))
		if end < len(sourceMap) {
			rawEnd = sourceMap[end]
		}
		if rawEnd <= input.StartByte {
			continue
		}
		try.RejectIf(sourceOffset < input.StartByte, platform.CodeValidation, false, "规范化游标不在真实稳定边界")
		segmentRunes := utf8.RuneCount(segment)
		if len(normalized) > maxNormalizedSourceBytes-len(segment) || runeCount > maxNormalizedSourceRunes-segmentRunes {
			try.RejectIf(len(normalized) == 0, platform.CodeValidation, false, "单规范化段超过有界分词预算")
			next := sourceOffset
			nextByte = &next
			break
		}
		sourceEnd = rawEnd
		runeCount += segmentRunes

		normalized = append(normalized, segment...)
		for range segment {
			offsets = append(offsets, sourceOffset)
		}
	}

	try.RejectIf((len(normalized) == 0 && input.StartByte != int64(len(input.Source))) || len(normalized) != len(offsets) || !utf8.Valid(normalized), platform.CodeUnsupportedSchema, false, "规范化结果不合法")
	try.Check(checkContext(ctx))
	return NormalizeSourceResult{
		Normalized:      string(normalized),
		SourceOffsets:   offsets,
		SourceStartByte: input.StartByte, SourceByteEnd: sourceEnd, NextByte: nextByte,
	}, nil
}

func validBoundedText(value string) bool {
	return len(value) >= 1 && len(value) <= 8<<20 && utf8.ValidString(value)
}

func canonicalizeLineEndings(source string) (_ []byte, _ []int64, caught error) {
	defer try.Return(&caught)
	canonical := make([]byte, 0, len(source))
	sourceMap := make([]int64, 0, len(source))
	for position := 0; position < len(source); {
		try.RejectIf(!utf8.FullRuneInString(source[position:]), platform.CodeUnsupportedSchema, false, "正文 UTF-8 编码不完整")
		runeValue, width := utf8.DecodeRuneInString(source[position:])
		try.RejectIf(runeValue == utf8.RuneError && width == 1, platform.CodeUnsupportedSchema, false, "正文 UTF-8 编码不合法")

		if runeValue == '\r' {
			sourceOffset := int64(position)
			if position+width < len(source) && source[position+width] == '\n' {
				position += width + 1
			} else {
				position += width
			}
			canonical = append(canonical, '\n')
			sourceMap = append(sourceMap, sourceOffset)
			continue
		}

		encoded := source[position : position+width]
		canonical = append(canonical, encoded...)
		for range width {
			sourceMap = append(sourceMap, int64(position))
		}
		position += width
	}
	return canonical, sourceMap, nil
}

func checkContext(ctx context.Context) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(ctx == nil, platform.CodeValidation, false, "规范化上下文缺失")
	select {
	case <-ctx.Done():
		try.RejectIf(ctx.Err() == context.DeadlineExceeded, platform.CodeDeadlineExceeded, true, "规范化已超过截止时间")
		return platform.NewError(platform.CodeCancelled, true, "规范化已取消")
	default:
		return nil
	}
}
