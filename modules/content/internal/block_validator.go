package content

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/content/internal/gen"
)

type ValidateBlockTreeInput struct {
	Body         DocumentBody  `json:"body"`
	DocumentID   Identifier    `json:"documentId"`
	PreviousBody *DocumentBody `json:"previousBody"`
}
type ValidateBlockTreeResult struct {
	Valid    bool         `json:"valid"`
	BlockIDs []Identifier `json:"blockIds"`
}
type blockTreeValidation struct {
	seen    map[string]bool
	ids     []Identifier
	version int
}

// ValidateBlockTree 核本树语义与所有节点ID；历史退役ID由提交事务的ledger核验。
func ValidateBlockTree(ctx context.Context, op OperationContext, input ValidateBlockTreeInput) (_ ValidateBlockTreeResult, caught error) {
	defer try.Return(&caught)
	value := try.Value(bodyJSONValue(input.Body))
	state := blockTreeValidation{seen: map[string]bool{}, ids: make([]Identifier, 0), version: input.Body.SchemaVersion}
	for _, child := range value.(map[string]any)["content"].([]any) {
		try.Check(state.visit(child.(map[string]any), 1))
	}
	return ValidateBlockTreeResult{Valid: true, BlockIDs: state.ids}, nil
}

func (state *blockTreeValidation) visit(node map[string]any, depth int) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(depth > 32, platform.CodeValidation, false, "正文块树超过32层")
	attrs, _ := node["attrs"].(map[string]any)
	for _, key := range []string{"blockId", "itemId", "cellId", "rowId", "columnId"} {
		if id, ok := attrs[key].(string); ok {
			try.RejectIf(state.seen[id], platform.CodeValidation, false, "正文稳定ID重复")
			state.seen[id] = true
			state.ids = append(state.ids, id)
			try.RejectIf(len(state.ids) > 10000, platform.CodeValidation, false, "正文节点总数超过10000")
		}
	}
	kind := node["type"].(string)
	switch kind {
	case "paragraph", "heading":
		if _, hasAlignment := attrs["align"]; hasAlignment && state.version < 2 {
			return platform.NewError(platform.CodeValidation, false, "段落对齐需要正文格式 2")
		}
		return validateInlineNodes(node["content"].([]any), state.version)
	case "codeBlock":
		// 代码保留原文，不作为HTML，也不按普通行内文本改写。
		return nil
	case "mathBlock":
		return validateContentMath(attrs["latex"].(string))
	case "listItem", "taskItem":
		children := node["content"].([]any)
		try.RejectIf(children[0].(map[string]any)["type"] != "paragraph", platform.CodeValidation, false, "列表项首块必须为段落")
	case "table":
		if _, err := ValidateTableGrid(ValidateTableGridInput{Table: node}); err != nil {
			return err
		}
	case "columns":
		if _, err := ValidateColumns(ValidateColumnsInput{Columns: node}); err != nil {
			return err
		}
	case "image", "drawing":
		try.Check(validateInlineNodes(attrs["caption"].([]any), state.version))
	}
	children, _ := node["content"].([]any)
	for _, child := range children {
		try.Check(state.visit(child.(map[string]any), depth+1))
	}
	return nil
}

func validateInlineNodes(nodes []any, version int) (caught error) {
	defer try.Return(&caught)
	for _, value := range nodes {
		node := value.(map[string]any)
		switch node["type"] {
		case "text":
			try.RejectIf(strings.ContainsRune(node["text"].(string), 0), platform.CodeValidation, false, "行内文本不能包含NUL")
			seen := map[string]bool{}
			for _, markValue := range node["marks"].([]any) {
				mark := markValue.(map[string]any)
				kind := mark["type"].(string)
				try.RejectIf(kind == "annotation" && version < 2, platform.CodeValidation, false, "手绘标注需要正文格式 2")
				try.RejectIf(seen[kind], platform.CodeValidation, false, "同种行内格式不能重复")
				seen[kind] = true
				if kind == "link" {
					target := mark["attrs"].(map[string]any)["target"].(map[string]any)
					if target["kind"] == "external" {
						try.Check(validateContentLink(target["href"].(string)))
					}
				}
			}
		case "inlineMath":
			try.Check(validateContentMath(node["attrs"].(map[string]any)["latex"].(string)))
		}
	}
	return nil
}

func validateContentLink(href string) error {
	parsed, err := url.Parse(href)
	if err != nil || parsed.User != nil {
		return platform.NewError(platform.CodeValidation, false, "外链必须是无用户凭据的安全URL")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		if parsed.Host != "" {
			return nil
		}
	case "mailto":
		if parsed.Opaque != "" || parsed.Path != "" {
			return nil
		}
	}
	return platform.NewError(platform.CodeValidation, false, "外链只允许http、https或mailto")
}

var contentMathCommands = regexp.MustCompile(`\\([A-Za-z]+)`)

func validateContentMath(latex string) error {
	for _, match := range contentMathCommands.FindAllStringSubmatch(latex, -1) {
		switch strings.ToLower(match[1]) {
		case "input", "include", "includegraphics", "openin", "openout", "read", "write", "href", "url", "htmlclass", "htmlid", "htmlstyle", "htmldata":
			return platform.NewError(platform.CodeValidation, false, "公式不允许文件、网络或HTML宏")
		}
	}
	return nil
}

func contentInteger(value any) int    { return int(contentNumber(value)) }
func contentNumber(value any) float64 { number, _ := value.(json.Number).Float64(); return number }

type DocumentBody = gen.DocumentBody

const currentBodySchemaVersion = 2

type CanonicalizeBodyInput struct {
	Body DocumentBody `json:"body"`
}
type CanonicalizeBodyResult struct {
	UTF8        string `json:"utf8"`
	ContentHash Hash   `json:"contentHash"`
}
type HashBlockInput struct {
	Block gen.Block `json:"block"`
}
type HashBlockResult struct {
	BlockHash Hash `json:"blockHash"`
}

// CanonicalizeBody 保留文字与数组顺序，只规范键及可交换的mark类型顺序。
func CanonicalizeBody(input CanonicalizeBodyInput) (_ CanonicalizeBodyResult, caught error) {
	defer try.Return(&caught)
	value := try.Value(bodyJSONValue(input.Body))
	raw := try.Value(canonicalContentValue(value))
	try.RejectIf(len(raw) > maxBodyBytes, platform.CodeValidation, false, "正文规范JSON超过硬上限")
	return CanonicalizeBodyResult{UTF8: string(raw), ContentHash: platform.HashBytes(raw)}, nil
}

// HashBlock 包含稳定ID、全部呈现属性、不可变资源引用及有序后代。
func HashBlock(input HashBlockInput) (_ HashBlockResult, caught error) {
	defer try.Return(&caught)
	value := try.Value(bodyJSONValue(input.Block))
	raw := try.Value(canonicalContentValue(value))
	return HashBlockResult{BlockHash: platform.HashBytes(raw)}, nil
}

func bodyJSONValue(input any) (_ any, caught error) {
	defer try.Return(&caught)
	raw, err := json.Marshal(input)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "正文值无法编码")
	try.RejectIf(len(raw) > maxBodyBytes, platform.CodeValidation, false, "正文JSON超过硬上限")
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	// raw刚由Marshal生成；此处只转换表示，不重复校验schema。
	_ = decoder.Decode(&value)
	return value, nil
}

func canonicalContentValue(value any) ([]byte, error) {
	orderContentMarks(value)
	return platform.CanonicalJSON(value)
}

func orderContentMarks(value any) {
	switch node := value.(type) {
	case map[string]any:
		if marks, ok := node["marks"].([]any); ok {
			sort.SliceStable(marks, func(i, j int) bool {
				return marks[i].(map[string]any)["type"].(string) < marks[j].(map[string]any)["type"].(string)
			})
		}
		for _, child := range node {
			orderContentMarks(child)
		}
	case []any:
		for _, child := range node {
			orderContentMarks(child)
		}
	}
}

type ValidateColumnsInput struct {
	Columns map[string]any `json:"columns"`
}
type ValidateColumnsResult struct {
	Valid bool `json:"valid"`
}

func ValidateColumns(input ValidateColumnsInput) (ValidateColumnsResult, error) {
	if err := validateColumnsNode(input.Columns); err != nil {
		return ValidateColumnsResult{}, err
	}
	return ValidateColumnsResult{Valid: true}, nil
}

func validateColumnsNode(node map[string]any) (caught error) {
	defer try.Return(&caught)
	columns := node["content"].([]any)
	ratios := node["attrs"].(map[string]any)["widthRatios"].([]any)
	try.RejectIf(len(columns) != len(ratios), platform.CodeValidation, false, "分栏比例数量与列不一致")
	total := 0.0
	for _, ratio := range ratios {
		total += contentNumber(ratio)
	}
	try.RejectIf(math.Abs(total-1) > 1e-6, platform.CodeValidation, false, "分栏比例之和必须为1")
	seen := map[string]bool{}
	for _, columnValue := range columns {
		column := columnValue.(map[string]any)
		id := column["attrs"].(map[string]any)["columnId"].(string)
		try.RejectIf(seen[id], platform.CodeValidation, false, "分栏ID重复")
		seen[id] = true
		try.RejectIf(hasNestedColumns(column), platform.CodeValidation, false, "分栏不能嵌套分栏")
	}
	return nil
}

func hasNestedColumns(node map[string]any) bool {
	pending := []map[string]any{node}
	for len(pending) > 0 {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if current["type"] == "columns" {
			return true
		}
		children, _ := current["content"].([]any)
		for _, child := range children {
			pending = append(pending, child.(map[string]any))
		}
	}
	return false
}

type ValidateTableGridInput struct {
	Table map[string]any `json:"table"`
}
type ValidateTableGridResult struct {
	Rows    int `json:"rows"`
	Columns int `json:"columns"`
}

func ValidateTableGrid(input ValidateTableGridInput) (ValidateTableGridResult, error) {
	return validateTableGridNode(input.Table)
}

// validateTableGridNode 按行放起始单元格，所有被跨行覆盖的位置也必须有唯一来源。
func validateTableGridNode(table map[string]any) (_ ValidateTableGridResult, caught error) {
	defer try.Return(&caught)
	rows := table["content"].([]any)
	grid := make([][30]bool, len(rows))
	width := 0
	seen := map[string]bool{}
	for rowIndex, rowValue := range rows {
		column := 0
		for _, cellValue := range rowValue.(map[string]any)["content"].([]any) {
			cell := cellValue.(map[string]any)
			attrs := cell["attrs"].(map[string]any)
			id := attrs["cellId"].(string)
			try.RejectIf(seen[id], platform.CodeValidation, false, "表格单元格ID重复")
			seen[id] = true
			rowspan, colspan := contentInteger(attrs["rowspan"]), contentInteger(attrs["colspan"])
			for column < 30 && grid[rowIndex][column] {
				column++
			}
			try.RejectIf(rowIndex+rowspan > len(rows) || column+colspan > 30, platform.CodeValidation, false, "表格跨度超出边界")
			if widths, ok := attrs["colwidth"].([]any); ok && len(widths) != colspan {
				return ValidateTableGridResult{}, platform.NewError(platform.CodeValidation, false, "表格列宽数量与跨度不一致")
			}
			for r := rowIndex; r < rowIndex+rowspan; r++ {
				for c := column; c < column+colspan; c++ {
					try.RejectIf(grid[r][c], platform.CodeValidation, false, "表格单元格覆盖重叠")
					grid[r][c] = true
				}
			}
			column += colspan
			if column > width {
				width = column
			}
		}
	}
	try.RejectIf(width == 0, platform.CodeValidation, false, "表格必须覆盖至少一列")
	for _, row := range grid {
		for column := 0; column < width; column++ {
			try.RejectIf(!row[column], platform.CodeValidation, false, "表格单元格覆盖存在空洞")
		}
	}
	return ValidateTableGridResult{Rows: len(rows), Columns: width}, nil
}

type EnsureTreeAcyclicInput struct {
	Documents []gen.DocumentMetadata `json:"documents"`
	MovingID  *Identifier            `json:"movingId"`
	ParentID  *Identifier            `json:"parentId"`
}

type EnsureTreeAcyclicResult struct {
	Valid       bool         `json:"valid"`
	Descendants []Identifier `json:"descendants"`
}

// EnsureTreeAcyclic 先核完整原树，再核移动整棵子树后的层级；不修改输入。
func EnsureTreeAcyclic(input EnsureTreeAcyclicInput) (_ EnsureTreeAcyclicResult, caught error) {
	defer try.Return(&caught)
	index := make(map[Identifier]int, len(input.Documents))
	children := make(map[Identifier][]int, len(input.Documents))
	for i, document := range input.Documents {
		if _, found := index[document.DocumentId]; found {
			return EnsureTreeAcyclicResult{}, platform.NewError(platform.CodeIntegrityError, false, "文档树包含重复ID")
		}
		index[document.DocumentId] = i
	}
	for i, document := range input.Documents {
		if document.ParentId == nil {
			continue
		}
		if _, found := index[*document.ParentId]; !found {
			return EnsureTreeAcyclicResult{}, platform.NewError(platform.CodeIntegrityError, false, "文档树缺少父节点")
		}
		children[*document.ParentId] = append(children[*document.ParentId], i)
	}
	depths := try.Value(documentTreeDepths(input.Documents, index))
	result := EnsureTreeAcyclicResult{Valid: true, Descendants: make([]Identifier, 0)}
	if input.MovingID == nil {
		return result, nil
	}
	movingIndex, found := index[*input.MovingID]
	try.RejectIf(!found, platform.CodeValidation, false, "拟移文档不存在")
	parentDepth := 0
	if input.ParentID != nil {
		parentIndex, found := index[*input.ParentID]
		try.RejectIf(!found, platform.CodeValidation, false, "拟父文档不存在")
		try.RejectIf(*input.ParentID == *input.MovingID, platform.CodeValidation, false, "文档不能移入自身")
		parentDepth = depths[parentIndex]
	}
	subtreeHeight := 1
	pending := append([]int(nil), children[*input.MovingID]...)
	for len(pending) > 0 {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		document := input.Documents[current]
		try.RejectIf(input.ParentID != nil && document.DocumentId == *input.ParentID, platform.CodeValidation, false, "文档不能移入自身后代")
		result.Descendants = append(result.Descendants, document.DocumentId)
		height := depths[current] - depths[movingIndex] + 1
		if height > subtreeHeight {
			subtreeHeight = height
		}
		pending = append(pending, children[document.DocumentId]...)
	}
	try.RejectIf(parentDepth+subtreeHeight > 32, platform.CodeValidation, false, "移动后文档树超过32层")
	sort.Strings(result.Descendants)
	return result, nil
}

// documentTreeDepths 沿父链作三色遍历，根为第一层，避免递归不合法长链。
func documentTreeDepths(documents []gen.DocumentMetadata, index map[Identifier]int) (_ []int, caught error) {
	defer try.Return(&caught)
	colors := make([]uint8, len(documents))
	depths := make([]int, len(documents))
	for i := range documents {
		if colors[i] == 2 {
			continue
		}
		path := make([]int, 0, 32)
		current := i
		baseDepth := 0
		for {
			if colors[current] == 2 {
				baseDepth = depths[current]
				break
			}
			try.RejectIf(colors[current] == 1, platform.CodeIntegrityError, false, "文档树包含环")
			colors[current] = 1
			path = append(path, current)
			if documents[current].ParentId == nil {
				break
			}
			current = index[*documents[current].ParentId]
		}
		for j := len(path) - 1; j >= 0; j-- {
			baseDepth++
			try.RejectIf(baseDepth > 32, platform.CodeValidation, false, "文档树超过32层")
			depths[path[j]] = baseDepth
			colors[path[j]] = 2
		}
	}
	return depths, nil
}
