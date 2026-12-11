package catalog

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

var portRangeToken = regexp.MustCompile(`^[1-9][0-9]{0,4}(-[1-9][0-9]{0,4})?$`)

// ValidatePortRanges 校验 v2 清单默认值及控制端请求，不依赖应用名称。
func ValidatePortRanges(value string) error {
	if value == "" {
		return nil
	}
	if len(value) > 1200 {
		return errors.New("端口范围配置过长")
	}
	ports := map[int]bool{}
	for _, token := range strings.Split(value, ",") {
		if !portRangeToken.MatchString(token) {
			return errors.New("端口范围格式无效")
		}
		first, last, ranged := strings.Cut(token, "-")
		start, _ := strconv.Atoi(first)
		end := start
		if ranged {
			end, _ = strconv.Atoi(last)
		}
		if start > end || end > 65535 || end-start+1+len(ports) > 100 {
			return errors.New("端口范围倒置、越界或数量超过 100")
		}
		for p := start; p <= end; p++ {
			if ports[p] {
				return errors.New("端口范围重复")
			}
			ports[p] = true
		}
	}
	return nil
}
