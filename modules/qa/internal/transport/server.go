// Package transport 映射已完成用例；完整服务仍须绑定全部合同路由。
package transport

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/admin"
	"nice-wiki/modules/qa/internal/answer"
	"nice-wiki/modules/qa/internal/conversation"
	qadebug "nice-wiki/modules/qa/internal/debug"
	"nice-wiki/modules/qa/internal/feedback"
	"nice-wiki/modules/qa/internal/gen"
	"nice-wiki/modules/qa/internal/stream"
	"nice-wiki/modules/qa/internal/turn"
)

// NewOperationHandlers 仅交平台NewServiceHandler装配，统一校验、鉴权及门禁在该入口完成。
func NewOperationHandlers(bind func(context.Context) context.Context) map[string]http.Handler {
	api := apivalidate.BoundAPI{Bind: bind, Missing: "缺少可信服务入口"}
	const invalid = "请求正文不可读"
	ok := func(run apivalidate.Operation) http.Handler { return api.Handle(http.StatusOK, run) }
	noStore := func(run apivalidate.Operation) http.Handler {
		handler := ok(run)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			handler.ServeHTTP(w, r)
		})
	}
	return map[string]http.Handler{
		"cancelTurn": ok(apivalidate.Body(turn.CancelTurn, invalid, apivalidate.MatchPath("turnId", "路径与取消轮次不一致", func(i *gen.CancelTurnInput) string { return i.TurnId }))),
		"deleteConversation": ok(apivalidate.Read(conversation.DeleteConversation, func(r *http.Request) conversation.DeleteConversationInput {
			return conversation.DeleteConversationInput{ConversationId: r.PathValue("conversationId"), IdempotencyKey: r.Header.Get("Idempotency-Key")}
		})),
		"createConversation": api.Handle(http.StatusCreated, apivalidate.Body(conversation.CreateConversation, invalid, nil)),
		"startTurn":          api.Handle(http.StatusAccepted, apivalidate.Body(turn.StartTurn, invalid, nil)),
		"searchDocuments":    ok(apivalidate.Body(answer.SearchDocuments, invalid, nil)),
		"createDebugTurn":    api.Handle(http.StatusAccepted, apivalidate.Body(qadebug.CreateDebugTurn, invalid, nil)),
		"recordFeedback":     ok(apivalidate.Body(feedback.RecordFeedback, invalid, apivalidate.MatchPath("turnId", "路径与反馈轮次不一致", func(i *gen.RecordFeedbackInput) string { return i.TurnId }))),
		"getConversation": ok(apivalidate.Read(conversation.GetConversation, func(r *http.Request) conversation.GetConversationInput {
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			return conversation.GetConversationInput{ConversationID: r.PathValue("conversationId"), Cursor: r.URL.Query().Get("cursor"), Limit: limit}
		})),
		"putQaPolicy":          ok(apivalidate.Body(admin.PutQaPolicy, invalid, nil)),
		"readQaPolicy":         ok(apivalidate.Read(admin.ReadQaPolicy, nil)),
		"readPublicCapability": noStore(apivalidate.Read(admin.ReadPublicCapability, nil)),
		"listTurnRecords": ok(apivalidate.Read(admin.ListTurnRecords, func(r *http.Request) admin.ListTurnRecordsInput {
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			filter := r.URL.Query().Get("filter")
			if filter == "" {
				filter = "all"
			}
			return admin.ListTurnRecordsInput{Page: admin.RecordPage{Cursor: r.URL.Query().Get("cursor"), Limit: limit}, Filter: filter, Language: r.URL.Query().Get("language")}
		})),
		"readTurnRecord": ok(apivalidate.Read(admin.ReadTurnRecord, func(r *http.Request) admin.ReadTurnRecordInput {
			return admin.ReadTurnRecordInput{TurnID: r.PathValue("turnId")}
		})),
		"readDebugTurn": ok(apivalidate.Read(qadebug.ReadDebugTurn, func(r *http.Request) qadebug.ReadDebugTurnInput {
			after, _ := strconv.Atoi(r.URL.Query().Get("afterSequence"))
			return qadebug.ReadDebugTurnInput{DebugID: r.PathValue("debugId"), AfterSequence: after}
		})),
		"resumeAnswerStream": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveAnswerStream(w, r, api) }),
	}
}

// serveAnswerStream 排他续读，心跳不持久化；过期在发送headers前返回410。
func serveAnswerStream(w http.ResponseWriter, r *http.Request, api apivalidate.BoundAPI) {
	ctx, op, err := api.Context(r)
	if err != nil {
		apivalidate.WriteResult(w, op, 0, nil, err)
		return
	}
	after, _ := strconv.Atoi(r.URL.Query().Get("afterSequence"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if last := r.Header.Get("Last-Event-ID"); last != "" {
		value, err := strconv.Atoi(last)
		if err != nil || value < 0 {
			apivalidate.WriteResult(w, op, 0, nil, platform.NewError(platform.CodeValidation, false, "流续读游标不合法"))
			return
		}
		after = max(after, value)
	}
	input := stream.ResumeAnswerStreamInput{TurnID: r.PathValue("turnId"), AfterSequence: after, Limit: limit}
	batch, err := stream.ResumeAnswerStream(ctx, op, input)
	if err != nil {
		apivalidate.WriteResult(w, op, 0, nil, err)
		return
	}
	work, cancel := context.WithTimeout(ctx, 5*time.Minute)
	reader := &answerEventStream{op: op, input: input, batch: batch, cancel: cancel}
	_ = apivalidate.ServeJSONEventStream(work, w, reader)
}

// answerEventStream只负责本域持久事件的排他读取；通用心跳和背压由平台提供。
type answerEventStream struct {
	op     platform.OperationContext
	input  stream.ResumeAnswerStreamInput
	batch  stream.ResumeAnswerStreamResult
	cancel context.CancelFunc
}

func (reader *answerEventStream) Next(ctx context.Context) (_ platform.SSEFrame, caught error) {
	defer try.Return(&caught)
	for {
		if len(reader.batch.Events) > 0 {
			event := reader.batch.Events[0]
			reader.batch.Events = reader.batch.Events[1:]
			reader.input.AfterSequence = event.Sequence
			raw, err := json.Marshal(event)
			try.RejectIf(err != nil, platform.CodeIntegrityError, false, "流事件无法编码")
			return platform.SSEFrame{ID: strconv.Itoa(event.Sequence), Event: string(event.Event), Data: raw}, nil
		}
		if reader.batch.Terminal {
			return platform.SSEFrame{}, io.EOF
		}
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return platform.SSEFrame{}, ctx.Err()
		case <-timer.C:
		}
		batch := try.Value(stream.ResumeAnswerStream(ctx, reader.op, reader.input))
		reader.batch = batch
	}
}
func (reader *answerEventStream) Close() error { reader.cancel(); return nil }
