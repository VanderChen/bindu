package kuasar

import "sandbox-bench/internal/platform/e2b"

// Keep the original adapter API while sharing the wire format and transport.
const BridgeProtocolVersion = e2b.BridgeProtocolVersion

type BridgeRequest = e2b.BridgeRequest
type BridgeResponse = e2b.BridgeResponse
type BridgeHealth = e2b.BridgeHealth
type Bridge = e2b.Bridge
type BridgeError = e2b.BridgeError
type CreateIntent = e2b.CreateIntent
type UDSBridge = e2b.UDSBridge

func NewUDSBridge(path string) *UDSBridge { return e2b.NewUDSBridge(path) }
