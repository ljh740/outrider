// Package apperr 定义 CLI 统一的结构化错误与退出码。
package apperr

import (
	"errors"
	"fmt"
)

// 退出码：调用方（含 Herdr mod 与远端转发）依赖这些数值，保持稳定。
const (
	ExitOK         = 0
	ExitInternal   = 1
	ExitUsage      = 2 // 参数或输入 JSON 不合法
	ExitNotFound   = 3
	ExitConflict   = 4 // 序号冲突、幂等冲突、状态不允许
	ExitPermission = 5
	ExitIdentity   = 6
	ExitProject    = 7
	ExitRemote     = 8
)

// Error 是可序列化为 {"error":{code,message}} 的业务错误。
type Error struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable,omitempty"`
	Exit      int    `json:"-"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func New(exit int, code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Exit: exit}
}

func Usage(format string, args ...any) *Error {
	return New(ExitUsage, "usage", format, args...)
}

func Invalid(format string, args ...any) *Error {
	return New(ExitUsage, "invalid_input", format, args...)
}

func NotFound(format string, args ...any) *Error {
	return New(ExitNotFound, "not_found", format, args...)
}

func Permission(format string, args ...any) *Error {
	return New(ExitPermission, "permission_denied", format, args...)
}

func InvalidState(format string, args ...any) *Error {
	return New(ExitConflict, "invalid_state", format, args...)
}

// From 把任意错误归一为 *Error；未知错误作为 internal。
func From(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Code: "internal", Message: err.Error(), Exit: ExitInternal}
}
