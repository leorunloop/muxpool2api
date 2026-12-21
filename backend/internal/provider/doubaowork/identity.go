package doubaowork

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

// cookieIdentity 描述一份 Cookie 对应的账号身份。
type cookieIdentity struct {
	UID        string
	Nickname   string
	WebID      string
	DeviceID   string
	LocalAppID string
}

// resolveCookieIdentity 用 Cookie 探测豆包身份：依次尝试桌面版/网页版 aid 的
// account/info，再抓 chat 页的 web_id。用于「粘贴 Cookie」入池时补全缺失字段，
// 避免用错 aid 或空 web_id 导致上游流式接口直接断开。
func (s *Service) resolveCookieIdentity(ctx context.Context, cookie string) cookieIdentity {
	var out cookieIdentity
	if strings.TrimSpace(cookie) == "" {
		return out
	}
	a := &account{Cookie: cookie, DeviceID: shortHash(cookie)}
	client, err := s.clientFor(a)
	if err != nil {
		return out
	}
	get := func(target string) ([]byte, bool) {
		rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		req, rerr := http.NewRequestWithContext(rctx, http.MethodGet, target, nil)
		if rerr != nil {
			return nil, false
		}
		for k, v := range s.accountHeaders(a) {
			req.Header.Set(k, v)
		}
		resp, derr := client.Do(req)
		if derr != nil {
			return nil, false
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return nil, false
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if rerr != nil {
			return nil, false
		}
		return body, true
	}

	for _, aid := range []string{"582478", "497858"} {
		body, ok := get(identityAccountInfoURL() + "?aid=" + aid + "&real_aid=" + aid + "&account_sdk_source=web&sdk_version=2.2.5")
		if !ok {
			continue
		}
		var obj struct {
			Data map[string]any `json:"data"`
		}
		if json.Unmarshal(body, &obj) != nil || obj.Data == nil {
			continue
		}
		cand := str(obj.Data["user_id_str"])
		if cand == "" {
			cand = str(obj.Data["user_id"])
		}
		if isDigits(cand) && cand != "" && cand != "0" {
			out.UID = cand
			out.Nickname = firstNonEmpty(str(obj.Data["name"]), str(obj.Data["screen_name"]))
			out.LocalAppID = aid
			break
		}
	}

	if body, ok := get(identityChatURL()); ok {
		if m := webIDRe.FindStringSubmatch(string(body)); len(m) == 2 {
			out.WebID = m[1]
			out.DeviceID = m[1]
		}
	}
	return out
}

func identityAccountInfoURL() string {
	if origin := strings.TrimRight(envOr("MUXPOOL2API_DOUBAOWORK_ORIGIN", ""), "/"); origin != "" {
		return origin + "/passport/account/info/v2/"
	}
	return accountInfoURL
}

func identityChatURL() string {
	if origin := strings.TrimRight(envOr("MUXPOOL2API_DOUBAOWORK_ORIGIN", ""), "/"); origin != "" {
		return origin + "/chat/"
	}
	return doubaoChat
}

// ImportCookie 用粘贴的 Cookie 建号：自动补全 uid / web_id / local_app_id。
func (s *Service) ImportCookie(ctx context.Context, name, cookie, deviceID, webID, localAppID, note string) (*account, error) {
	cookie = ParseCookieHeader(cookie)
	if cookie == "" {
		return nil, errBadRequestMsg("Cookie 不能为空")
	}
	ident := s.resolveCookieIdentity(ctx, cookie)
	if ident.UID == "" && webID == "" && localAppID == "" {
		return nil, errBadRequestMsg("Cookie 无效或已失效（未取到账号身份），请确认复制的是已登录 doubao.com 的完整 Cookie")
	}
	if deviceID == "" {
		deviceID = ident.DeviceID
	}
	if webID == "" {
		webID = ident.WebID
	}
	if localAppID == "" {
		localAppID = ident.LocalAppID
	}
	if strings.TrimSpace(name) == "" {
		if strings.TrimSpace(ident.Nickname) != "" {
			name = strings.TrimSpace(ident.Nickname)
		} else if len(ident.UID) >= 6 {
			name = qrDefaultNamePx + ident.UID[len(ident.UID)-6:]
		} else {
			name = qrDefaultNamePx + randomHex(3)
		}
	}
	return s.Upsert(name, cookie, deviceID, webID, localAppID, strings.TrimSpace(note))
}

// UpdateIdentity 持久化补全后的 web_id / local_app_id。
func (s *Service) UpdateIdentity(uid, webID, localAppID string) error {
	return s.mutate(uid, func(a *account) {
		if webID != "" {
			a.WebID = webID
			if a.DeviceID == "" {
				a.DeviceID = webID
			}
		}
		if localAppID != "" {
			a.LocalAppID = localAppID
		}
		a.UpdatedAt = nowFloat()
	})
}
