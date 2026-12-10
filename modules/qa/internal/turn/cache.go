package turn

import (
	"context"
	"encoding/json"
	"errors"

	"nice-wiki/libs/platform"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

func answerCacheKey(record qaruntime.TurnRecord, document, contextHash, guideVersion, profile, overview string) string {
	// 首轮原样问题、页面、语言、策略、站点记忆和公开文档树必须相同。
	fields := []string{"pageindex-v1", record.Operation.Actor.SiteID, record.Operation.DataEpoch, record.SubjectID, record.Operation.Actor.SessionID, record.Turn.QuestionHash, record.Language, document, contextHash, guideVersion, profile, platform.HashBytes([]byte(overview))}
	raw, _ := json.Marshal(fields)
	return platform.HashBytes(raw)
}

func canReuseAnswer(source, current qaruntime.TurnRecord) bool {
	return source.SubjectID == current.SubjectID && source.Operation.Actor.SessionID == current.Operation.Actor.SessionID && source.State == "completed" && source.AnswerKind == "answered" && len(source.Citations) > 0
}

func cachedAnswerUnavailable(err error) bool {
	var problem *platform.Error
	return errors.As(err, &problem) && (problem.Code == platform.CodeStaleResult || problem.Code == platform.CodeNotFound || problem.Code == platform.CodeGone)
}

func reuseCachedAnswer(ctx context.Context, op OperationContext, record qaruntime.TurnRecord, sourceID, lease string) (bool, error) {
	tx, err := qaruntime.BeginRead(ctx, op)
	if err != nil {
		return false, err
	}
	source, err := qaruntime.ReadTurn(tx, op, sourceID, false)
	tx.Close()
	if cachedAnswerUnavailable(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !canReuseAnswer(source, record) {
		return false, nil
	}
	// CompleteTurn 先核对每条引用，然后原子提交缓存活动、正文和引用事件。
	_, err = CompleteTurn(ctx, op, CompleteTurnInput{TurnID: record.Turn.TurnId, Answer: source.Answer, Citations: source.Citations, LeaseID: lease, AnswerKind: "cached", TokenCount: len(source.Answer)/4 + 1, CacheHit: string(gen.Exact), cacheSource: sourceID})
	if cachedAnswerUnavailable(err) {
		return false, nil
	}
	return err == nil, err
}
