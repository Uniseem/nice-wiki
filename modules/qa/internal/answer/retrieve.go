package answer

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/admission"
	"nice-wiki/modules/qa/internal/gen"
	"nice-wiki/modules/qa/internal/normalize"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

type RetrieveEvidenceInput struct {
	TurnID     string                    `json:"turnId"`
	Normalized string                    `json:"normalized"`
	Policy     gen.TypesQaPolicy         `json:"policy"`
	Embedding  *qaruntime.QueryEmbedding `json:"embedding,omitempty"`
	Language   string                    `json:"language"`
	// SkipRerank 为真时知识检索不调用重排模型（访客全文搜索），按关键词与向量融合后的排名选材。
	SkipRerank  bool `json:"skipRerank,omitempty"`
	LexicalOnly bool `json:"-"`
	// Select 是材料筛选：给出候选片段，返回要保留的片段 ID；nil 表示原样使用。
	Select func([]EvidenceCandidate) []string `json:"-"`
}

// EvidenceCandidate 是交给材料筛选的一段候选材料；Document 和 BlockID 用来找它的英文译文。
type EvidenceCandidate struct {
	ChunkID, Text string
	Document      gen.PublishedRevisionRef
	BlockID       string
}
type RetrieveEvidenceResult struct {
	Citations        []gen.Citation `json:"citations"`
	EvidenceText     string         `json:"evidenceText"`
	IndexVersionHash string         `json:"indexVersionHash"`
	Truncated        bool           `json:"truncated"`
}
type evidenceChunk struct {
	Ordinal       int                      `json:"ordinal"`
	Asset         *platform.AssetRef       `json:"asset,omitempty"`
	ChunkID       string                   `json:"chunkId"`
	Document      gen.PublishedRevisionRef `json:"document"`
	Block         gen.BlockRef             `json:"block"`
	Text          string                   `json:"text"`
	ChunkHash     string                   `json:"chunkHash"`
	TokenCount    int                      `json:"tokenCount"`
	SourceOffsets []int                    `json:"sourceOffsets"`
	ByteStart     int                      `json:"byteStart"`
	ByteEnd       int                      `json:"byteEnd"`
}

func RetrieveEvidence(ctx context.Context, op platform.OperationContext, input RetrieveEvidenceInput) (_ RetrieveEvidenceResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.Knowledge == nil, platform.CodeDependencyUnavailable, false, "知识证据权威未装配")
	embedding := input.Embedding
	unconfiguredSpace := input.Policy.RetrievalSpace.Provider == "unconfigured" || input.Policy.RetrievalSpace.SpaceId == ""
	if embedding == nil && !input.LexicalOnly && !unconfiguredSpace {
		created := try.Value(AcquireQueryEmbedding(ctx, op, AcquireQueryEmbeddingInput{CanonicalQuestion: input.Normalized, Space: input.Policy.RetrievalSpace}))
		embedding = &created.Embedding
	}
	search := func() (_ []evidenceChunk, _ bool, _ string, caught error) {
		defer try.Return(&caught)
		request := map[string]any{"query": input.Normalized, "language": runtime.BaseLanguage, "space": input.Policy.RetrievalSpace, "maximumTokens": min(4096, input.Policy.MaximumContextTokens), "lexicalOnly": input.LexicalOnly}
		if embedding != nil {
			request["embedding"] = embedding
		}
		if permit := runtime.Permit(); permit != nil {
			request["admissionPermit"] = permit
		}
		if input.SkipRerank {
			request["skipRerank"] = true
		}
		raw := try.Value(runtime.Knowledge.SearchKnowledge(qaruntime.ServiceReadContext(ctx, op), request))
		var response struct {
			Result struct {
				Candidates []struct {
					Chunk evidenceChunk `json:"chunk"`
				} `json:"candidates"`
				Space            gen.EmbeddingSpace `json:"space"`
				IndexVersionHash string             `json:"indexVersionHash"`
				Truncated        bool               `json:"truncated"`
			} `json:"result"`
		}
		try.Check(qaruntime.DecodeResponse(runtime, "KnowledgeSearchResult", raw, &response))
		try.RejectIf((!unconfiguredSpace && response.Result.Space != input.Policy.RetrievalSpace) || len(response.Result.Candidates) > 8, platform.CodeIntegrityError, false, "证据结果空间或数量不一致")
		chunks := make([]evidenceChunk, 0, len(response.Result.Candidates))
		for _, candidate := range response.Result.Candidates {
			chunks = append(chunks, candidate.Chunk)
		}
		return chunks, response.Result.Truncated, response.Result.IndexVersionHash, nil
	}
	found, truncated, indexVersion := try.Triple(search())
	original := make(map[string]evidenceChunk)
	candidates := make([]evidenceChunk, 0, len(found))
	for _, chunk := range found {
		if _, exists := original[chunk.ChunkID]; !exists {
			original[chunk.ChunkID] = chunk
			candidates = append(candidates, chunk)
		}
	}
	if input.Select != nil && len(candidates) > 0 {
		offered := make([]EvidenceCandidate, len(candidates))
		for i, chunk := range candidates {
			offered[i] = EvidenceCandidate{ChunkID: chunk.ChunkID, Text: chunk.Text, Document: chunk.Document, BlockID: chunk.Block.BlockId}
		}
		keep := map[string]bool{}
		for _, id := range input.Select(offered) {
			keep[id] = true
		}
		kept := candidates[:0]
		for _, chunk := range candidates {
			if keep[chunk.ChunkID] {
				kept = append(kept, chunk)
			}
		}
		candidates = kept
	}
	ids := make([]string, 0, 8)
	refs := make([]gen.PublishedRevisionRef, 0, 8)
	budget := 4096
	for _, chunk := range candidates {
		if len(ids) == 8 || chunk.TokenCount > budget {
			continue
		}
		budget -= chunk.TokenCount
		ids = append(ids, chunk.ChunkID)
		refs = append(refs, chunk.Document)
	}
	result := RetrieveEvidenceResult{Citations: make([]gen.Citation, 0), EvidenceText: "[]", IndexVersionHash: indexVersion, Truncated: truncated || len(ids) < len(candidates)}
	if len(ids) == 0 {
		try.RejectIf(truncated && input.Select == nil, platform.CodeBudgetExceeded, false, "材料预算不足，不能把未召回材料当作无来源答案")
		return result, nil
	}
	raw := try.Value(runtime.Knowledge.ReadSections(qaruntime.ServiceReadContext(ctx, op), struct {
		IDs  []string                   `json:"chunkIds"`
		Refs []gen.PublishedRevisionRef `json:"documentRefs"`
	}{ids, refs}))
	var sections struct {
		Chunks []evidenceChunk `json:"chunks"`
	}
	try.Check(qaruntime.DecodeResponse(runtime, "KnowledgeReadSectionsResult", raw, &sections))
	try.RejectIf(len(sections.Chunks) != len(ids), platform.CodeStaleResult, false, "证据片段读取不完整")
	type material struct {
		CitationID string `json:"citationId"`
		Text       string `json:"text"`
	}
	materials := make([]material, 0, len(ids))
	tokens := 0
	seen := make(map[string]bool)
	for _, chunk := range sections.Chunks {
		prior, exists := original[chunk.ChunkID]
		a, _ := platform.CanonicalJSON(prior)
		b, _ := platform.CanonicalJSON(chunk)
		try.RejectIf(!exists || seen[chunk.ChunkID] || string(a) != string(b) || platform.HashBytes([]byte(chunk.Text)) != chunk.ChunkHash || len(chunk.SourceOffsets) != len(chunk.Text) || chunk.TokenCount > min(4096, input.Policy.MaximumContextTokens)-tokens, platform.CodeStaleResult, false, "证据来源、摘要、偏移或预算已变化")
		seen[chunk.ChunkID] = true
		tokens += chunk.TokenCount
		document := try.Value(qaruntime.ReadPublishedDocument(ctx, op, chunk.Document))
		citationID := "citation." + platform.HashBytes([]byte(input.TurnID+":"+chunk.ChunkID))
		citation := gen.Citation{CitationId: citationID, Document: chunk.Document, Block: chunk.Block, ChunkId: chunk.ChunkID, ExcerptHash: chunk.ChunkHash, Title: document.Metadata.Title, VisibilityRevision: document.VisibilityRevision}
		checked := try.Value(qaruntime.ValidateCitations(ctx, op, []gen.Citation{citation}, input.Language))
		result.Citations = append(result.Citations, checked[0])
		materials = append(materials, material{citationID, chunk.Text})
	}
	encoded, _ := json.Marshal(materials)
	result.EvidenceText = string(encoded)
	return result, nil
}

type SearchDocumentsInput = gen.SearchDocumentsInput
type SearchDocumentsResult = gen.SearchDocumentsResult

// searchHit 是一条命中段落，与生成的 SearchDocumentsResult.Results 元素同型。
type searchHit = struct {
	Excerpt string `json:"excerpt"`
	Href    string `json:"href"`
	Title   string `json:"title"`
}

// SearchDocuments 是访客全文搜索（⌘K 里按回车）：消费一次 qa.ask 准入，复用问答的查询向量缓存，
// 在知识索引上做关键词 + 向量混合检索，不调用重排模型；返回命中段落的标题、带段落锚点的访客语言链接和节选。
// 节选是基准语言原文，访客语言不是基准语言时不返回节选，免得页面里混进另一种语言。结束时释放准入的并发占位。
// 搜索是只读的，不做幂等回执：客户端重试时换新的幂等键，入口会领新的准入。
func SearchDocuments(ctx context.Context, op platform.OperationContext, input SearchDocumentsInput) (result SearchDocumentsResult, caught error) {
	defer try.Return(&caught)
	result = SearchDocumentsResult{Results: []searchHit{}}
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.Guard == nil, platform.CodeDependencyUnavailable, false, "访客准入权威未装配")
	release := func() {
		_, _ = runtime.Guard.ReleaseAdmission(qaruntime.ServiceReadContext(ctx, op), input.Admission.AdmissionId, struct{}{}, "qa.search.release."+platform.HashBytes([]byte(op.RootOperationID+":"+input.Admission.AdmissionId)))
	}
	read := try.Value(qaruntime.BeginRead(ctx, op))
	policy, err := qaruntime.ReadPolicy(read)
	read.Close()
	if err == nil {
		indexingEnabled, indexErr := qaruntime.ReadIndexingEnabled(ctx, op)
		if indexErr != nil {
			err = indexErr
		} else if !indexingEnabled {
			err = platform.NewError(platform.CodeForbidden, false, "站点已关闭全文索引")
		}
	}
	query := strings.TrimSpace(input.Query)
	switch {
	case err != nil:
	case !policy.Enabled:
		err = platform.NewError(platform.CodeForbidden, false, "公开问答尚未开启")
	case query == "" || utf8.RuneCountInString(query) > 200:
		err = platform.NewError(platform.CodeValidation, false, "搜索词为空或过长")
	}
	if err != nil {
		release()
		return result, err
	}
	permit := platform.AdmissionPermit{AdmissionID: input.Admission.AdmissionId, RequestID: input.Admission.RequestId, SubjectID: input.Admission.SubjectId, Action: input.Admission.Action, Token: input.Admission.Token, ExpiresAt: input.Admission.ExpiresAt.UTC().Format(time.RFC3339Nano), SessionBudgetScope: input.Admission.SessionBudgetScope, NetworkBudgetScope: input.Admission.NetworkBudgetScope, DataEpoch: input.Admission.DataEpoch, Audience: string(input.Admission.Audience)}
	validated := try.Value(admission.ValidateAdmission(ctx, op, admission.ValidateAdmissionInput{Admission: permit, Action: "qa.ask"}))
	defer release()
	// 和问答轮次一样，发模型前固定可信费用类别为 qa：查询向量按问答档位计费。
	op.CostClass = platform.CostClassQA
	runtime.SetPermit(validated.Permit)
	ctx = qaruntime.WithRuntime(ctx, runtime)
	canonical := try.Value(normalize.NormalizeQuestion(ctx, op, normalize.NormalizeQuestionInput{Question: query, Language: runtime.BaseLanguage}))
	found, retrieveErr := RetrieveEvidence(ctx, op, RetrieveEvidenceInput{TurnID: "search." + op.RootOperationID, Normalized: canonical.Normalized, Policy: policy, Language: input.Language, SkipRerank: true})
	if retrieveErr != nil {
		var problem *platform.Error
		if !errors.As(retrieveErr, &problem) || problem.Code != platform.CodeDependencyUnavailable {
			return result, retrieveErr
		}
		return searchPublishedBlocks(ctx, op, runtime, canonical.Normalized, input.Language)
	}
	if len(found.Citations) == 0 {
		if fallback, fallbackErr := searchPublishedBlocks(ctx, op, runtime, canonical.Normalized, input.Language); fallbackErr == nil && len(fallback.Results) > 0 {
			return fallback, nil
		}
	}
	var materials []struct {
		CitationID string `json:"citationId"`
		Text       string `json:"text"`
	}
	_ = json.Unmarshal([]byte(found.EvidenceText), &materials)
	texts := make(map[string]string, len(materials))
	for _, material := range materials {
		texts[material.CitationID] = material.Text
	}
	for _, citation := range found.Citations {
		excerpt := ""
		if input.Language == runtime.BaseLanguage {
			excerpt = clipExcerpt(texts[citation.CitationId], 240)
		}
		result.Results = append(result.Results, searchHit{excerpt, citation.Href, citation.Title})
	}
	return result, nil
}

// searchPublishedBlocks 在未配置向量索引或索引尚未构建完成时，直接按权威公开正文块做关键词检索并校验访客语言锚点。
func searchPublishedBlocks(ctx context.Context, op platform.OperationContext, runtime qaruntime.Runtime, query, language string) (_ SearchDocumentsResult, caught error) {
	defer try.Return(&caught)
	result := SearchDocumentsResult{Results: []searchHit{}}
	try.RejectIf(runtime.Content == nil, platform.CodeDependencyUnavailable, false, "正文检索权威未装配")
	raw := try.Value(runtime.Content.ReadPublicTree(qaruntime.ServiceReadContext(ctx, op)))
	var tree struct {
		Nodes []struct {
			DocumentID string                   `json:"documentId"`
			Reference  gen.PublishedRevisionRef `json:"reference"`
		} `json:"nodes"`
	}
	try.Check(qaruntime.DecodeResponse(runtime, "ContentReadPublicTreeResult", raw, &tree))
	type candidateBlock struct {
		citation gen.Citation
		text     string
		score    int
	}
	docs := make([]qaruntime.PublishedDocument, 0, len(tree.Nodes))
	for _, node := range tree.Nodes {
		if doc, err := qaruntime.ReadPublishedDocument(ctx, op, node.Reference); err == nil {
			docs = append(docs, doc)
		}
	}
	matchQuery := func(q string) []candidateBlock {
		terms := strings.Fields(strings.ToLower(strings.TrimSpace(q)))
		if len(terms) == 0 {
			return nil
		}
		var matches []candidateBlock
		for _, doc := range docs {
			var root pageNode
			if json.Unmarshal(doc.Body, &root) != nil {
				continue
			}
			perDoc := 0
			titleLower := strings.ToLower(doc.Metadata.Title)
			var visit func(pageNode)
			visit = func(node pageNode) {
				if perDoc >= 3 {
					return
				}
				if id, _ := node.Attrs["blockId"].(string); id != "" {
					if blockHash, ok := doc.Blocks[id]; ok {
						var buf strings.Builder
						writePageText(&buf, node, "")
						text := strings.TrimSpace(buf.String())
						if text != "" {
							lower := strings.ToLower(text)
							score := 0
							allMatched := true
							for _, term := range terms {
								count := strings.Count(lower, term)
								titleMatch := strings.Contains(titleLower, term)
								if count == 0 && !titleMatch {
									allMatched = false
									break
								}
								score += min(count, 5)
								if titleMatch {
									score += 2
								}
							}
							if allMatched && score > 0 {
								cid := "citation." + platform.HashBytes([]byte("search."+op.RootOperationID+":"+doc.Reference.PublishedRevisionId+":"+id))
								matches = append(matches, candidateBlock{
									citation: gen.Citation{
										CitationId:         cid,
										Document:           doc.Reference,
										Block:              gen.BlockRef{Document: doc.Reference, BlockId: id, BlockHash: blockHash},
										ChunkId:            "block." + id,
										ExcerptHash:        platform.HashBytes([]byte(text)),
										Title:              doc.Metadata.Title,
										VisibilityRevision: doc.VisibilityRevision,
									},
									text:  text,
									score: score,
								})
								perDoc++
							}
						}
					}
					return
				}
				for _, child := range node.Content {
					visit(child)
				}
			}
			visit(root)
		}
		sort.SliceStable(matches, func(i, j int) bool { return matches[i].score > matches[j].score })
		return matches
	}
	matches := matchQuery(query)
	if len(matches) == 0 && language != runtime.BaseLanguage {
		if translated, err := TranslateQuestion(ctx, op, query); err == nil && strings.TrimSpace(translated) != "" {
			matches = matchQuery(translated)
		}
	}
	if len(matches) > 8 {
		matches = matches[:8]
	}
	for _, item := range matches {
		checked, err := qaruntime.ValidateCitations(ctx, op, []gen.Citation{item.citation}, language)
		if err != nil || len(checked) == 0 {
			continue
		}
		excerpt := ""
		if language == runtime.BaseLanguage {
			excerpt = clipExcerpt(item.text, 240)
		}
		result.Results = append(result.Results, searchHit{excerpt, checked[0].Href, checked[0].Title})
	}
	return result, nil
}

// clipExcerpt 把段落压成一行，超过 limit 个字符时截断并加省略号。
func clipExcerpt(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit]) + "…"
}

type AcquireQueryEmbeddingInput struct {
	CanonicalQuestion string             `json:"canonicalQuestion"`
	Space             gen.EmbeddingSpace `json:"space"`
}
type AcquireQueryEmbeddingResult struct {
	Embedding qaruntime.QueryEmbedding `json:"embedding"`
}

func AcquireQueryEmbedding(ctx context.Context, op platform.OperationContext, input AcquireQueryEmbeddingInput) (_ AcquireQueryEmbeddingResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.Knowledge == nil, platform.CodeDependencyUnavailable, false, "知识查询嵌入权威未装配")
	try.RejectIf(op.CostClass == platform.CostClassQA && runtime.Permit() == nil, platform.CodeForbidden, false, "查询嵌入缺少已消费准入许可")
	queryHash := platform.HashBytes([]byte(input.CanonicalQuestion))
	key := "qa.query." + platform.HashBytes([]byte(op.RootOperationID+":"+queryHash+":"+input.Space.SpaceId))
	raw := try.Value(runtime.Knowledge.CreateQueryEmbedding(qaruntime.ServiceReadContext(ctx, op), struct {
		Query  string                    `json:"query"`
		Space  gen.EmbeddingSpace        `json:"space"`
		Key    string                    `json:"idempotencyKey"`
		Permit *platform.AdmissionPermit `json:"admissionPermit,omitempty"`
	}{input.CanonicalQuestion, input.Space, key, runtime.Permit()}))
	var result AcquireQueryEmbeddingResult
	try.Check(qaruntime.DecodeResponse(runtime, "KnowledgeCreateQueryEmbeddingResult", raw, &result))
	embedding := result.Embedding
	try.RejectIf(embedding.QueryHash != queryHash || embedding.Space != input.Space || embedding.DataEpoch != op.DataEpoch || len(embedding.Vector) != input.Space.Dimensions, platform.CodeIntegrityError, false, "查询嵌入身份、空间或维度不一致")
	for _, value := range embedding.Vector {
		try.RejectIf(math.IsNaN(value) || math.IsInf(value, 0), platform.CodeIntegrityError, false, "查询嵌入包含非有限分量")
	}
	encoded, _ := platform.CanonicalJSON(embedding.Vector)
	try.RejectIf(platform.HashBytes(encoded) != embedding.VectorHash, platform.CodeIntegrityError, false, "查询嵌入摘要不一致")
	return result, nil
}

// TranslateQuestion 用问答模型将本轮提问译成站点基准语言。对话仍保存访客原话。
func TranslateQuestion(ctx context.Context, op platform.OperationContext, question string) (_ string, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.BaseLanguage == "", platform.CodeDependencyUnavailable, false, "站点基准语言不可用")
	const task = "qa.translate-question"
	profile := try.Value(qaruntime.ResolveTaskProfile(ctx, op, task))
	payload, _ := json.Marshal(map[string]string{"question": question})
	instruction := "任务：翻译访客提问。读取输入 JSON 的 question 字段，完整译为语言代码 " + runtime.BaseLanguage + " 对应的语言。" +
		"目标语言中的文字原样保留，保留提问意图、产品名、代码、配置键、版本、数字、否定、条件和代词指代。" +
		"把译文放在 question 字段，返回单个 JSON 对象。"
	for _, attempt := range []struct{ key, prompt string }{
		{"answer.translate-question", instruction},
		{"answer.translate-question.correction", instruction + ` 按此结构纠正输出格式 {"question":"完整译文"}。`},
	} {
		outcome := try.Value(qaruntime.InvokeModel(ctx, op, qaruntime.InvokeModelInput{Request: platform.CreateInvocationInput{
			TaskID: task, ProfileID: platform.Identifier(profile), Capability: platform.CapabilityChat,
			Messages:            []platform.GatewayMessage{{Role: "system", Content: attempt.prompt}, {Role: "user", Content: string(payload)}},
			MaximumOutputTokens: 1500, IDempotencyKey: attempt.key,
		}}))
		text := try.Value(qaruntime.ModelText(outcome))
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(text), "```json"), "```"))
		var translated struct {
			Question string `json:"question"`
		}
		if json.Unmarshal([]byte(text), &translated) == nil && strings.TrimSpace(translated.Question) != "" {
			return translated.Question, nil
		}
	}
	return "", platform.NewError(platform.CodeUnsupportedSchema, false, "提问翻译缺少有效结果")
}

// reportAgentAbuse 仅上报结构化判断；会话和网络来自已消费许可，不接受模型指定封禁对象或时长。
func reportAgentAbuse(ctx context.Context, op platform.OperationContext, turnID, verdict string) (_ AgentToolResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(verdict != "suspicious" && verdict != "abuse", platform.CodeValidation, false, "滥用信号只能为suspicious或abuse")
	runtime := try.Value(qaruntime.FromContext(ctx))
	if runtime.Guard == nil || runtime.Permit() == nil {
		return AgentToolResult{Content: `{"reported":false,"message":"诊断模式不处罚真实访客"}`, Title: "上报滥用信号"}, nil
	}
	read := try.Value(qaruntime.BeginRead(ctx, op))
	record, err := qaruntime.ReadTurn(read, op, turnID, false)
	read.Close()
	try.Check(err)
	raw := try.Value(runtime.Guard.ReportModelRisk(qaruntime.ServiceReadContext(ctx, op), struct {
		SessionKey   string `json:"sessionKey"`
		NetworkKey   string `json:"networkKey"`
		QuestionHash string `json:"questionHash"`
		ModelVerdict string `json:"modelVerdict"`
	}{runtime.Permit().SessionBudgetScope, runtime.Permit().NetworkBudgetScope, record.Turn.QuestionHash, verdict}, "qa.agent-risk."+turnID))
	var result struct {
		Decision     string `json:"decision"`
		BanExpiresAt string `json:"banExpiresAt,omitempty"`
	}
	try.Check(qaruntime.DecodeResponse(runtime, "GuardReportQuestionSignalsResult", raw, &result))
	// 不把网络、准入信息或内部处罚参数交给模型和公开活动流。
	return AgentToolResult{Content: `{"reported":true,"message":"信号已交给服务端风控；继续按本站公开文档范围回应。"}`, Title: "上报滥用信号"}, nil
}
