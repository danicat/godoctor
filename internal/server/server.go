// Package server implements the Model Context Protocol (MCP) server for godoctor.
// It orchestrates tool registration, handles incoming client requests over stdio,
// and manages the lifecycle of the server.
package server

import (
	"context"
	"fmt"
	"sync"

	"github.com/danicat/godoctor/internal/godoc"
	"github.com/danicat/godoctor/internal/selene"
	"github.com/danicat/godoctor/internal/smartbuild"
	"github.com/danicat/godoctor/internal/smartedit"
	"github.com/danicat/godoctor/internal/smarttest"
	"github.com/danicat/godoctor/internal/testquery"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Server encapsulates the stdio MCP server and its lifecycle configuration.
type Server struct {
	mcpServer    *mcp.Server
	registerOnce sync.Once
	instructions string
}

// New creates a new Server instance.
func New(version string) *Server {
	srv := &Server{
		instructions: Instructions(),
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
	return s.mcpServer.Run(ctx, &mcp.StdioTransport{})
}

// RegisterHandlers wires all tools idempotently.
func (s *Server) RegisterHandlers() error {
	s.registerOnce.Do(func() {
		smartedit.Register(s.mcpServer)
		smartbuild.Register(s.mcpServer)
		smarttest.Register(s.mcpServer)
		godoc.Register(s.mcpServer)
		testquery.Register(s.mcpServer)
		selene.Register(s.mcpServer)
	})
	return nil
}
