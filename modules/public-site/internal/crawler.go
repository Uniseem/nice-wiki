package publicsite

import (
	"context"
	"strings"
	"time"

	"nice-wiki/libs/platform"
)

func CrawlerFamily(userAgent string) string {
	userAgent = strings.ToLower(userAgent)
	for _, family := range []string{"GPTBot", "ChatGPT-User", "ClaudeBot", "PerplexityBot", "Googlebot", "Bingbot"} {
		if strings.Contains(userAgent, strings.ToLower(family)) {
			return family
		}
	}
	return ""
}

// recordCrawlerAccess 只传固定爬虫类别，不传访客地址或User-Agent原文，统计失败不影响Markdown读取。
func recordCrawlerAccess(ctx context.Context, op platform.OperationContext, directory LinkDirectory, documentID, locale string) {
	if directory.Analytics == nil || directory.CrawlerFamily == "" {
		return
	}
	deadline := time.Now().UTC().Add(time.Second)
	if current, err := platform.ParseTimestamp(op.Deadline); err == nil && current.Before(deadline) {
		deadline = current
	}
	id := platform.NewIdentifier()
	serviceOp := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: id, CallerService: "public-site", DataEpoch: op.DataEpoch, Deadline: deadline.Format(time.RFC3339Nano),
		Actor: platform.AuthContext{Kind: "service", SubjectID: "public-site", SiteID: op.Actor.SiteID, ExpiresAt: deadline.Format(time.RFC3339Nano), Grants: []string{}}}
	work, cancel := context.WithDeadline(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), serviceOp), deadline)
	defer cancel()
	_, _ = directory.Analytics.RecordCrawlerAccess(work, map[string]any{"documentId": documentID, "locale": locale, "crawlerFamily": directory.CrawlerFamily, "status": 200}, platform.NewIdentifier())
}
