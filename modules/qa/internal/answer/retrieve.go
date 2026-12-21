package answer

import (
	"context"
	"encoding/json"
	"errors"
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
	TurnID     string            `json:"turnId"`
	Normalized string            `json:"normalized"`
	Policy     gen.TypesQaPolicy `json:"policy"`
	Language   string            `json:"language"`
}
type RetrieveEvidenceResult struct {
	Citations    []gen.Citation `json:"citations"`
	EvidenceText string         `json:"evidenceText"`
	Truncated    bool           `json:"truncated"`
}

// RetrieveEvidence 在知识库的 PageIndex 章节树里按关键词检索，每个命中章节给一条引用（锚到章节第一个块）和一段摘录材料。
func RetrieveEvidence(ctx context.Context, op platform.OperationContext, input RetrieveEvidenceInput) (_ RetrieveEvidenceResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(qaruntime.FromContext(ctx))
	try.RejectIf(runtime.Knowledge == nil, platform.CodeDependencyUnavailable, false, "知识检索权威未装配")
	raw := try.Value(runtime.Knowledge.SearchDocuments(qaruntime.ServiceReadContext(ctx, op), map[string]any{"query": input.Normalized, "limit": 8}))
	var response struct {
		Hits []struct {
			DocumentID string                   `json:"documentId"`
			Reference  gen.PublishedRevisionRef `json:"reference"`
			NodeID     string                   `json:"nodeId"`
			Section    string                   `json:"section"`
			Excerpt    string                   `json:"excerpt"`
			Blocks     []struct {
				BlockID string `json:"blockId"`
			} `json:"blocks"`
		} `json:"hits"`
	}
	try.Check(qaruntime.DecodeResponse(runtime, "KnowledgeSearchDocumentsResult", raw, &response))
	type material struct {
		CitationID string `json:"citationId"`
		Text       string `json:"text"`
	}
	result := RetrieveEvidenceResult{Citations: []gen.Citation{}, EvidenceText: "[]"}
	materials := []material{}
	documents := map[string]qaruntime.PublishedDocument{}
	budget := min(16000, input.Policy.MaximumContextTokens*3)
	for _, hit := range response.Hits {
		document, cached := documents[hit.Reference.PublishedRevisionId]
		if !cached {
			read, err := qaruntime.ReadPublishedDocument(ctx, op, hit.Reference)
			if err != nil {
				continue // 文档已撤回或换了修订，章节树稍后会同步
			}
			document, documents[hit.Reference.PublishedRevisionId] = read, read
		}
		blockID := ""
		for _, block := range hit.Blocks {
			if _, ok := document.Blocks[block.BlockID]; ok {
				blockID = block.BlockID
				break
			}
		}
		text := hit.Section + "\n" + hit.Excerpt
		if blockID == "" || utf8.RuneCountInString(text) > budget {
			result.Truncated = result.Truncated || blockID != ""
			continue
		}
		budget -= utf8.RuneCountInString(text)
		citationID := "citation." + platform.HashBytes([]byte(input.TurnID+":"+hit.Reference.PublishedRevisionId+":"+hit.NodeID))
		citation := gen.Citation{CitationId: citationID, Document: hit.Reference, Block: gen.BlockRef{Document: hit.Reference, BlockId: blockID, BlockHash: document.Blocks[blockID]},
			ChunkId: "section." + platform.HashBytes([]byte(hit.Reference.PublishedRevisionId+":"+hit.NodeID)), ExcerptHash: platform.HashBytes([]byte(text)), Title: document.Metadata.Title, VisibilityRevision: document.VisibilityRevision}
		checked, err := qaruntime.ValidateCitations(ctx, op, []gen.Citation{citation}, input.Language)
		if err != nil || len(checked) == 0 {
			continue
		}
		result.Citations = append(result.Citations, checked[0])
		materials = append(materials, material{citationID, text})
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

// SearchDocuments 是访客全文搜索（⌘K 里按回车）：消费一次 qa.ask 准入，在知识库的 PageIndex 章节树里做关键词检索，
// 返回命中章节的标题、带段落锚点的访客语言链接和节选；章节树还没建好时直接按公开正文块检索。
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
	// 和问答轮次一样固定可信费用类别为 qa：访客语言不是基准语言时，兜底检索会调用提问翻译。
	op.CostClass = platform.CostClassQA
	runtime.SetPermit(validated.Permit)
	ctx = qaruntime.WithRuntime(ctx, runtime)
	canonical := try.Value(normalize.NormalizeQuestion(ctx, op, normalize.NormalizeQuestionInput{Question: query, Language: runtime.BaseLanguage}))
	found, retrieveErr := RetrieveEvidence(ctx, op, RetrieveEvidenceInput{TurnID: "search." + op.RootOperationID, Normalized: canonical.Normalized, Policy: policy, Language: input.Language})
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

// searchPublishedBlocks 在章节树尚未建好时，直接按权威公开正文块做关键词检索并校验访客语言锚点。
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
