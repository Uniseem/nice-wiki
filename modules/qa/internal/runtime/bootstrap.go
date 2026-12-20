// Package runtime 只装配本域私有存储与平台机制，不保存费用权威。
package runtime

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/modelclient"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
	"nice-wiki/libs/platform/zcode"
	"nice-wiki/modules/qa/internal/gen"
)

type Runtime struct {
	DB                     *sql.DB
	WriteWindow            platform.WriteWindowConfig
	SigningKey             platform.SigningKey
	SiteConfig             *serviceclient.SiteConfigClient
	Guard                  *serviceclient.TrafficGuardClient
	Content                *serviceclient.ContentClient
	PublicSite             *serviceclient.PublicSiteClient
	Knowledge              *serviceclient.KnowledgeClient
	Memory                 *serviceclient.MemoryClient
	Localization           *serviceclient.LocalizationClient
	Agents                 *serviceclient.AgentClient
	Models                 *serviceclient.ModelGatewayClient
	Jobs                   *serviceclient.JobsClient
	Gateway                platform.GatewayClient
	Validators             map[string]func(json.RawMessage) error
	FastProfileID          string
	EmbeddingProfileID     string
	BaseLanguage           string
	AnswerContextTokens    int
	PreflightContextTokens int
	AnswerMemoryHash       string
	// permit 是本轮在用的准入许可；续租后换成新签的那份，放在共享指针里，各步骤用 Permit() 读最新值。
	permit          *atomic.Pointer[platform.AdmissionPermit]
	OnModelEvent    func(platform.StreamEvent) error
	OnModelAccepted func(platform.Identifier) error
}

// Permit 返回本轮当前有效的准入许可；没有轮次（如调试）时为 nil。
func (r Runtime) Permit() *platform.AdmissionPermit {
	if r.permit == nil {
		return nil
	}
	return r.permit.Load()
}

// SetPermit 换上新许可；同一轮派生出的各份 Runtime 共享同一个指针，都能读到。
func (r *Runtime) SetPermit(permit platform.AdmissionPermit) {
	if r.permit == nil {
		r.permit = &atomic.Pointer[platform.AdmissionPermit]{}
	}
	r.permit.Store(&permit)
}

type runtimeKey struct{}

// NewRuntime 固定所有使用的生产方响应校验器；未知响应不当作成功。
func NewRuntime(runtime Runtime) (_ Runtime, caught error) {
	defer try.Return(&caught)
	validators := try.Value(apivalidate.NewPayloadValidators([]byte(gen.PayloadValidationSpec),
		"KnowledgeReadDocumentChunksResult", "LocalizationReadTranslationResult", "QaEquivalenceDecision", "QaCacheReuseDecision",
		"ContentPublicationChanged", "ContentPublicationWithdrawn", "KnowledgeIndexRetired", "MemoryContextChanged",
		"JobsRequestCancelResult", "GuardQueueSessionAdmissionResult", "QaDebugTurn", "QaCompaction",
		"QaQuestionPlan", "QaPlannerDecision", "GuardReportQuestionSignalsResult", "PublicResolvePublishedLinkResult",
		"QaPolicy", "QaCacheEntry", "QaTurn", "QaCitations",
		"GuardValidatePermitResult", "GuardConsumeAdmissionResult", "GuardReleasePermitResult", "GuardRenewPermitResult",
		"SiteConfigReadSiteConfigResult", "ContentValidatePublicationsResult", "ContentReadPublishedRevisionResult", "ContentReadPublicTreeResult",
		"KnowledgeCreateQueryEmbeddingResult", "KnowledgeSearchResult", "KnowledgeReadSectionsResult", "KnowledgeReadDocumentIndexResult",
		"KnowledgeReadSiteOverviewResult", "MemoryResolveContextResult", "ModelTaskAvailabilityResult", "CreateInvocationResult",
		"CancelInvocationResult", "StreamEvent", "GetInvocationResult", "LookupInvocationResult",
		"LocalizationCachedAnswerTranslationResult",
	))
	runtime.Validators = validators
	if runtime.Models != nil {
		gateway := try.Value(modelclient.NewGatewayClient(runtime.Models, validators))
		runtime.Gateway = gateway
	}
	return runtime, nil
}
func WithRuntime(ctx context.Context, runtime Runtime) context.Context {
	return context.WithValue(ctx, runtimeKey{}, runtime)
}
func FromContext(ctx context.Context) (Runtime, error) {
	runtime, ok := ctx.Value(runtimeKey{}).(Runtime)
	if !ok || runtime.DB == nil {
		return Runtime{}, platform.NewError(platform.CodeDependencyUnavailable, false, "问答存储尚未装配")
	}
	return runtime, nil
}
func DecodeResponse(runtime Runtime, name string, raw json.RawMessage, target any) error {
	if runtime.Validators[name] == nil || runtime.Validators[name](raw) != nil || json.Unmarshal(raw, target) != nil {
		return platform.NewError(platform.CodeIntegrityError, false, "上游响应不符合登记合同")
	}
	return nil
}
func StorageError(err error) error {
	return platform.NormalizeIOError(err, platform.CodeInternal, false, "问答持久化失败")
}
func RequireAdmin(op platform.OperationContext, permission string) error {
	if op.Actor.Kind != "admin" || op.CallerService != "portal" || !slices.Contains(op.Actor.Grants, permission) {
		return platform.NewError(platform.CodeForbidden, false, "当前账户没有此问答管理权限")
	}
	return nil
}

type Transaction struct {
	Context context.Context
	Tx      *sql.Tx
	Runtime Runtime
	cancel  context.CancelFunc
}

func (t *Transaction) Close()        { _ = t.Tx.Rollback(); t.cancel() }
func (t *Transaction) Commit() error { return StorageError(t.Tx.Commit()) }
func BeginRead(ctx context.Context, op platform.OperationContext) (*Transaction, error) {
	return beginTransaction(ctx, op, false)
}
func BeginWrite(ctx context.Context, op platform.OperationContext) (*Transaction, error) {
	return beginTransaction(ctx, op, true)
}
func beginTransaction(ctx context.Context, op platform.OperationContext, write bool) (_ *Transaction, caught error) {
	defer try.Return(&caught)
	runtime, err := FromContext(ctx)
	try.Check(err)
	work := ctx
	cancel := func() {}
	if write {
		try.RejectIf(runtime.WriteWindow == nil, platform.CodeDependencyUnavailable, false, "问答写窗口未装配")
		var view platform.RuntimeView
		work, view, cancel, err = lifecycle.NewWriteContext(platform.WithOperationContext(ctx, op), runtime.WriteWindow)
		try.Check(err)
		if view.DataEpoch != op.DataEpoch {
			cancel()
			return nil, platform.NewError(platform.CodeStaleResult, false, "问答数据代次已改变")
		}
	}
	tx, err := runtime.DB.BeginTx(work, &sql.TxOptions{ReadOnly: !write})
	if err != nil {
		cancel()
		return nil, StorageError(err)
	}
	var site, epoch string
	if err := tx.QueryRowContext(work, `SELECT site_id,data_epoch FROM qa_identity WHERE singleton=1`).Scan(&site, &epoch); err != nil {
		tx.Rollback()
		cancel()
		return nil, StorageError(err)
	}
	if site != op.Actor.SiteID || epoch != op.DataEpoch {
		tx.Rollback()
		cancel()
		return nil, platform.NewError(platform.CodeStaleResult, false, "问答私有存储身份不一致")
	}
	return &Transaction{Context: work, Tx: tx, Runtime: runtime, cancel: cancel}, nil
}

// ReplayReceipt 固定同主体同输入原结果，7天内同键异输入失败关闭。
func ReplayReceipt(t *Transaction, op platform.OperationContext, function, key string, input, result any) (_ bool, caught error) {
	defer try.Return(&caught)
	raw, err := platform.CanonicalJSON(input)
	try.RejectIf(err != nil, platform.CodeValidation, false, "操作输入无法编码")
	var hash, resultHash string
	var stored []byte
	var created int64
	err = t.Tx.QueryRowContext(t.Context, `SELECT input_hash,result_json,result_hash,created_ns FROM qa_receipts WHERE site_id=? AND data_epoch=? AND actor_id=? AND function_id=? AND idempotency_key=?`, op.Actor.SiteID, op.DataEpoch, op.Actor.SubjectID, function, key).Scan(&hash, &stored, &resultHash, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	try.Map(err, StorageError)
	if time.Since(time.Unix(0, created)) > 7*24*time.Hour {
		err := platform.Exec(t.Context, t.Tx, `DELETE FROM qa_receipts WHERE site_id=? AND data_epoch=? AND actor_id=? AND function_id=? AND idempotency_key=?`, op.Actor.SiteID, op.DataEpoch, op.Actor.SubjectID, function, key)
		return false, StorageError(err)
	}
	try.RejectIf(hash != platform.HashBytes(raw), platform.CodeConflict, false, "同幂等键已用于其他输入")
	try.RejectIf(resultHash != platform.HashBytes(stored) || json.Unmarshal(stored, result) != nil, platform.CodeIntegrityError, false, "操作原回执损坏")
	return true, nil
}
func SaveReceipt(t *Transaction, op platform.OperationContext, function, key string, input, result any) (caught error) {
	defer try.Return(&caught)
	raw, err := platform.CanonicalJSON(input)
	try.RejectIf(err != nil, platform.CodeInternal, false, "操作输入无法编码")
	output, err := platform.CanonicalJSON(result)
	try.RejectIf(err != nil, platform.CodeInternal, false, "操作回执无法编码")
	err = platform.Exec(t.Context, t.Tx, `INSERT INTO qa_receipts(site_id,data_epoch,actor_id,function_id,idempotency_key,input_hash,result_json,result_hash,created_ns) VALUES(?,?,?,?,?,?,?,?,?)`, op.Actor.SiteID, op.DataEpoch, op.Actor.SubjectID, function, key, platform.HashBytes(raw), output, platform.HashBytes(output), time.Now().UnixNano())
	return StorageError(err)
}

func ReadPolicy(t *Transaction) (gen.TypesQaPolicy, error) {
	var raw []byte
	var policy gen.TypesQaPolicy
	var version int
	if err := t.Tx.QueryRowContext(t.Context, `SELECT version,policy_json FROM qa_policy WHERE singleton=1`).Scan(&version, &raw); err != nil {
		return policy, StorageError(err)
	}
	if DecodeResponse(t.Runtime, "QaPolicy", raw, &policy) != nil || policy.Version != version {
		return policy, platform.NewError(platform.CodeIntegrityError, false, "问答策略损坏")
	}
	return policy, nil
}
func ReadConversation(t *Transaction, op platform.OperationContext, id string, owner bool) (_ gen.Conversation, caught error) {
	defer try.Return(&caught)
	var result gen.Conversation
	var state, expiresRaw string
	err := t.Tx.QueryRowContext(t.Context, `SELECT conversation_id,visitor_subject,language,state,version,history_generation,expires_at FROM conversations WHERE conversation_id=? AND site_id=? AND data_epoch=?`, id, op.Actor.SiteID, op.DataEpoch).Scan(&result.ConversationId, &result.VisitorSubject, &result.Language, &state, &result.Version, &result.HistoryGeneration, &expiresRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return result, platform.NewError(platform.CodeNotFound, false, "对话不存在")
	}
	if err != nil {
		return result, StorageError(err)
	}
	try.RejectIf(owner && result.VisitorSubject != op.Actor.SubjectID, platform.CodeForbidden, false, "只能访问自己的对话")
	result.State = gen.ConversationState(state)
	expires, err := platform.ParseTimestamp(expiresRaw)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "对话过期信息损坏")
	result.ExpiresAt = expires
	try.RejectIf(state != "active" || !expires.After(time.Now()), platform.CodeGone, false, "对话已过期或删除")
	return result, nil
}

// TurnRecord 包含仅本域执行需要的原问题、许可与费用引用，管理投影按需筛选。
type TurnRecord struct {
	Turn                  gen.Turn
	SubjectID, Language   string
	Question              string
	CanonicalQuestion     string
	MemoryHash, Answer    string
	Citations             []gen.Citation
	Permit                platform.AdmissionPermit
	Operation             platform.OperationContext
	State, LeaseID        string
	LeaseUntil            string
	CancelRequested       bool
	Redacted              bool
	CreatedAt             string
	CreatedNS, TerminalNS int64
	AnswerKind            string
	CompletionHash, JobID string
	InvocationIDs         []string
	Plan                  *QuestionPlan
}

func ReadTurn(t *Transaction, op platform.OperationContext, id string, owner bool) (_ TurnRecord, caught error) {
	defer try.Return(&caught)
	var record TurnRecord
	var turnRaw, citationsRaw, permitRaw, operationRaw, invocationsRaw, planRaw []byte
	var cancelled, redacted int
	err := t.Tx.QueryRowContext(t.Context, `SELECT turn_json,visitor_subject,language,question,canonical_question,memory_hash,answer,citations_json,permit_json,operation_json,state,lease_id,lease_until,cancel_requested,redacted,created_at,created_ns,terminal_ns,answer_kind,completion_hash,job_id,invocation_ids_json,plan_json FROM turns WHERE turn_id=? AND site_id=? AND data_epoch=?`, id, op.Actor.SiteID, op.DataEpoch).Scan(&turnRaw, &record.SubjectID, &record.Language, &record.Question, &record.CanonicalQuestion, &record.MemoryHash, &record.Answer, &citationsRaw, &permitRaw, &operationRaw, &record.State, &record.LeaseID, &record.LeaseUntil, &cancelled, &redacted, &record.CreatedAt, &record.CreatedNS, &record.TerminalNS, &record.AnswerKind, &record.CompletionHash, &record.JobID, &invocationsRaw, &planRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return record, platform.NewError(platform.CodeNotFound, false, "问答轮次不存在")
	}
	if err != nil {
		return record, StorageError(err)
	}
	try.RejectIf(owner && record.SubjectID != op.Actor.SubjectID, platform.CodeForbidden, false, "只能访问自己的问答轮次")
	try.RejectIf(redacted != 0, platform.CodeGone, false, "问答正文已按会话保留规则清除")
	var citationsError error
	if string(citationsRaw) != "[]" && string(citationsRaw) != "null" { // 合同要求引用列表非空；没有引用的轮次存空数组
		citationsError = DecodeResponse(t.Runtime, "QaCitations", citationsRaw, &record.Citations)
	}
	decoded := []struct {
		name string
		err  error
	}{
		{"turn", DecodeResponse(t.Runtime, "QaTurn", turnRaw, &record.Turn)},
		{"citations", citationsError},
		{"permit", json.Unmarshal(permitRaw, &record.Permit)},
		{"operation", json.Unmarshal(operationRaw, &record.Operation)},
		{"invocations", json.Unmarshal(invocationsRaw, &record.InvocationIDs)},
	}
	for _, item := range decoded {
		if item.err != nil {
			if os.Getenv("NW_DEBUG") != "" {
				fmt.Fprintf(os.Stderr, "问答轮次持久数据损坏 字段=%s err=%v raw=%s\n", item.name, item.err, string(turnRaw))
			}
			return TurnRecord{}, platform.NewError(platform.CodeIntegrityError, false, "问答轮次持久数据损坏")
		}
	}
	if len(planRaw) > 0 {
		try.RejectIf(DecodeResponse(t.Runtime, "QaQuestionPlan", planRaw, &record.Plan) != nil, platform.CodeIntegrityError, false, "问答前置计划损坏")
	}
	record.CancelRequested = cancelled != 0
	try.RejectIf(record.Turn.TurnId != id || string(record.Turn.State) != record.State || record.Operation.DataEpoch != op.DataEpoch, platform.CodeIntegrityError, false, "问答轮次身份或状态不一致")
	return record, nil
}
func IsTerminal(state string) bool {
	return state == "completed" || state == "cancelled" || state == "failed" || state == "invalidated"
}
func CheckTurnLease(record TurnRecord, lease string) error {
	until, err := platform.ParseTimestamp(record.LeaseUntil)
	if err != nil || record.LeaseID != lease || !until.After(time.Now()) || record.CancelRequested || IsTerminal(record.State) {
		return platform.NewError(platform.CodeStaleResult, false, "问答执行租约或状态已失效")
	}
	return nil
}
func SaveTurn(t *Transaction, record TurnRecord) error {
	raw, err := platform.CanonicalJSON(record.Turn)
	if err != nil {
		return platform.NewError(platform.CodeIntegrityError, false, "问答状态无法编码")
	}
	citations, _ := json.Marshal(record.Citations)
	invocations, _ := json.Marshal(record.InvocationIDs)
	err = platform.Exec(t.Context, t.Tx, `UPDATE turns SET turn_json=?,state=?,answer=?,canonical_question=?,memory_hash=?,citations_json=?,invocation_ids_json=?,cancel_requested=?,terminal_ns=?,answer_kind=?,completion_hash=? WHERE turn_id=?`, raw, record.Turn.State, record.Answer, record.CanonicalQuestion, record.MemoryHash, citations, invocations, record.CancelRequested, record.TerminalNS, record.AnswerKind, record.CompletionHash, record.Turn.TurnId)
	return StorageError(err)
}

// ServiceReadContext 只为本域公开权威读取装配纯服务身份；付费调用保留原可信主体。
func ServiceReadContext(ctx context.Context, op platform.OperationContext) context.Context {
	op.CallerService = "qa"
	op.Actor = platform.AuthContext{Kind: "service", SubjectID: "qa", SiteID: op.Actor.SiteID, Grants: []string{}, ExpiresAt: op.Deadline}
	return platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op)
}

type PublishedDocument struct {
	Reference gen.PublishedRevisionRef `json:"reference"`
	Metadata  struct {
		Title          string `json:"title"`
		SourceLanguage string `json:"sourceLanguage"`
	} `json:"metadata"`
	Body               json.RawMessage   `json:"body"`
	VisibilityRevision int               `json:"visibilityRevision"`
	Blocks             map[string]string `json:"-"`
}

func ReadPublishedDocument(ctx context.Context, op platform.OperationContext, ref gen.PublishedRevisionRef) (_ PublishedDocument, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(FromContext(ctx))
	try.RejectIf(runtime.Content == nil, platform.CodeDependencyUnavailable, false, "正文权威未装配")
	raw := try.Value(runtime.Content.ReadPublishedRevision(ServiceReadContext(ctx, op), ref.DocumentId, url.Values{"publishedRevisionId": {ref.PublishedRevisionId}}))
	var document PublishedDocument
	try.Check(DecodeResponse(runtime, "ContentReadPublishedRevisionResult", raw, &document))
	try.RejectIf(document.Reference != ref || ref.DataEpoch != op.DataEpoch, platform.CodeStaleResult, false, "正文来源已变化")
	var body any
	decoder := json.NewDecoder(bytes.NewReader(document.Body))
	decoder.UseNumber()
	try.RejectIf(decoder.Decode(&body) != nil, platform.CodeIntegrityError, false, "公开正文不可读")
	canonical, err := platform.CanonicalJSON(body)
	try.RejectIf(err != nil || platform.HashBytes(canonical) != ref.ContentHash, platform.CodeIntegrityError, false, "公开正文摘要不一致")
	document.Blocks = make(map[string]string)
	var visit func(any) error
	visit = func(value any) (caught error) {
		defer try.Return(&caught)
		node, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		if attrs, ok := node["attrs"].(map[string]any); ok {
			if id, ok := attrs["blockId"].(string); ok {
				if _, exists := document.Blocks[id]; exists {
					return platform.NewError(platform.CodeIntegrityError, false, "公开正文块标识重复")
				}
				raw := try.Value(platform.CanonicalJSON(node))
				document.Blocks[id] = platform.HashBytes(raw)
			}
		}
		if content, ok := node["content"].([]any); ok {
			for _, child := range content {
				try.Check(visit(child))
			}
		}
		return nil
	}
	try.Check(visit(body))
	return document, nil
}

// ReadCurrentDocument 读文档当前公开的正文（不指定修订、不经知识索引），访客所在页面还没建好索引时也能交给回答模型。
func ReadCurrentDocument(ctx context.Context, op platform.OperationContext, documentID string) (_ PublishedDocument, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(FromContext(ctx))
	try.RejectIf(runtime.Content == nil, platform.CodeDependencyUnavailable, false, "正文权威未装配")
	raw := try.Value(runtime.Content.ReadPublishedRevision(ServiceReadContext(ctx, op), documentID))
	var document PublishedDocument
	try.Check(DecodeResponse(runtime, "ContentReadPublishedRevisionResult", raw, &document))
	return document, nil
}

// ValidateCitations 检查精确发布引用和规范块hash，不依赖事件是否已经抵达。
func ValidateCitations(ctx context.Context, op platform.OperationContext, citations []gen.Citation, language string) (_ []gen.Citation, caught error) {
	defer try.Return(&caught)
	documents := make(map[string]PublishedDocument)
	links := make(map[string]resolvedLink) // 每篇文档的公开地址只解析一次；块是否存在已按已发布正文核对，锚点就是块 ID
	result := make([]gen.Citation, 0, len(citations))
	seen := make(map[string]bool)
	for _, citation := range citations {
		try.RejectIf(seen[citation.CitationId] || citation.Block.Document != citation.Document, platform.CodeIntegrityError, false, "引用标识或来源不一致")
		seen[citation.CitationId] = true
		encoded, _ := platform.CanonicalJSON(citation.Document)
		key := string(encoded)
		document, exists := documents[key]
		if !exists {
			var err error
			document, err = ReadPublishedDocument(ctx, op, citation.Document)
			try.Check(err)
			documents[key] = document
		}
		if hash, exists := document.Blocks[citation.Block.BlockId]; !exists || hash != citation.Block.BlockHash {
			return nil, platform.NewError(platform.CodeStaleResult, false, "引用块已变化")
		}
		link, exists := links[key]
		if !exists {
			var err error
			link, err = resolveDocumentLink(ctx, op, citation.Document, language)
			try.Check(err)
			links[key] = link
		}
		citation.Href = link.href + "#" + url.PathEscape(citation.Block.BlockId)
		if link.title != "" {
			citation.Title = link.title
		}
		citation.VisibilityRevision = document.VisibilityRevision
		result = append(result, citation)
	}
	return result, nil
}

// resolvedLink 是一篇文档在访客语言下的公开地址（不带块锚点），以及该语言的标题译文（没有时为空，沿用原文标题）。
type resolvedLink struct{ href, title string }

// resolveDocumentLink 向公开站解析一篇已发布文档在访客语言下的公开地址和标题，并核对发布修订和语言没变。
func resolveDocumentLink(ctx context.Context, op platform.OperationContext, document gen.PublishedRevisionRef, language string) (_ resolvedLink, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(FromContext(ctx))
	try.RejectIf(runtime.PublicSite == nil, platform.CodeDependencyUnavailable, false, "公开链接权威未装配")
	raw := try.Value(runtime.PublicSite.ResolvePublishedLink(ServiceReadContext(ctx, op), struct {
		DocumentID string  `json:"documentId"`
		Language   string  `json:"language"`
		BlockID    *string `json:"blockId"`
	}{document.DocumentId, language, nil}))
	var resolved struct {
		Visible          bool                      `json:"visible"`
		Href             *string                   `json:"href"`
		Publication      *gen.PublishedRevisionRef `json:"publication"`
		ResolvedLanguage *string                   `json:"resolvedLanguage"`
		Title            string                    `json:"title"`
	}
	try.Check(DecodeResponse(runtime, "PublicResolvePublishedLinkResult", raw, &resolved))
	try.RejectIf(!resolved.Visible || resolved.Href == nil || resolved.Publication == nil || resolved.ResolvedLanguage == nil || *resolved.Publication != document || *resolved.ResolvedLanguage != language, platform.CodeStaleResult, false, "引用的公开语言路径或发布修订已变化")
	return resolvedLink{*resolved.Href, resolved.Title}, nil
}

// PublicDocumentHref 返回已发布文档在指定语言下的公开地址；解析不到时为空（推荐问题只把它当出处链接）。
func PublicDocumentHref(ctx context.Context, op platform.OperationContext, document gen.PublishedRevisionRef, language string) string {
	link, err := resolveDocumentLink(ctx, op, document, language)
	if err != nil {
		return ""
	}
	return link.href
}

// MemoryContext 是单一task/语言已渲染注入文本；字节数不包含JSON元数据。
type MemoryContext struct {
	TaskID          string `json:"taskId"`
	Language        string `json:"language"`
	Text            string `json:"text"`
	VersionHash     string `json:"versionHash"`
	MappingRevision int    `json:"mappingRevision"`
	ByteSize        int    `json:"byteSize"`
}

// QueryEmbedding 只保存knowledge返回的完整空间和原MG调用引用。
type QueryEmbedding struct {
	QueryHash    string             `json:"queryHash"`
	Space        gen.EmbeddingSpace `json:"space"`
	Vector       []float64          `json:"vector"`
	VectorHash   string             `json:"vectorHash"`
	InvocationID string             `json:"invocationId"`
	DataEpoch    string             `json:"dataEpoch"`
}

type QuestionPlan struct {
	OriginalQuestion   string        `json:"originalQuestion"`
	CanonicalQuestion  string        `json:"canonicalQuestion"`
	EnglishQuestion    string        `json:"englishQuestion,omitempty"` // 兼容旧计划，当前链路不再生成或使用
	VisitorLanguage    string        `json:"visitorLanguage"`
	Complete           bool          `json:"complete"`
	CacheEligible      bool          `json:"cacheEligible"`
	Subqueries         []string      `json:"subqueries"`
	Classification     string        `json:"classification"`
	Risk               string        `json:"risk"`
	ContextFingerprint platform.Hash `json:"contextFingerprint"`
	ResolvedReferences bool          `json:"resolvedReferences"`
}

// CursorActor 固定可撤销的授权身份，排除每次委托变化的expiresAt。
func CursorActor(op platform.OperationContext) any {
	return struct {
		Subject, Site, Kind, Session        string
		SessionRevision, PermissionRevision int64
	}{op.Actor.SubjectID, op.Actor.SiteID, op.Actor.Kind, op.Actor.SessionID, op.Actor.SessionRevision, op.Actor.PermissionRevision}
}

// taskRoute 是网关任务路线里本域用到的部分：生效档位和按序备用模型的输入窗口。
type taskRoute struct {
	Resolved struct {
		Profile struct {
			ProfileID string `json:"profileId"`
		} `json:"profile"`
	} `json:"resolved"`
	Candidates []struct {
		Model struct {
			MaxInputTokens  int    `json:"maxInputTokens"`
			MaxOutputTokens int    `json:"maxOutputTokens"`
			ProviderID      string `json:"providerId"`
			ModelID         string `json:"modelId"`
		} `json:"model"`
	} `json:"candidates"`
}

func resolveTaskRoute(ctx context.Context, op platform.OperationContext, taskID string) (_ taskRoute, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(FromContext(ctx))
	try.RejectIf(runtime.Models == nil, platform.CodeDependencyUnavailable, true, "模型任务路由未装配")
	raw := try.Value(runtime.Models.ResolveTaskRoute(ServiceReadContext(ctx, op), struct {
		TaskID    string `json:"taskId"`
		CostClass string `json:"costClass"`
	}{taskID, op.CostClass}))
	var route taskRoute
	try.RejectIf(json.Unmarshal(raw, &route) != nil || route.Resolved.Profile.ProfileID == "", platform.CodeDependencyUnavailable, true, "任务档位解析结果不完整")
	return route, nil
}

// ResolveTaskProfile 向模型网关解析某任务在当前费用类别下的档位，不创建调用或费用。
func ResolveTaskProfile(ctx context.Context, op platform.OperationContext, taskID string) (_ string, caught error) {
	defer try.Return(&caught)
	route := try.Value(resolveTaskRoute(ctx, op, taskID))
	return route.Resolved.Profile.ProfileID, nil
}

// ResolveTaskModel 采用路由首选模型的默认窗口，备用模型不缩小主模型上下文。
func ResolveTaskModel(ctx context.Context, op platform.OperationContext, taskID string, selected ...string) (_ zcode.Model, caught error) {
	defer try.Return(&caught)
	route := try.Value(resolveTaskRoute(ctx, op, taskID))
	try.RejectIf(len(route.Candidates) == 0, platform.CodeDependencyUnavailable, false, "回答模型未配置")
	model := route.Candidates[0].Model
	if len(selected) > 0 && selected[0] != "" {
		found := false
		for _, candidate := range route.Candidates {
			if candidate.Model.ModelID == selected[0] {
				model = candidate.Model
				found = true
				break
			}
		}
		try.RejectIf(!found, platform.CodeDependencyUnavailable, false, "实际模型窗口元数据不可读")
	}
	try.RejectIf(model.MaxInputTokens < 1 || model.MaxOutputTokens < 1, platform.CodeDependencyUnavailable, false, "模型默认窗口元数据不完整")
	return zcode.Model{ProviderID: model.ProviderID, ModelID: model.ModelID, ContextWindow: model.MaxInputTokens, MaxOutputTokens: model.MaxOutputTokens}, nil
}

func ResolveTaskWindow(ctx context.Context, op platform.OperationContext, taskID string) (int, error) {
	model, err := ResolveTaskModel(ctx, op, taskID)
	return model.ContextWindow, err
}

type InvokeModelInput struct {
	Request platform.CreateInvocationInput `json:"request"`
	Stream  bool                           `json:"stream"`
}
type InvokeModelResult = platform.InvokeModelOutcome

// InvokeModel 只装配本域步骤与原准入许可，付费/续读/取消交平台。
func InvokeModel(ctx context.Context, op platform.OperationContext, input InvokeModelInput) (_ InvokeModelResult, caught error) {
	defer try.Return(&caught)
	runtime := try.Value(FromContext(ctx))
	try.RejectIf(runtime.Gateway == nil, platform.CodeDependencyUnavailable, false, "问答模型网关尚未装配")
	if op.CostClass == platform.CostClassQA {
		permit := runtime.Permit()
		try.RejectIf(permit == nil, platform.CodeForbidden, false, "问答模型调用缺少已消费许可")
		input.Request.AdmissionPermit = permit
	}
	key := "qa." + platform.HashBytes([]byte(op.OperationID+":"+input.Request.IDempotencyKey))
	input.Request.IDempotencyKey = key
	outcome, err := modelclient.InvokeModel(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op), runtime.Gateway, op, platform.InvokeModelRequest{Request: input.Request, IDempotencyKey: key, Stream: input.Stream, OnEvent: runtime.OnModelEvent, OnAccepted: runtime.OnModelAccepted})
	if err == nil && outcome.CurrentSnapshot != nil && outcome.CurrentSnapshot.Invocation.RateLimitMessage != nil {
		err = platform.NewError(platform.CodeRateLimited, false, "%s", *outcome.CurrentSnapshot.Invocation.RateLimitMessage)
	}
	return outcome, err
}

// ModelText 只读取网关已持久化的完整winning文本；费用状态另行保留。
func ModelText(outcome InvokeModelResult) (string, error) {
	if outcome.State != "completed" || outcome.CurrentSnapshot == nil || outcome.CurrentSnapshot.Output == nil || outcome.CurrentSnapshot.Output.Text == nil {
		return "", platform.NewError(platform.CodeDependencyUnavailable, false, "模型完整文本尚未持久化，保留原调用待查询")
	}
	return *outcome.CurrentSnapshot.Output.Text, nil
}

// ReadIndexingEnabled 读取站点是否允许全文检索与收录；未装配配置客户端时默认放行。
func ReadIndexingEnabled(ctx context.Context, op platform.OperationContext) (bool, error) {
	runtime, err := FromContext(ctx)
	if err != nil {
		return false, err
	}
	if runtime.SiteConfig == nil {
		return true, nil
	}
	raw, err := runtime.SiteConfig.ReadSiteConfig(ServiceReadContext(ctx, op))
	if err != nil {
		return false, err
	}
	var site struct {
		Config struct {
			IndexingEnabled bool `json:"indexingEnabled"`
		} `json:"config"`
	}
	if err := DecodeResponse(runtime, "SiteConfigReadSiteConfigResult", raw, &site); err != nil {
		return false, err
	}
	return site.Config.IndexingEnabled, nil
}

// ResolveMemory 读取站点长期记忆；记忆服务不可达或为空时回退为稳定空版本，不阻断主回答链路。
func ResolveMemory(ctx context.Context, op platform.OperationContext, taskID, language string) MemoryContext {
	fallback := MemoryContext{TaskID: taskID, Language: language, VersionHash: platform.HashBytes([]byte("published-documents"))}
	runtime, err := FromContext(ctx)
	if err != nil || runtime.Memory == nil || op.Actor.SiteID == "" || op.Actor.SiteID == "system" {
		return fallback
	}
	raw, err := runtime.Memory.ResolveContext(ServiceReadContext(ctx, op), struct {
		TaskID   string `json:"taskId"`
		Language string `json:"language"`
	}{TaskID: taskID, Language: language})
	if err != nil {
		return fallback
	}
	var resolved MemoryContext
	if DecodeResponse(runtime, "MemoryResolveContextResult", raw, &resolved) != nil || resolved.TaskID != taskID || resolved.VersionHash == "" {
		return fallback
	}
	return resolved
}

// ReadSiteOverview 读取知识库维护的全站概括；尚未生成或不可用时返回空字符串。
func ReadSiteOverview(ctx context.Context, op platform.OperationContext) string {
	runtime, err := FromContext(ctx)
	if err != nil || runtime.Knowledge == nil || op.Actor.SiteID == "" || op.Actor.SiteID == "system" {
		return ""
	}
	raw, err := runtime.Knowledge.ReadSiteOverview(ServiceReadContext(ctx, op), struct{}{})
	if err != nil {
		return ""
	}
	var result struct {
		Overview string `json:"overview"`
	}
	if DecodeResponse(runtime, "KnowledgeReadSiteOverviewResult", raw, &result) != nil {
		return ""
	}
	return strings.TrimSpace(result.Overview)
}
