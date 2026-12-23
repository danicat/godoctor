package server

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestServer_RegistersExpectedTools(t *testing.T) {
	ctx := context.Background()
	s := New("1.0.0-test")
	if s == nil {
		t.Fatal("New returned nil server")
	}

	// RegisterHandlers must be idempotent across repeated invocations.
	if err := s.RegisterHandlers(); err != nil {
		t.Fatalf("first RegisterHandlers() error = %v", err)
	}
	if err := s.RegisterHandlers(); err != nil {
		t.Fatalf("second RegisterHandlers() error = %v", err)
	}

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := s.mcpServer.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server Connect() error = %v", err)
	}
	defer func() { _ = serverSession.Close() }()

	client := mcp.NewClient(&mcp.Implementation{
		Name:    "test-client",
		Version: "1.0.0",
	}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client Connect() error = %v", err)
	}
	defer func() { _ = clientSession.Close() }()

	initRes := clientSession.InitializeResult()
	if initRes == nil || initRes.ServerInfo == nil {
		t.Fatal("InitializeResult() missing ServerInfo")
	}
	if initRes.ServerInfo.Name != "godoctor" {
		t.Errorf("ServerInfo.Name = %q, want %q", initRes.ServerInfo.Name, "godoctor")
	}
	if initRes.ServerInfo.Version != "1.0.0-test" {
		t.Errorf("ServerInfo.Version = %q, want %q", initRes.ServerInfo.Version, "1.0.0-test")
	}
	if initRes.Instructions != s.instructions {
		t.Errorf("InitializeResult.Instructions mismatch")
	}

	res, err := clientSession.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools() error = %v", err)
	}

	want := map[string]bool{
		"read_docs":   false,
		"selene":      false,
		"smart_build": false,
		"smart_edit":  false,
		"smart_test":  false,
		"test_query":  false,
	}
	if len(res.Tools) != len(want) {
		t.Fatalf("ListTools() returned %d tools, want %d", len(res.Tools), len(want))
	}
	for _, tool := range res.Tools {
		if _, ok := want[tool.Name]; !ok {
			t.Errorf("unexpected registered tool %q", tool.Name)
			continue
		}
		if want[tool.Name] {
			t.Errorf("duplicate registered tool %q", tool.Name)
		}
		want[tool.Name] = true
	}
	for name, seen := range want {
		if !seen {
			t.Errorf("expected tool %q to be registered", name)
		}
	}
}
