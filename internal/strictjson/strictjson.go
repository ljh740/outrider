// Package strictjson 解析来自外部的 JSON，拒绝未知字段和多余内容。
package strictjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/ljh740/outrider/internal/apperr"
)

// MaxInput 是单个输入 JSON 的字节上限。
const MaxInput = 1 << 20

// Decode 解析单个 JSON 对象：拒绝未知字段、类型错误、尾随内容与过大输入。
func Decode(r io.Reader, v any) error { return DecodeLimit(r, v, MaxInput) }

// DecodeLimit 同 Decode，可指定字节上限。
func DecodeLimit(r io.Reader, v any, limit int) error {
	data, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return apperr.Invalid("cannot read input: %v", err)
	}
	if len(data) > limit {
		return apperr.Invalid("input exceeds %d bytes", limit)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return apperr.Invalid("invalid JSON input: %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return apperr.Invalid("invalid JSON input: unexpected trailing content")
	}
	return nil
}
