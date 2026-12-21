package main

import "testing"

func TestValidateComponentVersions(t *testing.T) {
	cases := []struct {
		name    string
		minor   int
		contd   string
		wantErr bool
	}{
		{"v1.38+containerd2.4.1 正常", 38, "2.4.1", false},
		{"v1.37+containerd2.4.1 正常", 37, "2.4.1", false},
		{"v1.37+containerd2.3.0 也可（矩阵并列）", 37, "2.3.0", false},
		{"v1.36+containerd2.2.0 正常", 36, "2.2.0", false},
		{"v1.36+containerd2.1.5 报错（低于2.2.0）", 36, "2.1.5", true},
		{"v1.36+containerd1.7.28 报错（v1.y被移除）", 36, "1.7.28", true},
		{"v1.35+containerd2.1.5 正常", 35, "2.1.5", false},
		{"v1.34+containerd2.0.6 正常", 34, "2.0.6", false},
		{"v1.34+containerd2.0.5 报错", 34, "2.0.5", true},
		{"v1.33+containerd2.0.4 正常", 33, "2.0.4", false},
		{"v1.32+containerd2.0.1 正常", 32, "2.0.1", false},
		{"v1.32+containerd2.0.0 报错", 32, "2.0.0", true},
		{"v1.31+containerd1.7.24 正常（区间无矩阵线）", 31, "1.7.24", false},
		{"v1.25+containerd1.6.15 正常", 25, "1.6.15", false},
		{"v1.25+containerd1.6.14 报错（CRI v1下限）", 25, "1.6.14", true},
		{"v1.24+containerd2.4.1 报错（CRI v1alpha2被移除）", 24, "2.4.1", true},
		{"v1.24+containerd1.6.15 报错（K8s越界）", 24, "1.6.15", true},
	}
	for _, c := range cases {
		v := &Version{Major: 1, Minor: c.minor, Patch: 0, Raw: "v1." + itoa(c.minor) + ".0"}
		_, err := validateComponentVersions(v, c.contd)
		if (err != nil) != c.wantErr {
			t.Errorf("%s：minor=%d containerd=%s 期望错误=%v，实际错误=%v", c.name, c.minor, c.contd, c.wantErr, err)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func TestVersionAtLeast(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"2.4.1", "2.4.0", true},
		{"2.4", "2.4.0", true},
		{"2.0.1", "2.0.1", true},
		{"1.7.24", "1.6.15", true},
		{"1.6.14", "1.6.15", false},
		{"2.1.5", "2.2.0", false},
		{"v2.4.1", "2.4.0", true},
	}
	for _, c := range cases {
		if got := versionAtLeast(c.a, c.b); got != c.want {
			t.Errorf("versionAtLeast(%s,%s)=%v，期望 %v", c.a, c.b, got, c.want)
		}
	}
}
