//go:build !windows

package core

import (
	"errors"
	"fmt"
	"runtime"
)

// HuntSupported 在 Windows 以外的平台为 false：目前只有 Windows 实现了从
// 桌面客户端进程内存里只读找回密钥。
func HuntSupported() bool { return false }

// HuntHint 是回收不可用时给用户看的一句话。
func HuntHint() string {
	return fmt.Sprintf("当前系统（%s）不支持从进程内存回收密钥，可手动导入密钥，或改用浏览器登录", runtime.GOOS)
}

// HuntKey 在非 Windows 平台返回明确错误，提示走手动导入或浏览器登录。
func HuntKey(string) (string, error) {
	return "", errors.New("从进程内存回收密钥只支持 Windows（当前系统：" + runtime.GOOS + "）——其他平台请手动导入密钥，或改用浏览器登录")
}
