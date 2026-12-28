package providers

import (
	"context"
	"sandbox-bench/internal/config"
	"testing"
)

func TestOfflineCatalog(t *testing.T) {
	r := Registry(Options{Offline: true})
	for _, name := range []string{"fake", "kuasar_sandbox", "cubesandbox", "substrate"} {
		p, err := r.Create("alias", config.ProviderConfig{Type: name, Enabled: true})
		if err != nil || p.Name() != name {
			t.Fatalf("%s: %v", name, err)
		}
		caps, err := p.Capabilities(context.Background())
		if err != nil || !caps.Execute || !caps.Probe {
			t.Fatalf("%s: %+v %v", name, caps, err)
		}
		if (name == "cubesandbox" || name == "substrate") && (caps.NUMALocal || caps.VerifiedNodeInventory || caps.PerSandboxCPU) {
			t.Fatal("unverified offline capabilities")
		}
	}
	if _, err := r.Create("missing", config.ProviderConfig{Enabled: true, Type: "cloud_hypervisor_direct"}); err == nil {
		t.Fatal("unregistered adapter admitted")
	}
}
