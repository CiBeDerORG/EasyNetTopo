package httpapi

import (
	"strings"
	"testing"
)

func TestDecodeAppInstallResult(t *testing.T) {
	pending := `{"auth":{"provider":"dsh-webui-auth","state":"pending_setup","setup_token":"fixture-only"},"access_url":"http://192.0.2.10:3080/","setup_url":"http://192.0.2.10:3080/dsh-webui-auth/login"}`
	got, err := decodeAppInstallResult([]byte(pending))
	if err != nil || got.Auth.SetupToken != "fixture-only" {
		t.Fatal("有效初始化结果未通过")
	}
	initialized := `{"auth":{"provider":"dsh-webui-auth","state":"initialized"},"access_url":"http://192.0.2.10:3080/"}`
	if got, err := decodeAppInstallResult([]byte(initialized)); err != nil || got.Auth.SetupToken != "" {
		t.Fatal("已初始化状态错误")
	}
	for _, raw := range []string{
		"", pending + "{}", strings.Repeat("x", (16<<10)+1),
		strings.Replace(pending, "pending_setup", "initialized", 1),
		strings.Replace(pending, "fixture-only", "", 1),
		strings.Replace(pending, "http://192.0.2.10:3080/dsh-webui-auth/login", "https://other.example/login", 1),
		strings.Replace(pending, "http://192.0.2.10:3080/dsh-webui-auth/login", "javascript:alert(1)", 1),
		strings.Replace(pending, "http://192.0.2.10:3080/", "http://user:pass@192.0.2.10:3080/", 1),
		strings.Replace(pending, `"provider":`, `"extra":"fixture-only","provider":`, 1),
	} {
		if result, err := decodeAppInstallResult([]byte(raw)); err == nil || result.Auth.SetupToken != "" || strings.Contains(err.Error(), "fixture-only") {
			t.Fatal("异常结果未安全拒绝")
		}
	}
}
