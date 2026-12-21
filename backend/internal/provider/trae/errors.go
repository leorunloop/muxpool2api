package trae

import (
	"errors"
	"fmt"
)

// ErrorKind 区分 Trae 错误的来源，供数据面按当前契约映射 HTTP 状态。
type ErrorKind int

const (
	KindUpstream ErrorKind = iota
	KindBadRequest
	KindAuth
	KindNotFound
	KindConflict
	KindUnavailable
)

// Error 是 Trae 通道的统一错误类型，字段与 Python 的 TraeError 对齐。
type Error struct {
	Msg    string
	Status int
	Code   string
	Kind   ErrorKind
}

func (e *Error) Error() string { return e.Msg }

func newError(kind ErrorKind, status int, code, msg string) *Error {
	return &Error{Msg: msg, Status: status, Code: code, Kind: kind}
}

// BadRequest 对应 400 参数错误。
func BadRequest(format string, args ...any) *Error {
	return newError(KindBadRequest, 400, "", fmt.Sprintf(format, args...))
}

// AuthError 对应上游鉴权失败（数据面映射为 502）。
func AuthError(format string, args ...any) *Error {
	return newError(KindAuth, 401, "", fmt.Sprintf(format, args...))
}

// AuthErrorCode 带业务 code 的鉴权错误。
func AuthErrorCode(code, msg string) *Error {
	return newError(KindAuth, 401, code, msg)
}

// NotFound 对应 404 资源不存在。
func NotFound(format string, args ...any) *Error {
	return newError(KindNotFound, 404, "", fmt.Sprintf(format, args...))
}

// Conflict 对应 409 冲突。
func Conflict(format string, args ...any) *Error {
	return newError(KindConflict, 409, "", fmt.Sprintf(format, args...))
}

// UpstreamError 对应上游返回的非 2xx。
func UpstreamError(status int, format string, args ...any) *Error {
	return newError(KindUpstream, status, "", fmt.Sprintf(format, args...))
}

// Unavailable 对应网络不可达等 503 情形。
func Unavailable(format string, args ...any) *Error {
	return newError(KindUnavailable, 503, "", fmt.Sprintf(format, args...))
}

// asError 取出 Trae 错误；不是 Trae 错误时返回 nil。
func asError(err error) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return nil
}
