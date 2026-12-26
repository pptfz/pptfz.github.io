package main

import (
	"os"
	"strings"
	"testing"
)

// 验证：GitHub 域名生成 [加速地址, 官方直连] 两个候选，顺序为加速优先
func TestGHProxyCandidatesGitHub(t *testing.T) {
	t.Setenv("GH_PROXY_PREFIX", "")
	os.Unsetenv("GH_PROXY_PREFIX")
	cases := []string{
		"https://github.com/containerd/containerd/releases/download/v2.4.1/containerd-2.4.1-linux-arm64.tar.gz",
		"https://raw.githubusercontent.com/containerd/containerd/v2.4.1/containerd.service",
		"https://api.github.com/repos/projectcalico/calico/releases/latest",
		"https://objects.githubusercontent.com/foo/bar",
	}
	for _, raw := range cases {
		got := ghProxyCandidates(raw)
		if len(got) != 2 {
			t.Fatalf("%s：候选数 %d，期望 2（%v）", raw, len(got), got)
		}
		if got[0] != defaultGHProxyPrefix+raw {
			t.Errorf("%s：首选应为加速地址，实际 %s", raw, got[0])
		}
		if got[1] != raw {
			t.Errorf("%s：兜底应为原始地址，实际 %s", raw, got[1])
		}
	}
}

// 验证：非 GitHub 域名不代理，只保留原地址（dl.k8s.io / pkgs.k8s.io / docs.tigera.io）
func TestGHProxyCandidatesNonGitHub(t *testing.T) {
	os.Unsetenv("GH_PROXY_PREFIX")
	for _, raw := range []string{
		"https://dl.k8s.io/release/stable.txt",
		"https://pkgs.k8s.io/core:/stable:/v1.38/deb/Release.key",
		"https://docs.tigera.io/calico/3.30/getting-started/kubernetes/requirements",
	} {
		got := ghProxyCandidates(raw)
		if len(got) != 1 || got[0] != raw {
			t.Errorf("%s 不应被代理，实际候选 %v", raw, got)
		}
	}
}

// 验证：GH_PROXY_PREFIX 可覆盖前缀；空值 / off 表示禁用加速（只走直连）
func TestGHProxyPrefixOverride(t *testing.T) {
	t.Setenv("GH_PROXY_PREFIX", "https://example.com/mirror")
	raw := "https://github.com/opencontainers/runc/releases/download/v1.5.2/runc.arm64"
	got := ghProxyCandidates(raw)
	if len(got) != 2 || got[0] != "https://example.com/mirror/"+raw {
		t.Errorf("自定义前缀未生效：%v", got)
	}

	for _, v := range []string{"", "off", "OFF"} {
		t.Setenv("GH_PROXY_PREFIX", v)
		got := ghProxyCandidates(raw)
		if len(got) != 1 || got[0] != raw {
			t.Errorf("GH_PROXY_PREFIX=%q 应禁用加速，实际 %v", v, got)
		}
	}

	// 缺尾斜杠时自动补齐
	t.Setenv("GH_PROXY_PREFIX", "https://example.com/mirror")
	if p, ok := ghProxyPrefix(); !ok || !strings.HasSuffix(p, "/") {
		t.Errorf("前缀应自动补尾斜杠，实际 %q（enabled=%v）", p, ok)
	}
}

// 验证：已带加速前缀的地址不会被重复拼接
func TestGHProxyCandidatesNoDoublePrefix(t *testing.T) {
	os.Unsetenv("GH_PROXY_PREFIX")
	raw := "https://github.com/a/b/releases/download/v1/x.tar.gz"
	proxied := defaultGHProxyPrefix + raw
	got := ghProxyCandidates(proxied)
	if len(got) != 1 || got[0] != proxied {
		t.Errorf("已加速地址不应二次拼接，实际 %v", got)
	}
}

// 验证：非法 URL 不 panic，原样返回
func TestGHProxyCandidatesInvalidURL(t *testing.T) {
	os.Unsetenv("GH_PROXY_PREFIX")
	for _, raw := range []string{"", "::::", "not a url"} {
		got := ghProxyCandidates(raw)
		if len(got) != 1 || got[0] != raw {
			t.Errorf("非法 URL %q 应原样返回，实际 %v", raw, got)
		}
	}
}

func TestIsGitHubHost(t *testing.T) {
	yes := []string{"github.com", "GitHub.com", "api.github.com", "raw.githubusercontent.com",
		"objects.githubusercontent.com", "codeload.github.com", "foo.githubusercontent.com"}
	no := []string{"dl.k8s.io", "pkgs.k8s.io", "docs.tigera.io", "m.daocloud.io", "example.com"}
	for _, h := range yes {
		if !isGitHubHost(h) {
			t.Errorf("%s 应识别为 GitHub 域名", h)
		}
	}
	for _, h := range no {
		if isGitHubHost(h) {
			t.Errorf("%s 不应识别为 GitHub 域名", h)
		}
	}
}
