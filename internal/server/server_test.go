package server_test

import (
	"context"
	"sync"
	"testing"

	"github.com/danicat/godoctor/internal/server"
)

func TestServer_RegisterHandlers_Idempotent(t *testing.T) {
	s := server.New("1.0.0-test")
	if s == nil {
		t.Fatal("New returned nil server")
	}

	// Sequential idempotency check
	for i := 0; i < 3; i++ {
		if err := s.RegisterHandlers(); err != nil {
			t.Fatalf("RegisterHandlers() iteration %d unexpected error = %v", i, err)
		}
	}

	// Concurrent idempotency check
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.RegisterHandlers(); err != nil {
				t.Errorf("concurrent RegisterHandlers() error = %v", err)
			}
		}()
	}
	wg.Wait()
}

func TestServer_WithDataDir(t *testing.T) {
	s := server.New("2.0.0", server.WithDataDir(t.TempDir()))
	if s == nil {
		t.Fatal("New with WithDataDir returned nil server")
	}
	if err := s.RegisterHandlers(); err != nil {
		t.Fatalf("RegisterHandlers() unexpected error = %v", err)
	}
}

func TestServer_Run_CanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	s := server.New("test", server.WithDataDir(t.TempDir()))
	// Run with an already-canceled context must exit promptly without blocking.
	_ = s.Run(ctx)
}
