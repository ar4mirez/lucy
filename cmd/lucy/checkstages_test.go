package main

import (
	"slices"
	"testing"
)

func TestContainerCheckEnvKeepsOnlyImageProxySettings(t *testing.T) {
	for _, tc := range []struct {
		name  string
		proxy string
		want  []string
	}{
		{"berth proxy", "HTTPS_PROXY=http://127.0.0.1:3128", []string{
			"PATH=/usr/bin", "HTTPS_PROXY=http://127.0.0.1:3128", "NODE_USE_ENV_PROXY=1",
		}},
		{"another proxy", "HTTPS_PROXY=https://outside.example.org", []string{"PATH=/usr/bin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := []string{"PATH=/usr/bin", tc.proxy, "https_proxy=http://127.0.0.1:9999",
				"NODE_USE_ENV_PROXY=1", "NO_PROXY=*", "GITHUB_TOKEN=fixture"}
			if got := containerCheckEnv(env); !slices.Equal(got, tc.want) {
				t.Errorf("stage environment = %v, want %v", got, tc.want)
			}
		})
	}
}
