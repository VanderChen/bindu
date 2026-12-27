package e2b

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestExecWireValidation(t *testing.T) {
	for _, tc := range []struct {
		reply string
		ok    bool
	}{
		{`{"jsonrpc":"2.0","id":"job","result":{"exit_code":0}}`, true},
		{`{"jsonrpc":"2.0","id":"job","result":{}}`, false},
		{`{"jsonrpc":"2.0","id":"job","result":{"exit_code":null}}`, false},
		{`{"jsonrpc":"2.0","id":"other","result":{"exit_code":0}}`, false},
		{`{"id":"job","result":{"exit_code":0}}`, false},
	} {
		path := filepath.Join(t.TempDir(), "bridge.sock")
		server, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			conn, err := server.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			var req rpcRequest
			if json.NewDecoder(conn).Decode(&req) == nil {
				_, _ = conn.Write([]byte(tc.reply))
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err = NewUDSBridge(path).Exec(ctx, BridgeRequest{RequestID: "job"})
		cancel()
		server.Close()
		if (err == nil) != tc.ok {
			t.Fatalf("%s: %v", tc.reply, err)
		}
	}
}
