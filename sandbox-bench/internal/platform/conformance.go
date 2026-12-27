package platform

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Pass GuestChecks to exercise the real command, storage and process contract.
// It lives outside this package because the guest client itself imports the SPI.
type ConformanceOptions struct {
	Spec        SandboxSpec
	GuestChecks func(*testing.T, context.Context, SandboxPlatform, SandboxHandle)
}

func RunConformance(t *testing.T, factory func() SandboxPlatform, options ...ConformanceOptions) {
	t.Helper()
	var opt ConformanceOptions
	if len(options) > 0 {
		opt = options[0]
	}
	s := opt.Spec
	if s.Resources == (ResourceSpec{}) {
		s.Resources = ResourceSpec{VCPUCount: 2, MemoryMiB: 2048}
	}
	if s.Placement.Mode == "" {
		s.Placement.Mode = "platform_default"
	}
	if s.GuestAgentVersion == "" {
		s.GuestAgentVersion = "v1"
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	marker := fmt.Sprintf("%x", nonce)
	if s.RequestID == "" {
		s.RequestID = "conformance-" + marker
	}
	if s.IdempotencyKey == "" {
		s.IdempotencyKey = s.RequestID
	}
	full := opt.GuestChecks != nil
	t.Run("capabilities_and_validate", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		p := factory()
		caps, err := p.Capabilities(ctx)
		if err != nil || !caps.Create || !caps.Execute || !caps.Probe || !caps.Delete {
			t.Fatalf("capabilities: %+v %v", caps, err)
		}
		if full && (!caps.VerifiedNodeInventory || !caps.Pause || !caps.ConnectResume) {
			t.Fatal("full conformance needs placement and pause/resume")
		}
		if err := p.Validate(ctx, s); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("create_probe_execute_info_cleanup", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
		defer cancel()
		p := factory()
		started := time.Now()
		h, err := p.Create(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		original := h
		cleaned := false
		defer func() {
			if !cleaned {
				cleanup, stop := context.WithTimeout(context.Background(), 45*time.Second)
				defer stop()
				if err := p.ForceCleanup(cleanup, original); err != nil {
					t.Errorf("cleanup after failure: %v", err)
				}
			}
		}()
		probe := func(phase string, start time.Time) {
			t.Helper()
			result, err := p.Probe(ctx, h)
			duration := time.Since(start)
			if err != nil || !result.Ready || !result.TTICompleted {
				t.Fatalf("%s: %+v %v", phase, result, err)
			}
			t.Logf("%s_ms=%.3f sandbox_id=%s", phase, float64(duration)/float64(time.Millisecond), h.SandboxID)
			info, err := p.Info(ctx, h)
			if err != nil || info.SandboxID != original.SandboxID || info.MemoryMiB != s.Resources.MemoryMiB || info.VCPUCount != s.Resources.VCPUCount {
				t.Fatalf("info: %+v %v", info, err)
			}
			if full {
				inv, err := p.Inventory(ctx, h)
				if err != nil || !inv.Trusted || inv.NodeID == "" || inv.SandboxID != original.SandboxID {
					t.Fatalf("inventory: %+v %v", inv, err)
				}
				evidence, _ := json.Marshal(inv)
				t.Logf("inventory=%s", evidence)
			}
		}
		probe("tti", started)
		command := func(code int, argv ...string) ExecResult {
			t.Helper()
			result, err := p.Execute(ctx, h, ExecRequest{Command: argv, Timeout: 20 * time.Second})
			if err != nil || result.ExitCode != code {
				t.Fatalf("exec: got %d want %d err=%v stderr=%.200s", result.ExitCode, code, err, result.Stderr)
			}
			return result
		}
		command(0, "true")
		if full {
			echoed := command(23, "sh", "-c", `printf '%s' "$1"; printf 'err' >&2; exit 23`, "--", "a 'quote' $HOME;")
			if echoed.Stdout != "a 'quote' $HOME;" || echoed.Stderr != "err" || echoed.Truncated {
				t.Fatal("exit, stderr or quoting mismatch")
			}
			_, err = p.Execute(ctx, h, ExecRequest{Command: []string{"sleep", "3"}, Timeout: 500 * time.Millisecond})
			if ErrorClassOf(err) != ErrTimeout {
				t.Fatalf("command timeout: %v", err)
			}
			out := command(0, "sh", "-c", "head -c 300000 /dev/zero | tr '\\000' x")
			if !out.Truncated || len(out.Stdout) == 0 || len(out.Stdout) >= 300000 {
				t.Fatalf("truncation: %v length=%d", out.Truncated, len(out.Stdout))
			}
			t.Logf("nonzero_exit=23 timeout_verified=true output_truncated_bytes=%d", len(out.Stdout))
			opt.GuestChecks(t, ctx, p, h)
		}
		caps, err := p.Capabilities(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if caps.Pause {
			// The workload check left the neighbor daemon running, with its worker
			// stopped. Verify its PID and birth time as well as a random file.
			const process = `for p in /proc/[0-9]*/cmdline; do
    case "$(tr '\000' ' ' < "$p" 2>/dev/null)" in
    *"sandbox-bench-agent agent neighbors-daemon ") awk '{ print $1, $22 }' "${p%/cmdline}/stat"; exit;; esac
   done; exit 1`
			var state string
			if full {
				command(0, "sh", "-c", `printf '%s' "$1" >/tmp/bindu-marker`, "--", marker)
				state = command(0, "sh", "-c", process).Stdout
				if len(strings.Fields(state)) != 2 {
					t.Fatal("resident daemon not found")
				}
			}
			before := time.Now()
			if err := p.Pause(ctx, h); err != nil {
				t.Fatal(err)
			}
			t.Logf("pause_ms=%.3f", float64(time.Since(before))/float64(time.Millisecond))
			resumedAt := time.Now()
			resumed, err := p.ConnectResume(ctx, original.SandboxID)
			if err != nil || resumed.SandboxID != original.SandboxID {
				t.Fatalf("resume ID: %s %v", resumed.SandboxID, err)
			}
			h = resumed
			probe("resume_to_probe", resumedAt)
			if full {
				if command(0, "cat", "/tmp/bindu-marker").Stdout != marker || command(0, "sh", "-c", process).Stdout != state {
					t.Fatal("lost file or resident process")
				}
				t.Log("same_id=true file_preserved=true resident_process_preserved=true")
			}
		}
		for i := 0; i < 2; i++ {
			if err := p.Delete(ctx, h); err != nil {
				t.Fatal(err)
			}
			if err := p.ForceCleanup(ctx, h); err != nil {
				t.Fatal(err)
			}
		}
		cleaned = true
		t.Log("delete_twice=true force_cleanup_twice=true")
	})
}
