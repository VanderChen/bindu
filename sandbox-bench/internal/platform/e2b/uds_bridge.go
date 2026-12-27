package e2b

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"sandbox-bench/internal/platform"
)

type rpcRequest struct {
	JSONRPC string        `json:"jsonrpc"`
	ID      string        `json:"id"`
	Method  string        `json:"method"`
	Params  BridgeRequest `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      string          `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int          `json:"code"`
		Message string       `json:"message"`
		Data    *BridgeError `json:"data"`
	} `json:"error"`
}

type UDSBridge struct {
	SocketPath string
	Dialer     net.Dialer
}

func NewUDSBridge(socketPath string) *UDSBridge { return &UDSBridge{SocketPath: socketPath} }

func (b *UDSBridge) call(ctx context.Context, method string, req BridgeRequest, result any) error {
	if req.ProtocolVersion == "" {
		req.ProtocolVersion = BridgeProtocolVersion
	}
	if req.RequestID == "" {
		req.RequestID = fmt.Sprintf("%s-%d", method, time.Now().UnixNano())
	}
	if req.Deadline.IsZero() {
		if deadline, ok := ctx.Deadline(); ok {
			req.Deadline = deadline
		} else {
			req.Deadline = time.Now().Add(5 * time.Minute)
		}
	}
	dialer := b.Dialer
	connection, err := dialer.DialContext(ctx, "unix", b.SocketPath)
	if err != nil {
		return err
	}
	defer connection.Close()
	stop := context.AfterFunc(ctx, func() { _ = connection.Close() })
	defer stop()
	deadline := req.Deadline
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	req.Deadline = deadline
	if err := connection.SetDeadline(deadline); err != nil {
		return err
	}
	message := rpcRequest{JSONRPC: "2.0", ID: req.RequestID, Method: method, Params: req}
	if err := json.NewEncoder(connection).Encode(message); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	var response rpcResponse
	if err := json.NewDecoder(io.LimitReader(connection, 8<<20)).Decode(&response); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if response.ID != message.ID || response.JSONRPC != "2.0" {
		return errors.New("bridge protocol or request ID mismatch")
	}
	if response.Error != nil {
		if response.Error.Data != nil {
			return &BridgeError{Class: response.Error.Data.Class, Message: Sanitize(response.Error.Data.Message)}
		}
		return errors.New(Sanitize(response.Error.Message))
	}

	if len(response.Result) == 0 || response.Result[0] != '{' {
		return errors.New("bridge missing result object")
	}
	if result != nil {
		if method == "exec" {
			var status struct {
				ExitCode *int `json:"exit_code"`
			}
			if json.Unmarshal(response.Result, &status) != nil || status.ExitCode == nil {
				return errors.New("bridge exec missing exit code")
			}
		}
		if err := json.Unmarshal(response.Result, result); err != nil {
			return err
		}
	}
	return nil
}

func (b *UDSBridge) Health(ctx context.Context, domain string) (BridgeHealth, error) {
	var result BridgeHealth
	err := b.call(ctx, "health", BridgeRequest{PlacementDomainID: domain}, &result)
	if err == nil && result.ProtocolVersion != BridgeProtocolVersion {
		return result, fmt.Errorf("bridge protocol mismatch: %s", result.ProtocolVersion)
	}
	return result, err
}
func (b *UDSBridge) Version(ctx context.Context) (platform.PlatformVersion, error) {
	var wire struct {
		Version    string            `json:"version"`
		Release    string            `json:"release"`
		SDKVersion string            `json:"sdk_version"`
		Components map[string]string `json:"components"`
	}
	err := b.call(ctx, "version", BridgeRequest{PlacementDomainID: "platform_default"}, &wire)
	return platform.PlatformVersion{Version: wire.Version, Release: wire.Release, SDKVersion: wire.SDKVersion, Components: wire.Components}, err
}
func (b *UDSBridge) Create(ctx context.Context, req BridgeRequest) (BridgeResponse, error) {
	var result BridgeResponse
	err := b.call(ctx, "create", req, &result)
	return result, err
}
func (b *UDSBridge) Exec(ctx context.Context, req BridgeRequest) (BridgeResponse, error) {
	var result BridgeResponse
	err := b.call(ctx, "exec", req, &result)
	return result, err
}
func (b *UDSBridge) Info(ctx context.Context, req BridgeRequest) (BridgeResponse, error) {
	var result BridgeResponse
	err := b.call(ctx, "info", req, &result)
	return result, err
}
func (b *UDSBridge) Pause(ctx context.Context, req BridgeRequest) error {
	return b.call(ctx, "pause", req, nil)
}
func (b *UDSBridge) ConnectResume(ctx context.Context, req BridgeRequest) (BridgeResponse, error) {
	var result BridgeResponse
	err := b.call(ctx, "connect_resume", req, &result)
	return result, err
}
func (b *UDSBridge) Kill(ctx context.Context, req BridgeRequest) error {
	var resp BridgeResponse
	if err := b.call(ctx, "kill", req, &resp); err != nil {
		return err
	}
	if !resp.Deleted || resp.SandboxID != "" && resp.SandboxID != req.SandboxID {
		return errors.New("bridge did not confirm deletion")
	}
	return nil
}
