// Package server implements the Model Context Protocol (MCP) server for godoctor.
// It orchestrates tool registration, handles incoming client requests over stdio,
// and manages the lifecycle of the server. It connects the core logic (tools, graph)
// to the external world.
package server

import (
	"context"
	"fmt"
	"sync"

	"github.com/danicat/godoctor/internal/instructions"
	"github.com/danicat/godoctor/internal/mcpapp"
	readdocs "github.com/danicat/godoctor/internal/tools/read_docs"
	"github.com/danicat/godoctor/internal/tools/selene"
	smartbuild "github.com/danicat/godoctor/internal/tools/smart_build"
	smartedit "github.com/danicat/godoctor/internal/tools/smart_edit"
	smarttest "github.com/danicat/godoctor/internal/tools/smart_test"
	testquery "github.com/danicat/godoctor/internal/tools/test_query"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Option defines a functional option for configuring a Server.
type Option func(*Server)

// WithDataDir sets the persistent plugin data directory for UI preferences.
func WithDataDir(dir string) Option {
	return func(s *Server) {
		s.dataDir = dir
	}
}

// Server encapsulates the stdio MCP server and its lifecycle configuration.
type Server struct {
	mcpServer    *mcp.Server
	registerOnce sync.Once
	closeMCPApp  func()
	instructions string
	dataDir      string
}

// New creates a new Server instance.
func New(version string, opts ...Option) *Server {
	srv := &Server{
		instructions: instructions.Get(),
	}

	for _, opt := range opts {
		opt(srv)
	}

	srv.mcpServer = mcp.NewServer(&mcp.Implementation{
		Name:    "godoctor",
		Version: version,
	}, &mcp.ServerOptions{
		Instructions: srv.instructions,
	})

	return srv
}

// Run starts the MCP server using Stdio transport.
func (s *Server) Run(ctx context.Context) error {
	if err := s.RegisterHandlers(); err != nil {
		return fmt.Errorf("failed to register handlers: %w", err)
	}
	defer func() {
		if s.closeMCPApp != nil {
			s.closeMCPApp()
		}
	}()
	return s.mcpServer.Run(ctx, &mcp.StdioTransport{})
}

// RegisterHandlers wires all tools idempotently.
func (s *Server) RegisterHandlers() error {
	s.registerOnce.Do(func() {
		smartedit.Register(s.mcpServer)
		smartbuild.Register(s.mcpServer)
		smarttest.Register(s.mcpServer)
		readdocs.Register(s.mcpServer)
		testquery.Register(s.mcpServer)
		selene.Register(s.mcpServer)
		s.closeMCPApp = mcpapp.Register(s.mcpServer, s.dataDir)
	})
	return nil
}
