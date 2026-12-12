package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/CiBeDerORG/EasyNetTopo/internal/catalog"
	"github.com/CiBeDerORG/EasyNetTopo/internal/hosts"
)

type marketRef struct {
	Source string `json:"source_id"`
	App    string `json:"app_id"`
}

// EasyNetTopo 是控制端自身；保留后台自动关联所需的 adopt，
// 但禁止从应用市场 API 绕过前端执行安装、卸载或强制更新。
func marketActionAllowed(appID, action string) bool {
	return appID != "easynettopo" || action == "update" || action == "adopt" || action == "status"
}

// catalogConfigFieldVisible resolves only declarative visibility conditions.
// Missing selector input falls back to its declared default, matching the form.
func catalogConfigFieldVisible(field map[string]any, fields map[string]map[string]any, config map[string]string) bool {
	raw, exists := field["visible_when"]
	if !exists {
		return true
	}
	condition, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	dependencyKey, keyOK := condition["field"].(string)
	expected, valueOK := condition["equals"].(string)
	dependency, found := fields[dependencyKey]
	if !keyOK || !valueOK || !found {
		return false
	}
	actual, supplied := config[dependencyKey]
	if !supplied {
		actual, _ = dependency["default"].(string)
	}
	return actual == expected
}

// catalogConfigFieldInputAllowed mirrors the manifest-driven form visibility rules at the API boundary.
// The browser is not trusted to decide which conditional fields may be submitted.
func catalogConfigFieldInputAllowed(key string, field map[string]any, fields map[string]map[string]any, config map[string]string) bool {
	if field["custom_input"] == false || field["editable"] == false || !catalogConfigFieldVisible(field, fields, config) {
		return false
	}
	if field["type"] == "port_ranges" && catalog.ValidatePortRanges(config[key]) != nil {
		return false
	}
	if rawOptions, ok := field["options"].([]any); ok {
		value, supplied := config[key]
		if !supplied {
			return false
		}
		matched := false
		for _, rawOption := range rawOptions {
			option, ok := rawOption.(map[string]any)
			if ok && option["value"] == value {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// catalogRequiredConfigFieldMissing checks required inputs that are visible and editable.
// Conditional fields hidden for the selected role are intentionally omitted from the Agent contract.
func catalogRequiredConfigFieldMissing(fields map[string]map[string]any, config map[string]string) string {
	for key, field := range fields {
		if field["required"] != true || field["custom_input"] == false || field["editable"] == false {
			continue
		}
		if !catalogConfigFieldVisible(field, fields, config) {
			continue
		}
		if value, supplied := config[key]; !supplied || value == "" {
			return key
		}
	}
	return ""
}

func appAction(w http.ResponseWriter, r *http.Request, hostID, name string, service *hosts.Service, source *catalog.Service) {
	if r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "需要 JSON", 415)
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	dec.DisallowUnknownFields()
	decode := func(v any) bool { return dec.Decode(v) == nil && dec.Decode(&struct{}{}) == io.EOF }
	ctx := r.Context()
	var body any
	switch name {
	case "install_result":
		w.Header().Set("Cache-Control", "no-store")
		var req marketRef
		if !decode(&req) {
			http.Error(w, "无效的应用标识", http.StatusBadRequest)
			return
		}
		writeAppInstallResult(w, r, hostID, req, service)
		return
	case "port_config":
		var req marketRef
		if !decode(&req) {
			http.Error(w, "无效的应用标识", 400)
			return
		}
		if !marketActionAllowed(req.App, name) {
			http.Error(w, "控制端自身不支持端口编辑", 403)
			return
		}
		body = req
	case "configure_ports":
		var req struct {
			marketRef
			Revision string            `json:"revision"`
			Config   map[string]string `json:"config"`
		}
		if !decode(&req) || len(req.Revision) != 64 || len(req.Config) == 0 || len(req.Config) > 120 {
			http.Error(w, "无效的端口配置参数", 400)
			return
		}
		if !marketActionAllowed(req.App, name) {
			http.Error(w, "控制端自身不支持端口编辑", 403)
			return
		}
		for _, value := range req.Config {
			if catalog.ValidatePortRanges(value) != nil {
				http.Error(w, "端口范围无效", 422)
				return
			}
		}
		// 不读取最新源或下发新包；Agent 使用已安装摘要及配置修订号验证写入。
		body = req
	case "status":
		var req struct {
			Apps           []marketRef `json:"apps"`
			IncludeManaged bool        `json:"include_managed"`
		}
		if !decode(&req) || len(req.Apps) > 256 {
			http.Error(w, "无效的批量查询", 400)
			return
		}
		body = req
	case "uninstall":
		var req marketRef
		if !decode(&req) {
			http.Error(w, "无效的应用标识", 400)
			return
		}
		if !marketActionAllowed(req.App, name) {
			http.Error(w, "EasyNetTopo 仅支持更新", http.StatusForbidden)
			return
		}
		body = req
	case "install", "update", "adopt", "force_update":
		var req struct {
			marketRef
			Revision string            `json:"revision"`
			Config   map[string]string `json:"config"`
		}
		if !decode(&req) || name != "install" && len(req.Config) != 0 {
			http.Error(w, "无效的安装或更新参数", 400)
			return
		}
		if !marketActionAllowed(req.App, name) {
			http.Error(w, "EasyNetTopo 仅支持更新", http.StatusForbidden)
			return
		}
		if name == "install" {
			app, err := source.App(ctx, req.Source, req.App)
			if err != nil {
				http.Error(w, "应用已下架或来源快照不可用，请刷新应用商店", http.StatusUnprocessableEntity)
				return
			}
			if app.NativeInstall != "" {
				if app.Revision != req.Revision {
					http.Error(w, "来源版本已变化，请刷新应用商店并重新操作", http.StatusConflict)
					return
				}
				if len(req.Config) != 0 {
					http.Error(w, "此原生安装器不接受自定义参数", http.StatusUnprocessableEntity)
					return
				}
				if err := service.RequireNativeInstaller(ctx, hostID, app.AppID); err != nil {
					http.Error(w, err.Error(), http.StatusUnprocessableEntity)
					return
				}
				body = map[string]string{"source_id": req.Source, "app_id": app.AppID, "native_installer": app.AppID}
				break
			}
		}
		pkg, err := source.BuildCandidateBundle(ctx, req.Source, req.App)
		if err != nil {
			http.Error(w, "安装包未通过清单校验", 422)
			return
		}
		if pkg.Revision != req.Revision {
			http.Error(w, "来源版本已变化，请刷新应用商店并重新操作", 409)
			return
		}
		if err = service.RequireManifestVersion(ctx, hostID, pkg.SchemaVersion); err != nil {
			http.Error(w, "目标 Agent 尚不支持此应用配置版本，或身份校验失败，请更新 Agent 后重试", 422)
			return
		}
		if name == "install" {
			fieldsByKey := make(map[string]map[string]any, len(pkg.Config))
			for _, field := range pkg.Config {
				key, _ := field["key"].(string)
				fieldsByKey[key] = field
			}
			for key := range req.Config {
				field, exists := fieldsByKey[key]
				if !exists || !catalogConfigFieldInputAllowed(key, field, fieldsByKey, req.Config) {
					http.Error(w, "请求包含未声明、隐藏、只读或选项值无效的配置字段", 422)
					return
				}
			}
			if missing := catalogRequiredConfigFieldMissing(fieldsByKey, req.Config); missing != "" {
				http.Error(w, "请求缺少可见必填配置字段: "+missing, 422)
				return
			}
		}
		if _, err = service.CacheBundle(ctx, hostID, pkg.SHA256, pkg.ZIP); err != nil {
			http.Error(w, "安装包未送达，请检查主机配对和 Agent 版本", 502)
			return
		}
		body = map[string]any{"source_id": req.Source, "app_id": req.App, "bundle_sha256": pkg.SHA256}
		if name == "install" {
			body.(map[string]any)["config"] = req.Config
		}
		if name == "force_update" {
			// A dedicated route, not a generic update bypass: UI and Agent
			// both require an explicit recovery confirmation.
			body.(map[string]any)["confirm_external"] = true
		}
	default:
		http.NotFound(w, r)
		return
	}
	raw, err := service.AppAction(ctx, hostID, name, body)
	if err != nil {
		var failure *hosts.AppError
		if errors.As(err, &failure) {
			http.Error(w, failure.Message, failure.Status)
		} else {
			http.Error(w, "无法联系已配对主机，请检查连接与 Agent 版本", 502)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(raw)
}
