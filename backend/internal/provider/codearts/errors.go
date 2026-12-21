package codearts

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Kind 是 CodeArts 错误分类，按当前规范异常层级。
type Kind int

const (
	// KindError 是通用上游错误。
	KindError Kind = iota
	// KindUnavailable 表示网络不可达。
	KindUnavailable
	// KindAuth 表示凭证失效 / 被拒。
	KindAuth
	// KindBadRequest 表示请求参数被上游拒绝。
	KindBadRequest
	// KindNotFound 表示上游 404。
	KindNotFound
	// KindConflict 表示上游 409。
	KindConflict
	// KindUpstream 表示 HTTP 200 但 SSE 内嵌业务错误。
	KindUpstream
)

// Error 是 CodeArts 通道错误。
type Error struct {
	Kind    Kind
	Message string
	Status  int
	Code    string
}

func (e *Error) Error() string { return e.Message }

// newError 构造错误。
func newError(kind Kind, status int, code, format string, args ...any) *Error {
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...), Status: status, Code: code}
}

// Errorf 构造通用错误。
func Errorf(format string, args ...any) *Error {
	return newError(KindError, 0, "", format, args...)
}

// Unavailablef 构造网络不可达错误。
func Unavailablef(format string, args ...any) *Error {
	return newError(KindUnavailable, 0, "", format, args...)
}

// AuthErrorf 构造凭证错误。
func AuthErrorf(format string, args ...any) *Error {
	return newError(KindAuth, http.StatusUnauthorized, "", format, args...)
}

// BadRequestf 构造参数错误。
func BadRequestf(format string, args ...any) *Error {
	return newError(KindBadRequest, http.StatusBadRequest, "", format, args...)
}

// NotFoundf 构造未找到错误。
func NotFoundf(format string, args ...any) *Error {
	return newError(KindNotFound, http.StatusNotFound, "", format, args...)
}

// UpstreamErrorf 构造 SSE 内嵌业务错误。
func UpstreamErrorf(status int, code, format string, args ...any) *Error {
	return newError(KindUpstream, status, code, format, args...)
}

// IsBadRequest 报告是否为参数错误。
func IsBadRequest(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Kind == KindBadRequest
}

// IsAuthError 报告是否为凭证错误。
func IsAuthError(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Kind == KindAuth
}

// IsUnavailable 报告是否为网络不可达。
func IsUnavailable(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Kind == KindUnavailable
}

// IsNotFound 报告是否为未找到。
func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Kind == KindNotFound
}

// HTTPStatus 把错误映射为对外 HTTP 状态码（按当前规范http_handler 的映射）。
func HTTPStatus(err error) int {
	var e *Error
	if !errors.As(err, &e) {
		return http.StatusBadGateway
	}
	switch e.Kind {
	case KindBadRequest:
		return http.StatusBadRequest
	case KindNotFound:
		return http.StatusNotFound
	case KindConflict:
		return http.StatusConflict
	case KindAuth:
		return http.StatusBadGateway
	case KindUpstream:
		if e.Status == http.StatusTooManyRequests {
			return http.StatusTooManyRequests
		}
		return http.StatusBadGateway
	case KindUnavailable:
		return http.StatusBadGateway
	case KindError:
		return http.StatusBadGateway
	}
	if e.Status == http.StatusTooManyRequests {
		return http.StatusTooManyRequests
	}
	return http.StatusBadGateway
}

// ErrorType 返回 OpenAI 风格的 error.type。
func ErrorType(err error) string {
	var e *Error
	if !errors.As(err, &e) {
		return "api_error"
	}
	switch e.Kind {
	case KindBadRequest:
		return "invalid_request_error"
	case KindNotFound:
		return "not_found_error"
	case KindConflict:
		return "conflict_error"
	case KindAuth:
		return "authentication_error"
	case KindUpstream:
		if e.Status == http.StatusTooManyRequests {
			return "rate_limit_error"
		}
		return "upstream_error"
	case KindError:
		return "api_error"
	case KindUnavailable:
		return "upstream_error"
	}
	return "api_error"
}

// truncate 截断到最多 n 个 rune。
func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// errorText 从上游错误响应体提取可读消息，按当前规范_error_text。
func errorText(raw []byte) string {
	var obj map[string]any
	if jsonUnmarshal(raw, &obj) == nil {
		for _, key := range []string{"error_msg", "message", "error_description", "error"} {
			if v, ok := obj[key].(string); ok && strings.TrimSpace(v) != "" {
				return truncate(v, 500)
			}
		}
		for _, key := range []string{"error_code", "code"} {
			if v, ok := obj[key]; ok && fmt.Sprint(v) != "" {
				return truncate(fmt.Sprintf("error_code=%v", v), 500)
			}
		}
	}
	return truncate(string(raw), 500)
}
