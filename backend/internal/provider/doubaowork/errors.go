package doubaowork

import "fmt"

// ErrorKind 是「豆包工作」通道错误的分类。
type ErrorKind string

const (
	KindBadRequest  ErrorKind = "bad_request"
	KindAuth        ErrorKind = "auth"
	KindNotFound    ErrorKind = "not_found"
	KindConflict    ErrorKind = "conflict"
	KindUpstream    ErrorKind = "upstream"
	KindUnavailable ErrorKind = "unavailable"
)

// Error 是「豆包工作」通道的统一错误类型。
type Error struct {
	Kind    ErrorKind
	Message string
	Status  int
	Code    string
}

func (e *Error) Error() string { return e.Message }

func newError(kind ErrorKind, message string, status int, code string) *Error {
	return &Error{Kind: kind, Message: message, Status: status, Code: code}
}

func errBadRequest(format string, a ...any) *Error {
	return newError(KindBadRequest, fmt.Sprintf(format, a...), 400, "")
}

func errBadRequestMsg(msg string) *Error { return newError(KindBadRequest, msg, 400, "") }

func errAuth(msg string, status int) *Error {
	if status == 0 {
		status = 401
	}
	return newError(KindAuth, msg, status, "")
}

func errNotFound(msg string) *Error { return newError(KindNotFound, msg, 404, "") }

func errConflict(msg string) *Error { return newError(KindConflict, msg, 409, "") }

func errUpstream(msg string, status int, code string) *Error {
	return newError(KindUpstream, msg, status, code)
}

func errUnavailable(format string, a ...any) *Error {
	return newError(KindUnavailable, fmt.Sprintf(format, a...), 0, "")
}
