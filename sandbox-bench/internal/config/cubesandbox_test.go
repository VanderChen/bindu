package config

import (
	"strings"
	"testing"
)

func TestCubeSandboxConfiguration(t *testing.T) {
	yaml := strings.ReplaceAll(validYAML, "kuasar_sandbox", "cubesandbox")
	yaml = strings.Replace(yaml, "vcpu_counts: [1, 2]", "vcpu_counts: [2]", 1)
	yaml = strings.Replace(yaml, "memory_mib: 4096", "memory_mib: 2048", 1)
	yaml = strings.Replace(yaml, "      e2b:", `      node_observer: {enabled: true, trusted: true}
      cubesandbox:
        template_id: tpl-bindu
        cpu_milli: 2000
        memory_mib: 2048
        node_id: cpu
        proxy_domain: cube.app
        ca_file: /cert
        agent_sha256: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
      e2b:
        timeout_seconds: 14400
        bridge_uds: /run/cube.sock`, 1)
	yaml += "host_observation: {require_verified_sandbox_mapping: true}\n"
	check := func(in string) error {
		c, err := Parse([]byte(in))
		if err != nil {
			return err
		}
		return c.Validate()
	}
	if err := check(yaml); err != nil {
		t.Fatal(err)
	}
	for _, change := range [][2]string{
		{"api_key_file: /run/secrets/kuasar", "api_key: forbidden"},
		{"https://kuasar.invalid", "https://u:p@cube.app"},
		{"https://kuasar.invalid", "http://remote.invalid"},
		{"cpu_milli: 2000", "cpu_milli: 1500"},
		{"memory_mib: 2048", "memory_mib: 2000"},
		{"proxy_domain: cube.app", "proxy_domain: https://cube.app"},
		{"trusted: true", "trusted: false"},
		{"node_id: cpu", "node_id: ''"},
		{"timeout_seconds: 14400", "timeout_seconds: 300"},
		{"ca_file: /cert", "ca_file: /cert\n        typo: invalid"},
	} {
		if check(strings.Replace(yaml, change[0], change[1], 1)) == nil {
			t.Fatalf("accepted %v", change)
		}
	}
}
