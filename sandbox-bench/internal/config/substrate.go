package config

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"
)

// SubstrateConfig pins one ActorTemplate and the Worker that must host it.
// Only the bridge reads the external kubeconfig and authenticates to the Router.
type SubstrateConfig struct {
	BridgeUDS    string `yaml:"bridge_uds" json:"bridge_uds"`
	Atespace     string `yaml:"atespace" json:"atespace"`
	WorkerPool   string `yaml:"worker_pool" json:"worker_pool"`
	WorkerPodUID string `yaml:"worker_pod_uid" json:"worker_pod_uid"`
	NodeID       string `yaml:"node_id" json:"node_id"`
	TemplateID   string `yaml:"template_id" json:"template_id"`
	TemplateUID  string `yaml:"template_uid" json:"template_uid"`
	CPUMilli     int    `yaml:"cpu_milli" json:"cpu_milli"`
	MemoryMiB    int    `yaml:"memory_mib" json:"memory_mib"`
	ContainerMiB int    `yaml:"container_mib,omitempty" json:"container_mib,omitempty"`
	AgentSHA256  string `yaml:"agent_sha256" json:"agent_sha256"`
	GuestImage   string `yaml:"guest_image" json:"guest_image"`
	WorkerImage  string `yaml:"worker_image" json:"worker_image"`
	VMMSHA256    string `yaml:"vmm_sha256" json:"vmm_sha256"`
}

var (
	substrateLabel   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	substrateUID     = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
	substrateDigest  = regexp.MustCompile(`^[a-f0-9]{64}$`)
	substrateImage   = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*(:[0-9]+)?(/[a-z0-9][a-z0-9._-]*)+@sha256:[0-9a-f]{64}$`)
	substrateRelease = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
)

func (c *Experiment) validateSubstrate(p ProviderConfig) error {
	b := p.Substrate
	if b == nil || !substrateRelease.MatchString(p.AggregateRelease) ||
		!filepath.IsAbs(b.BridgeUDS) || filepath.Clean(b.BridgeUDS) != b.BridgeUDS ||
		b.BridgeUDS == "/" || len(b.BridgeUDS) > 107 || strings.ContainsRune(b.BridgeUDS, 0) {
		return errors.New("substrate: pin aggregate_release and an absolute local bridge_uds")
	}
	if !substrateLabel.MatchString(b.Atespace) || !substrateLabel.MatchString(b.WorkerPool) ||
		!substrateLabel.MatchString(b.TemplateID) || !substrateUID.MatchString(b.TemplateUID) ||
		!substrateUID.MatchString(b.WorkerPodUID) || len(b.NodeID) > 253 {
		return errors.New("substrate: invalid atespace, worker pool, template, UID or node")
	}
	for _, part := range strings.Split(b.NodeID, ".") {
		if !substrateLabel.MatchString(part) {
			return errors.New("substrate: node_id must name one Kubernetes node")
		}
	}
	if !substrateDigest.MatchString(b.AgentSHA256) || !substrateDigest.MatchString(b.VMMSHA256) ||
		!substrateImage.MatchString(b.GuestImage) || !substrateImage.MatchString(b.WorkerImage) {
		return errors.New("substrate: pin guest_image and worker_image by digest and both executable SHA-256 values")
	}
	if b.MemoryMiB < 128 || b.MemoryMiB > 1<<30 || b.ContainerMiB < 0 || b.ContainerMiB > b.MemoryMiB ||
		b.CPUMilli <= 0 || b.CPUMilli%1000 != 0 || c.Guest.AgentVersion != "v1" ||
		c.Guest.MemoryMiB != b.MemoryMiB || len(c.Matrix.VCPUCounts) != 1 || c.Matrix.VCPUCounts[0] != b.CPUMilli/1000 {
		return errors.New("substrate: template shape must match one whole-vCPU shape and the v1 guest")
	}
	placement := p.NUMAPlacement
	if p.E2B != (E2BConfig{}) || p.GuestControl != (GuestControlConfig{}) || len(p.TemplateBindings) > 0 ||
		len(placement.Domains) > 0 || placement.Mode != "" || placement.DefaultDomain != "" ||
		placement.DeterministicRoute || placement.RouteVerified || placement.RequireRuntimeVerification ||
		len(c.Matrix.NUMAModes) != 1 || c.Matrix.NUMAModes[0] != "platform_default" || c.Storage.Mode != "platform_default" {
		return errors.New("substrate: use one microVM template with platform_default NUMA and storage and no E2B settings")
	}
	if !p.NodeObserver.Enabled || !p.NodeObserver.Trusted || !c.HostObservation.RequireVerifiedSandboxMapping ||
		p.NodeObserver.Endpoint != "" || p.NodeObserver.TokenFile != "" {
		return errors.New("substrate: trusted local Worker and KVM mapping required")
	}
	if c.Execution.Arrival != "closed_loop" || len(c.Matrix.PressureLevels) != 1 || c.Matrix.PressureLevels[0] != "L0" ||
		len(c.Matrix.NeighborProfiles) != 1 || c.Matrix.NeighborProfiles[0] != "idle" {
		return errors.New("substrate: only closed_loop with idle neighbors and L0 is supported")
	}
	return nil
}
