package godoc

import (
	"context"
	"errors"
	"testing"
)

// ResetCacheForTest clears the package-level documentation cache to isolate tests.
func ResetCacheForTest() {
	globalCache.mu.Lock()
	defer globalCache.mu.Unlock()
	globalCache.docs = make(map[string]cacheEntry[*Doc])
	globalCache.dirs = make(map[string]cacheEntry[string])
	globalCache.subpkgs = make(map[string]cacheEntry[[]string])
}

// BlockGoGetForTest configures offline Go environment variables, resets globalCache
// before and after the test, and intercepts live `go get` / temp-module shell-outs
// so unit tests run deterministically offline without external network access.
func BlockGoGetForTest(t *testing.T) {
	t.Helper()
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	ResetCacheForTest()

	origRunner := runGoCommand
	runGoCommand = func(ctx context.Context, dir string, args ...string) ([]byte, error) {
		if len(args) > 0 && (args[0] == "get" || (args[0] == "mod" && len(args) > 1 && args[1] == "init")) {
			return []byte("offline test: go get disabled"), errors.New("offline test: go get disabled")
		}
		return defaultGoCmdRunner(ctx, dir, args...)
	}
	t.Cleanup(func() {
		runGoCommand = origRunner
		ResetCacheForTest()
	})
}
