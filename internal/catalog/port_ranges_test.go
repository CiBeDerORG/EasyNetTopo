package catalog

import "testing"

func TestValidatePortRanges(t *testing.T) {
	for _, value := range []string{"", "1", "3000,18000-18049", "65436-65535"} {
		if err := ValidatePortRanges(value); err != nil {
			t.Fatalf("合法端口范围 %q: %v", value, err)
		}
	}
	for _, value := range []string{"0", "65536", "01", "10-", "2-1", "3000-3100", "3000-3002,3001", "3000,", "3000:3000", " 3000"} {
		if err := ValidatePortRanges(value); err == nil {
			t.Fatalf("接受非法范围 %q", value)
		}
	}
}
