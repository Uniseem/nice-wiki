// Package card 维护文档卡片（每篇已发布文档的概括），并按预算把卡片和文档树压缩成文档索引视图（index.md）。
package card

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
	modelruntime "nice-wiki/modules/knowledge/internal/model"
)

type OperationContext = platform.OperationContext

// Card 是一篇文档的站点基准语言导航概括。
type Card struct {
	Language   string   `json:"language"`
	Title      string   `json:"title"`
	Summary    string   `json:"summary"`
	Topics     []string `json:"topics"`
	Questions  []string `json:"questions"`
	sourceHash string
}

// cardTextRunes 是写卡片时给模型的正文上限。
const cardTextRunes = 12000

const cardInstruction = "从下一条消息的文档资料提炼导航卡片。用语言代码 %s 对应的语言写标题、摘要、主题与问题，保留产品名和配置键原样。" +
	`按此结构返回单个 JSON 对象 {"title":"文档标题","summary":"用一两句概括文档涵盖的内容","topics":["最多八个关键词"],"questions":["最多三个本文档能回答的问题"]}。`

// RefreshCard 在正文或卡片语言变化时用快速文本模型更新文档卡片。
// 卡片只是路由辅助，调用方忽略它的失败，索引照常上线。
func RefreshCard(ctx context.Context, op OperationContext, buildID string, document gen.PublishedRevisionRef, chunks []gen.Chunk) error {
	runtime, err := indexer.RuntimeFromContext(ctx)
	if err != nil {
		return err
	}
	var sourceHash, raw string
	err = runtime.DB.QueryRowContext(ctx, `SELECT source_hash,card_json FROM document_cards WHERE site_id=? AND data_epoch=? AND document_id=?`, op.Actor.SiteID, op.DataEpoch, document.DocumentId).Scan(&sourceHash, &raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return platform.NormalizeIOError(err, platform.CodeInternal, false, "文档卡片不可读")
	}
	var stored Card
	if sourceHash == document.ContentHash && json.Unmarshal([]byte(raw), &stored) == nil && stored.usableIn(runtime.BaseLanguage) {
		return nil
	}
	title, err := documentTitle(ctx, op, runtime, document.DocumentId)
	if err != nil {
		return err
	}
	text := documentText(chunks)
	ctx, err = modelruntime.WithModelOwner(ctx, buildID)
	if err != nil {
		return err
	}
	generated, err := writeCard(ctx, op, runtime, document, title, text)
	if err != nil {
		return err
	}
	return saveCard(ctx, op, runtime, buildID, document, generated, "generated")
}

func (card Card) usableIn(language string) bool {
	return card.Language == language && card.Language != "" && card.Title != ""
}

// documentText 把分块原文按文内顺序拼回正文，截到模型预算以内。
func documentText(chunks []gen.Chunk) string {
	var text strings.Builder
	for _, chunk := range chunks {
		if utf8.RuneCountInString(text.String()) >= cardTextRunes {
			break
		}
		text.WriteString(chunk.Text)
		text.WriteString("\n")
	}
	return clip(text.String(), cardTextRunes)
}

func clip(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit])
}

// writeCard 用文本模型读正文写卡片。
func writeCard(ctx context.Context, op OperationContext, runtime indexer.Runtime, document gen.PublishedRevisionRef, title, text string) (Card, error) {
	route, err := indexer.ReadTaskRoute(ctx, op, runtime, "knowledge.summary")
	if err != nil {
		return Card{}, err
	}
	payload, _ := json.Marshal(struct {
		Title string `json:"title"`
		Text  string `json:"text"`
	}{title, text})
	key := "card." + platform.HashBytes([]byte(runtime.BaseLanguage+"\x00"+document.ContentHash))
	outcome, err := modelruntime.InvokeModel(ctx, op, modelruntime.InvokeModelInput{SemanticKey: key, Request: platform.CreateInvocationInput{
		TaskID: "knowledge.summary", ProfileID: platform.Identifier(route.Profile.ProfileID), ExpectedRouteVersion: platform.Hash(route.RouteVersion), Capability: platform.CapabilityChat,
		MaximumOutputTokens: 600, IDempotencyKey: key,
		Messages: []platform.GatewayMessage{{Role: "system", Content: fmt.Sprintf(cardInstruction, runtime.BaseLanguage)}, {Role: "user", Content: string(payload)}},
	}})
	if err != nil {
		return Card{}, err
	}
	reply, err := modelruntime.CompletedText(outcome, 16384)
	if err != nil {
		return Card{}, err
	}
	reply = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(reply), "```json"), "```"))
	var card Card
	if json.Unmarshal([]byte(reply), &card) != nil || strings.TrimSpace(card.Summary) == "" {
		return Card{}, platform.NewError(platform.CodeUnsupportedSchema, false, "文档卡片不是约定的JSON")
	}
	card.Language = runtime.BaseLanguage
	card.Title = clip(strings.TrimSpace(card.Title), 200)
	if card.Title == "" {
		card.Title = title
	}
	card.Summary = clip(strings.TrimSpace(card.Summary), 600)
	card.Topics = trimList(card.Topics, 8, 60)
	card.Questions = trimList(card.Questions, 3, 200)
	return card, nil
}

func trimList(values []string, count, runes int) []string {
	result := make([]string, 0, min(len(values), count))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" && len(result) < count {
			result = append(result, clip(value, runes))
		}
	}
	return result
}

func saveCard(ctx context.Context, op OperationContext, runtime indexer.Runtime, buildID string, document gen.PublishedRevisionRef, card Card, origin string) error {
	raw, err := platform.CanonicalJSON(card)
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "文档卡片无法编码")
	}
	_, err = runtime.DB.ExecContext(ctx, `INSERT INTO document_cards(site_id,data_epoch,document_id,source_hash,card_json,card_hash,origin,updated_at)
 SELECT b.site_id,b.data_epoch,b.document_id,?,?,?,?,? FROM builds b
 JOIN generation_watermarks w ON w.site_id=b.site_id AND w.data_epoch=b.data_epoch AND w.document_id=b.document_id AND w.space_id=b.space_id AND w.generation=b.generation
 WHERE b.site_id=? AND b.data_epoch=? AND b.document_id=? AND b.build_id=?
 ON CONFLICT(site_id,data_epoch,document_id) DO UPDATE SET source_hash=excluded.source_hash,card_json=excluded.card_json,card_hash=excluded.card_hash,origin=excluded.origin,updated_at=excluded.updated_at`,
		document.ContentHash, string(raw), platform.HashBytes(raw), origin, platform.Now(), op.Actor.SiteID, op.DataEpoch, document.DocumentId, buildID)
	return platform.NormalizeIOError(err, platform.CodeInternal, false, "文档卡片保存失败")
}
