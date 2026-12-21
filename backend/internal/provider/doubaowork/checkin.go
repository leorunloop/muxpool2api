package doubaowork

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// 豆包工作「每日签到」走活动中心（campaign）接口，共三步：
//  1. POST /alice/user/launch           建立一次桌面端会话（否则后续接口返回 710010702）
//  2. POST /alice/ug/campaign/v3/detail  读取任务清单，找到 daily_signin 的签到任务
//  3. POST /alice/ug/campaign/item/reward/claim 领奖，然后回读 detail 确认 checked_in_today
//
// 早期版本使用的 /alice/ug/campaign/landing/checkin 对非官方客户端固定返回
// 710010702「系统错误」，已废弃。campaign 接口要求 aid=1044603 以及 fp=verify_<device_id>
// 这一套客户端指纹参数，与 /chat/completion 的 aid=582478 不同。
const (
	campaignAID                = "1044603"
	campaignItemCode           = "daily_signin"
	upstreamLaunchPath         = "/alice/user/launch"
	upstreamCampaignDetailPath = "/alice/ug/campaign/v3/detail/"
	upstreamCampaignClaimPath  = "/alice/ug/campaign/item/reward/claim/"
	checkinPollAttempts        = 4
)

// checkinPollInterval 是领奖后回读 detail 的间隔；测试可覆盖。
var checkinPollInterval = 6 * time.Second

// campaignBaseURL 是活动中心接口的基址；测试可通过它指向 httptest 服务器。
var campaignBaseURL = upstreamRewardHost

// campaignQuery 组装活动中心接口的 query 参数。
func campaignQuery(a *account) url.Values {
	q := url.Values{}
	set := func(k, v string) {
		if v != "" {
			q.Set(k, v)
		}
	}
	set("aid", campaignAID)
	set("real_aid", campaignAID)
	set("device_platform", "web")
	set("version_code", "20800")
	set("samantha_web", "1")
	set("web_platform", "desktop")
	set("doubao_device_platform", "desktop")
	set("client_platform", "pc_client")
	set("pkg_type", "release_version")
	set("runtime", "web")
	set("runtime_version", "3.42.2")
	set("pc_version", "2.33.5")
	set("doubao_pc_version", "2.33.5")
	set("use-olympus-account", "1")
	set("language", "zh")
	set("region", "CN")
	set("sys_region", "CN")
	if dev := deviceOf(a); dev != "" {
		set("device_id", dev)
		set("fp", "verify_"+dev)
	}
	set("web_id", a.WebID)
	return q
}

// campaignPost 以桌面端活动的参数形态向豆包活动中心发一次 POST。
func (s *Service) campaignPost(ctx context.Context, a *account, path, body string, timeout time.Duration) (int, []byte, error) {
	target := campaignBaseURL + path + "?" + campaignQuery(a).Encode()
	cctx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, target, strings.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	for k, v := range s.accountHeaders(a) {
		req.Header.Set(k, v)
	}
	req.Header.Set("Origin", "https://www.doubao.com")
	req.Header.Set("Referer", "https://www.doubao.com/chat/")
	req.Header.Set("Agw-Js-Conv", "str")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	client, err := s.clientFor(a)
	if err != nil {
		return 0, nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, raw, nil
}

// dailyCheckinTask 是 campaign/v3/detail 中签到任务的可读形态。
type dailyCheckinTask struct {
	Found          bool
	CampaignCode   string
	CampaignGroup  string
	TaskStatus     int
	CheckedInToday bool
	ContinuousDays int
	TotalDays      int
	RewardAmount   int
	RewardType     string
}

type campaignDetailPayload struct {
	Code int `json:"code"`
	Data struct {
		Tasks []struct {
			CampaignCode      string `json:"campaign_code"`
			CampaignGroupCode string `json:"campaign_group_code"`
			TaskKind          string `json:"task_kind"`
			TaskStatus        int    `json:"task_status"`
			DailyCheckin      *struct {
				CheckedInToday bool `json:"checked_in_today"`
				ContinuousDays int  `json:"continuous_days"`
				TotalDays      int  `json:"total_days"`
				Reward         struct {
					RewardAmount int    `json:"reward_amount"`
					RewardType   string `json:"reward_type"`
				} `json:"reward"`
			} `json:"daily_checkin"`
		} `json:"tasks"`
	} `json:"data"`
}

// parseDailyCheckinTask 从 detail 响应中挑出签到任务。
func parseDailyCheckinTask(raw []byte) dailyCheckinTask {
	var p campaignDetailPayload
	if json.Unmarshal(raw, &p) != nil {
		return dailyCheckinTask{}
	}
	for _, t := range p.Data.Tasks {
		if t.DailyCheckin == nil && t.TaskKind != campaignItemCode && t.CampaignCode != campaignItemCode {
			continue
		}
		out := dailyCheckinTask{
			Found:         true,
			CampaignCode:  t.CampaignCode,
			CampaignGroup: t.CampaignGroupCode,
			TaskStatus:    t.TaskStatus,
		}
		if t.DailyCheckin != nil {
			out.CheckedInToday = t.DailyCheckin.CheckedInToday
			out.ContinuousDays = t.DailyCheckin.ContinuousDays
			out.TotalDays = t.DailyCheckin.TotalDays
			out.RewardAmount = t.DailyCheckin.Reward.RewardAmount
			out.RewardType = t.DailyCheckin.Reward.RewardType
		}
		return out
	}
	return dailyCheckinTask{}
}

type campaignClaimPayload struct {
	Code    int    `json:"code"`
	Msg     string `json:"msg"`
	Message string `json:"message"`
	Data    *struct {
		CheckedIn bool `json:"checked_in"`
		BizError  *struct {
			Code        int    `json:"code"`
			Message     string `json:"message"`
			ToastStatus string `json:"toast_status"`
		} `json:"biz_error"`
		TaskStatus int `json:"task_status"`
	} `json:"data"`
}

// doCampaignCheckin 执行一次完整的签到流程，返回面板可直接展示的结果。
//
// 失败时不再改写上游文案：res["code"] 带上游错误码，res["message"] 带上游原始
// msg/message（调用方 toast 直接展示它），最多在后面补一句渠道提示。
func (s *Service) doCampaignCheckin(ctx context.Context, a *account, timeout time.Duration) map[string]any {
	res := map[string]any{"uid": a.UID, "name": a.Name, "ts": nowUnix()}
	fail := func(status, msg string) map[string]any {
		res["status"], res["message"], res["ok"] = status, msg, false
		return res
	}
	failCode := func(status string, code int, msg string) map[string]any {
		if code != 0 {
			res["code"] = code
		}
		return fail(status, msg)
	}
	if a.LocalAppID == "497858" {
		return fail("no_campaign", "网页版 Cookie（aid=497858）不支持接口自动签到，请在豆包电脑版手动签到")
	}

	// 1) 建立桌面端会话；失败时后续接口必然 710010702。
	if st, raw, err := s.campaignPost(ctx, a, upstreamLaunchPath, "{}", timeout); err != nil {
		return fail("error", "会话建立失败："+err.Error())
	} else if st != http.StatusOK {
		return failCode("error", st, "会话建立失败：HTTP "+itoa(st)+" "+truncateRunes(compactJSON(raw), 100))
	}

	// 2) 读取任务清单。
	detailBody, _ := json.Marshal(map[string]any{"campaign_group_code": defaultCheckinScene})
	readTask := func() (dailyCheckinTask, int, string) {
		st, raw, err := s.campaignPost(ctx, a, upstreamCampaignDetailPath, string(detailBody), timeout)
		if err != nil {
			return dailyCheckinTask{}, 0, "读取签到任务失败：" + err.Error()
		}
		if st != http.StatusOK {
			return dailyCheckinTask{}, st, "读取签到任务失败：HTTP " + itoa(st) + " " + truncateRunes(compactJSON(raw), 100)
		}
		var p campaignDetailPayload
		if json.Unmarshal(raw, &p) == nil && p.Code != 0 {
			return dailyCheckinTask{}, p.Code, "读取签到任务失败：" + truncateRunes(compactJSON(raw), 100)
		}
		return parseDailyCheckinTask(raw), 0, ""
	}

	task, code, msg := readTask()
	if msg != "" {
		return failCode("error", code, msg)
	}
	if !task.Found {
		return fail("no_campaign", "上游未返回每日签到任务（可能今天没有可用活动）")
	}
	if task.CheckedInToday {
		res["status"], res["ok"] = "already", true
		res["message"] = "今日已签到（连续 " + itoa(task.ContinuousDays) + " 天）"
		res["reward"], res["days"] = formatReward(task.RewardAmount), task.ContinuousDays
		return res
	}

	// 3) 领奖。上游对「未完成的签到任务」固定回 code 0 + biz_error（不会结算），
	//    所以只提交一次，把上游原因原样透出。
	claimBody, _ := json.Marshal(map[string]any{
		"task_id":             "",
		"campaign_group_code": task.CampaignGroup,
		"campaign_item_code":  task.CampaignCode,
	})
	pendingMsg := ""
	pendingCode := 0
	if _, raw, err := s.campaignPost(ctx, a, upstreamCampaignClaimPath, string(claimBody), timeout); err != nil {
		pendingMsg = err.Error()
	} else {
		var cp campaignClaimPayload
		_ = json.Unmarshal(raw, &cp)
		switch {
		case cp.Data != nil && cp.Data.CheckedIn:
			res["status"], res["ok"] = "ok", true
			res["message"] = "签到成功"
			res["reward"], res["days"] = formatReward(task.RewardAmount), task.ContinuousDays
			return res
		case cp.Code == 0 && cp.Data != nil && cp.Data.BizError == nil:
			pendingMsg = "上游已受理，等待结算"
		case cp.Code == 0 && cp.Data != nil && cp.Data.BizError != nil:
			pendingCode = cp.Data.BizError.Code
			pendingMsg = strings.TrimSpace(cp.Data.BizError.Message)
			if pendingMsg == "" {
				pendingMsg = "上游已受理，等待结算"
			}
		case cp.Code == 710010702:
			em := strings.TrimSpace(cp.Message + " " + cp.Msg)
			if em == "" {
				em = "系统错误"
			}
			return failCode("blocked", cp.Code, em+"（该接口仅豆包电脑版客户端可用，请在客户端内签到）")
		default:
			em := strings.TrimSpace(cp.Message + " " + cp.Msg)
			if em == "" {
				em = truncateRunes(compactJSON(raw), 120)
			}
			return failCode("error", cp.Code, truncateRunes(em, 160))
		}
	}

	// 4) 回读一次 detail 确认是否落账；不再轮询重复提交（上游对未完成任务不会结算）。
	if t2, _, m2 := readTask(); m2 == "" && t2.CheckedInToday {
		res["status"], res["ok"] = "ok", true
		res["message"] = "签到成功"
		res["reward"], res["days"] = formatReward(t2.RewardAmount), t2.ContinuousDays
		return res
	}
	hint := "接口无法完成签到，请在豆包电脑版客户端内签到"
	if task.RewardAmount > 0 {
		hint = "预计 +" + itoa(task.RewardAmount) + " 额度，但接口无法完成签到，请在豆包电脑版客户端内签到"
	}
	return failCode("pending", pendingCode, pendingMsg+"（"+hint+"）")
}

// compactJSON 把上游响应压成一行，便于写进面板消息。
func compactJSON(raw []byte) string {
	return strings.Join(strings.Fields(string(raw)), " ")
}
