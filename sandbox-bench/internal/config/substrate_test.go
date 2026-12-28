package config

import (
	"os"
	"strings"
	"testing"
)

func TestSubstrateConfig(t *testing.T) {
	b, err := os.ReadFile("../../examples/substrate.yaml")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	validate := func(doc string) error {
		c, err := Parse([]byte(doc))
		if err != nil {
			return err
		}
		if err = c.Validate(); err != nil {
			return err
		}
		if err = c.ValidateObserverAdmission(); err != nil {
			return err
		}
		return c.ValidatePlatformRelease(PlatformRelease{AggregateRelease: "v1.1.0"})
	}
	for _, doc := range []string{s, strings.Replace(s, "  arrival: closed_loop\n", "", 1), strings.Replace(s, "container_mib: 0", "container_mib: 1536", 1)} {
		if err := validate(doc); err != nil {
			t.Fatal(err)
		}
	}
	for _, pair := range [][2]string{
		{"type: substrate", "type: fake"}, {"aggregate_release: v1.1.0", "aggregate_release: latest"},
		{"bridge_uds: /run", "bridge_uds: run"}, {"node_id: node-01", "node_id: node/1"},
		{"template_uid: 222", "template_uid: x22"}, {"worker_pod_uid: 111", "worker_pod_uid: 1"},
		{"worker_pool: microvm", "worker_pool: ../pool"}, {"atespace: bench", "atespace: '*'"},
		{"memory_mib: 2048", "memory_mib: 1024"}, {"cpu_milli: 2000", "cpu_milli: 1500"},
		{"container_mib: 0", "container_mib: 2049"}, {"vcpu_counts: [2]", "vcpu_counts: [1, 2]"},
		{"trusted: true", "trusted: false"}, {"require_verified_sandbox_mapping: true", "require_verified_sandbox_mapping: false"},
		{"agent_sha256: aaa", "agent_sha256: aa"}, {"guest@sha256:bb", "guest:bb"},
		{"registry.example.org/worker", "user:pass@registry.example.org/worker"},
		{"arrival: closed_loop", "arrival: open_loop"}, {"[idle]", "[cpu]"}, {"[platform_default]", "[local]"},
		{"      substrate:", "      e2b: {sdk_version: unused}\n      substrate:"},
		{"        template_id: mix", "        template_id: mix\n        token: unknown"},
	} {
		if !strings.Contains(s, pair[0]) || validate(strings.Replace(s, pair[0], pair[1], 1)) == nil {
			t.Errorf("invalid change accepted or untested: %q", pair)
		}
	}
}
