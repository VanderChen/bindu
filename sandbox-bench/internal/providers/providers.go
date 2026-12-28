// Package providers is the composition root for offline CLI discovery and live
// connections. Adding a provider never changes the controller or CLI commands.
package providers

import (
	"context"
	"fmt"
	"path/filepath"

	"sandbox-bench/internal/config"
	"sandbox-bench/internal/platform"
	"sandbox-bench/internal/platform/cubesandbox"
	"sandbox-bench/internal/platform/e2b"
	"sandbox-bench/internal/platform/fake"
	"sandbox-bench/internal/platform/kuasar"
	"sandbox-bench/internal/platform/substrate"
)

type Options struct {
	State   string
	Offline bool
}

// Registry is per invocation. In particular, route stores are never shared
// between two runs just because both use the same provider type.
func Registry(options Options) *platform.Registry {
	r := platform.NewRegistry()
	register := func(name string, f platform.Factory) {
		if err := r.Register(name, f); err != nil {
			panic(err)
		}
	}
	register("fake", func(config.ProviderConfig) (platform.SandboxPlatform, error) {
		return fake.New(fake.Config{Capabilities: fake.FullCapabilities(), Version: platform.PlatformVersion{Provider: "fake", Version: "m1"}}), nil
	})
	register("kuasar_sandbox", func(p config.ProviderConfig) (platform.SandboxPlatform, error) {
		if options.Offline {
			return kuasar.New(p, nil, nil)
		}
		state := options.State
		if state == "" {
			state = filepath.Join(".sandbox-bench", "routes")
		}
		routes, err := kuasar.NewDiskRouteStore(state)
		if err != nil {
			return nil, err
		}
		return kuasar.New(p, e2b.NewUDSBridge(p.E2B.BridgeUDS), routes)
	})
	register(cubesandbox.Name, func(p config.ProviderConfig) (platform.SandboxPlatform, error) {
		if options.Offline {
			return cubesandbox.New(p, nil), nil
		}
		if p.CubeSandbox == nil || p.E2B.BridgeUDS == "" {
			return nil, fmt.Errorf("missing cubesandbox settings or SDK bridge")
		}
		return cubesandbox.New(p, e2b.NewUDSBridge(p.E2B.BridgeUDS)), nil
	})
	register(substrate.Name, func(p config.ProviderConfig) (platform.SandboxPlatform, error) {
		if options.Offline {
			return substrate.New(p, nil), nil
		}
		if p.Substrate == nil || p.Substrate.BridgeUDS == "" {
			return nil, fmt.Errorf("missing substrate settings or bridge socket")
		}
		return substrate.New(p, e2b.NewUDSBridge(p.Substrate.BridgeUDS)), nil
	})
	return r
}

func Open(ctx context.Context, cfg *config.Experiment, state string) (platform.SandboxPlatform, error) {
	name := cfg.SandboxPlatform.DefaultProvider
	p := cfg.SandboxPlatform.Providers[name]
	adapter, err := Registry(Options{State: state}).Create(name, p)
	if err != nil {
		return nil, err
	}
	version, err := adapter.Version(ctx)
	if err != nil {
		return nil, err
	}
	if p.Type != "fake" && (p.AggregateRelease != "" || p.E2B.SDKVersion != "") {
		if err = cfg.ValidatePlatformRelease(config.PlatformRelease{AggregateRelease: version.Release, SDKVersion: version.SDKVersion}); err != nil {
			return nil, err
		}
	}
	return adapter, nil
}
