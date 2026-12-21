package codearts

import (
	"errors"
)

// errorKind 返回错误分类（非 *Error 视为通用错误）。
func errorKind(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return KindError
}
