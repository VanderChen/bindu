package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"sandbox-bench/internal/config"
	"sandbox-bench/internal/platform"
	"sandbox-bench/internal/providers"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
func run(args []string, stdout, stderr io.Writer) int {
	return runWithInput(args, os.Stdin, stdout, stderr)
}
func runWithInput(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: sandbox-bench capabilities|validate|calibrate|run|analyze|report|clean")
		return 2
	}
	switch args[0] {
	case "capabilities":
		return capabilities(args[1:], stdout, stderr)
	case "validate":
		return validate(args[1:], stdout, stderr)
	case "calibrate":
		return calibrateCommand(args[1:], stdout, stderr)
	case "run":
		return runExperimentCommand(args[1:], stdout, stderr)
	case "analyze":
		return analyzeCommand(args[1:], stdout, stderr)
	case "report":
		return reportCommand(args[1:], stdout, stderr)
	case "clean":
		return cleanCommand(args[1:], stdout, stderr)
	case "agent":
		return agentCommand(args[1:], stdin, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		return 2
	}
}
func capabilities(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("capabilities", flag.ContinueOnError)
	flags.SetOutput(stderr)
	provider := flags.String("provider", "kuasar_sandbox", "registered provider type")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	ctx := context.Background()
	p, err := providers.Registry(providers.Options{Offline: true}).Create(*provider, config.ProviderConfig{Type: *provider, Enabled: true})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	caps, err := p.Capabilities(ctx)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	version, err := p.Version(ctx)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	output := struct {
		Provider     string                        `json:"provider"`
		Version      platform.PlatformVersion      `json:"version"`
		Capabilities platform.PlatformCapabilities `json:"capabilities"`
	}{p.Name(), version, caps}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(output); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
func validate(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("validate", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("experiment", "", "experiment YAML file")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *path == "" {
		fmt.Fprintln(stderr, "validate: --experiment is required")
		return 2
	}
	data, err := os.ReadFile(*path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	cfg, err := config.Parse(data)
	if err == nil {
		err = cfg.Validate()
	}
	if err == nil {
		name := cfg.SandboxPlatform.DefaultProvider
		_, err = providers.Registry(providers.Options{Offline: true}).Create(name, cfg.SandboxPlatform.Providers[name])
	}
	if err == nil {
		err = cfg.ValidateObserverAdmission()
	}
	if err == nil {
		err = cfg.ValidateCalibrationFiles(os.Stat)
	}
	if err != nil {
		fmt.Fprintf(stderr, "invalid: %v\n", err)
		return 1
	}
	hash, err := cfg.ResolvedHash()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "valid: provider=%s resolved_config_sha256=%s; no sandboxes created\n", cfg.ResolvedProviderType(), hash)
	return 0
}
