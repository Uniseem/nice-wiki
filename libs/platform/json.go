package platform

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// DecodeJSON 严格解码单个 JSON 值，拒绝未知字段和尾随数据。
func DecodeJSON(raw []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("JSON包含多余内容")
	}
	return nil
}
