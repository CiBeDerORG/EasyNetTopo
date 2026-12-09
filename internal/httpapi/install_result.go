package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/CiBeDerORG/EasyNetTopo/internal/hosts"
)

type appInstallResult struct {
	Auth struct {
		Provider   string `json:"provider"`
		State      string `json:"state"`
		SetupToken string `json:"setup_token,omitempty"`
	} `json:"auth"`
	AccessURL string `json:"access_url"`
	SetupURL  string `json:"setup_url,omitempty"`
}

var installResultProvider = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
var errInstallResult = errors.New("初始化信息响应不合法")

func installResultURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	return u, err == nil && u != nil && (u.Scheme == "http" || u.Scheme == "https") &&
		u.Hostname() != "" && u.User == nil && u.Opaque == "" && u.RawQuery == "" &&
		!u.ForceQuery && u.Fragment == "" && !strings.ContainsAny(raw, "\\\r\n\t")
}

// 不透传任意 Agent 字段；只允许已约定的状态、凭据和同源访问地址。
func decodeAppInstallResult(raw []byte) (appInstallResult, error) {
	var result appInstallResult
	if len(raw) == 0 || len(raw) > 16<<10 {
		return result, errInstallResult
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&result) != nil || d.Decode(new(any)) != io.EOF ||
		!installResultProvider.MatchString(result.Auth.Provider) || len(result.Auth.Provider) > 64 {
		return appInstallResult{}, errInstallResult
	}
	access, ok := installResultURL(result.AccessURL)
	if !ok {
		return appInstallResult{}, errInstallResult
	}
	switch result.Auth.State {
	case "pending_setup":
		setup, ok := installResultURL(result.SetupURL)
		if !ok || setup.Scheme != access.Scheme || setup.Host != access.Host ||
			result.Auth.SetupToken == "" || strings.ContainsAny(result.Auth.SetupToken, "\x00\r\n") {
			return appInstallResult{}, errInstallResult
		}
	case "initialized":
		if result.Auth.SetupToken != "" || result.SetupURL != "" {
			return appInstallResult{}, errInstallResult
		}
	default:
		return appInstallResult{}, errInstallResult
	}
	return result, nil
}

// 沿用主机路由的管理员登录和同源请求校验。凭据不经过任务服务或数据库。
func writeAppInstallResult(w http.ResponseWriter, r *http.Request, hostID string, ref marketRef, service *hosts.Service) {
	w.Header().Set("Cache-Control", "no-store")
	raw, err := service.AppAction(r.Context(), hostID, "install_result", ref)
	if err != nil {
		// 不透传 Agent 自由文本，避免失败响应将凭据带入前端日志或 Toast。
		var failure *hosts.AppError
		status := http.StatusBadGateway
		message := "无法获取初始化信息，请检查主机连接和 Agent 版本"
		if errors.As(err, &failure) {
			switch failure.Status {
			case http.StatusNotFound:
				status, message = failure.Status, "当前应用或 Agent 尚不支持初始化信息查询"
			case http.StatusConflict:
				status, message = failure.Status, "主机正在执行应用操作，请稍后刷新"
			case http.StatusForbidden:
				status, message = failure.Status, "没有当前应用初始化信息的访问权限"
			case http.StatusUnprocessableEntity:
				status, message = failure.Status, "初始化信息未就绪，请核对应用运行状态后刷新"
			}
		}
		http.Error(w, message, status)
		return
	}
	result, err := decodeAppInstallResult(raw)
	if err != nil {
		http.Error(w, "Agent 返回的初始化信息无效", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
