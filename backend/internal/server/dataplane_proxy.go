package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"muxpool2api/backend/internal/core"
	"muxpool2api/backend/internal/netx"
)

// 代理槽控制面路径；与 Python 现有实现 对齐。
const (
	proxySlotsPath        = "/proxy/slots"
	proxySlotsSavePath    = "/proxy/slots/save"
	proxySlotsTestPath    = "/proxy/slots/test"
	proxyDiscoverPath     = "/proxy/discover"
	proxySlotProbeTimeout = netx.DefaultProbeTimeout
)

// 探测与发现通过变量间接调用；测试可替换，避免访问外网。
var (
	proxyProbeIntel = netx.ProbeIntel
	proxyDiscover   = netx.Discover
)

type proxySlotsSaveRequest struct {
	Slots json.RawMessage `json:"slots"`
}

type proxySlotTestRequest struct {
	ID any `json:"id"`
}

// routeProxy 分派代理槽控制面路由；不匹配时返回 false 交回账号分支。
func (d *DataPlane) routeProxy(w http.ResponseWriter, r *http.Request, path string) bool {
	switch path {
	case proxySlotsPath:
		d.handleProxySlots(w, r)
		return true
	case proxySlotsSavePath:
		d.handleProxySlotsSave(w, r)
		return true
	case proxySlotsTestPath:
		d.handleProxySlotTest(w, r)
		return true
	case proxyDiscoverPath:
		d.handleProxyDiscover(w, r)
		return true
	}
	return false
}

// handleProxySlots 返回 GET /proxy/slots。
func (d *DataPlane) handleProxySlots(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) || !accountsRequireMethod(w, r, http.MethodGet) {
		return
	}
	d.writeProxySlots(w)
}

// handleProxySlotsSave 处理 POST /proxy/slots/save。
func (d *DataPlane) handleProxySlotsSave(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) || !accountsRequireMethod(w, r, http.MethodPost) {
		return
	}
	var request proxySlotsSaveRequest
	if !accountsDecodeJSON(w, r, &request) {
		return
	}
	raw := bytes.TrimSpace(request.Slots)
	if len(raw) == 0 || raw[0] != '[' {
		writeError(w, http.StatusBadRequest, "slots must be a list", "invalid_request_error")
		return
	}
	var slots []json.RawMessage
	if err := json.Unmarshal(raw, &slots); err != nil {
		writeError(w, http.StatusBadRequest, "slots must be a list", "invalid_request_error")
		return
	}
	parsed := make([]core.ProxySlot, 0, len(slots))
	for _, item := range slots {
		if slot, ok := core.CleanProxySlotRaw(item, ""); ok {
			parsed = append(parsed, slot)
		}
	}
	saved, err := core.SetProxySlots(d.proxySlotsDir(), parsed)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "save proxy slots failed", "server_error")
		return
	}
	if d.pool != nil {
		unbound := core.ApplyProxySlots(d.pool, saved)
		if unbound > 0 {
			d.logger.Warn(fmt.Sprintf("proxy slots: unbound %d account(s) from removed slots", unbound))
		}
	}
	d.logger.Info("proxy slots saved", "count", len(saved))
	d.writeProxySlots(w)
}

// handleProxySlotTest 处理 POST /proxy/slots/test。
func (d *DataPlane) handleProxySlotTest(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) || !accountsRequireMethod(w, r, http.MethodPost) {
		return
	}
	var request proxySlotTestRequest
	if !accountsDecodeJSON(w, r, &request) {
		return
	}
	slotID := proxySlotIDText(request.ID)
	slot := core.FindProxySlot(d.proxySlotsDir(), slotID)
	if slot == nil {
		// Python _handle_proxy_slots 这里用 _error 默认类型 server_error。
		writeError(w, http.StatusNotFound, "no such proxy slot", "server_error")
		return
	}
	probe := proxyProbeIntel(slot.URL, proxySlotProbeTimeout)
	reply := probe.ToMap()
	reply["id"] = slotID
	reply["slot"] = nil
	if probe.OK {
		fields := map[string]any{
			"ip":        probe.ExitIP,
			"probed_at": d.now().Unix(),
		}
		if probe.IntelOK {
			fields["country"] = probe.Country
			fields["country_code"] = probe.CountryCode
			fields["ip_type"] = probe.IPType
			fields["isp"] = probe.ISP
			fields["asn"] = probe.ASN
		}
		updated, err := core.UpdateProxySlot(d.proxySlotsDir(), slotID, fields)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "update proxy slot failed", "server_error")
			return
		}
		reply["slot"] = nil
		reply["name"] = ""
		if updated != nil {
			reply["slot"] = updated.ToMap()
			reply["name"] = updated.Name
		}
	}
	writeJSON(w, http.StatusOK, reply)
}

// handleProxyDiscover 处理 POST /proxy/discover。
func (d *DataPlane) handleProxyDiscover(w http.ResponseWriter, r *http.Request) {
	if !d.accountsAuthorized(w, r) || !accountsRequireMethod(w, r, http.MethodPost) {
		return
	}
	candidates := proxyDiscover("", nil)
	if candidates == nil {
		candidates = []netx.Candidate{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"candidates": candidates})
}

// writeProxySlots 输出完整的槽视图。
func (d *DataPlane) writeProxySlots(w http.ResponseWriter) {
	view := core.ProxySlotsView(core.ProxySlots(d.proxySlotsDir()), core.ProxySlotCounts(d.pool))
	writeJSON(w, http.StatusOK, map[string]any{"slots": view})
}

// proxySlotsDir 返回 accounts 目录。
func (d *DataPlane) proxySlotsDir() string {
	if d.pool != nil {
		return d.pool.Dir()
	}
	if d.cfg != nil {
		return d.cfg.AccountsDir
	}
	return ""
}

// proxySlotIDText 把 JSON 里的 id 转成 Python str(...).strip() 的文本。
func proxySlotIDText(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case json.Number:
		return strings.TrimSpace(typed.String())
	default:
		return strings.TrimSpace(fmt.Sprint(typed))
	}
}
