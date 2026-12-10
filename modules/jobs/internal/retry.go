package internal

import (
	"context"

	"nice-wiki/libs/platform"
)

type ClassifyFailureInput struct {
	ErrorCode       string
	Attempt         int64
	CancelRequested bool
}

type ClassifyFailureResult struct {
	Retryable     bool
	TerminalState string
}

// ClassifyFailure 归档业务失败，安全取消和待确认的孤儿任务单独记录。
func ClassifyFailure(ctx context.Context, op OperationContext, in ClassifyFailureInput) (ClassifyFailureResult, error) {
	if _, known := platform.ProblemHTTPStatus[in.ErrorCode]; !known {
		return ClassifyFailureResult{}, platform.NewError(platform.CodeValidation, false, "任务失败必须使用公共错误码")
	}
	if in.ErrorCode == platform.CodeCancelled {
		if !in.CancelRequested {
			return ClassifyFailureResult{}, platform.NewError(platform.CodeValidation, false, "任务尚未请求安全取消")
		}
		return ClassifyFailureResult{TerminalState: "cancelled"}, nil
	}
	if in.CancelRequested {
		return ClassifyFailureResult{TerminalState: "orphan"}, nil
	}
	return ClassifyFailureResult{TerminalState: "dead-letter"}, nil
}
