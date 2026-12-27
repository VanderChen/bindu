package config

import (
	"errors"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
)

var cubeDomain = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
var cubeID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
var cubeSHA = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (c *Experiment) validateCube(p ProviderConfig) error {
	b, e := p.CubeSandbox, p.E2B
	if b == nil || !cubeID.MatchString(b.TemplateID) || !cubeDomain.MatchString(b.ProxyDomain) || strings.TrimSpace(b.NodeID) == "" || !cubeSHA.MatchString(b.AgentSHA256) {
		return errors.New("cubesandbox: template_id, proxy_domain, node_id and lowercase agent_sha256 required")
	}
	if p.AggregateRelease == "" || e.SDKPackage != "e2b" || e.SDKVersion == "" || !filepath.IsAbs(e.APIKeyFile) || !filepath.IsAbs(e.BridgeUDS) || !filepath.IsAbs(b.CAFile) {
		return errors.New("cubesandbox: pin release, e2b version and absolute bridge_uds, api_key_file and ca_file paths")
	}
	u, err := url.Parse(e.APIEndpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1" || u.Hostname() == "localhost"))) {
		return errors.New("cubesandbox: api_endpoint must use HTTPS or loopback HTTP without credentials")
	}
	if c.Guest.AgentVersion != "v1" || b.MemoryMiB <= 0 || c.Guest.MemoryMiB != b.MemoryMiB || b.CPUMilli <= 0 || b.CPUMilli%1000 != 0 || len(c.Matrix.VCPUCounts) != 1 || c.Matrix.VCPUCounts[0] != b.CPUMilli/1000 {
		return errors.New("cubesandbox: template cpu_milli and memory_mib must match the single vCPU shape and guest v1")
	}
	if len(c.Matrix.NUMAModes) != 1 || c.Matrix.NUMAModes[0] != "platform_default" || c.Storage.Mode != "platform_default" || len(p.NUMAPlacement.Domains) > 0 || len(p.TemplateBindings) > 0 {
		return errors.New("cubesandbox: only platform_default NUMA and storage and one explicit template supported")
	}
	if !c.HostObservation.RequireVerifiedSandboxMapping || !p.NodeObserver.Enabled || !p.NodeObserver.Trusted {
		return errors.New("cubesandbox: trusted local Cubelet observer required")
	}
	if c.Execution.Arrival != "closed_loop" {
		return errors.New("cubesandbox: use closed_loop for verified placement and scoring")
	}
	if e.TimeoutSeconds <= c.Execution.TimeoutSeconds || e.TimeoutSeconds <= c.Execution.RoundTimeoutSeconds {
		return errors.New("cubesandbox: e2b.timeout_seconds (sandbox TTL) must exceed command and round budgets")
	}
	return nil
}
