package selene

import (
	"fmt"
	"os"
	"path/filepath"
)

const (
	// DefaultMinFreeDiskBytes is the minimum free disk space required before running Selene (2 GiB).
	DefaultMinFreeDiskBytes uint64 = 2 * 1024 * 1024 * 1024
	bytesPerMiB             uint64 = 1024 * 1024
)

// MinFreeDiskBytes controls the pre-flight free-disk threshold; overridden in tests.
var MinFreeDiskBytes = DefaultMinFreeDiskBytes

// FreeDiskBytesFunc returns available disk space in bytes for a given directory; overridden in tests.
var FreeDiskBytesFunc = availableDiskBytes

func checkFreeDiskSpace(paths ...string) error {
	seen := make(map[string]bool, len(paths))
	for _, raw := range paths {
		if raw == "" {
			continue
		}
		clean := filepath.Clean(raw)
		if seen[clean] {
			continue
		}
		seen[clean] = true

		avail, err := FreeDiskBytesFunc(clean)
		if err != nil {
			return fmt.Errorf(
				"pre-flight disk check failed at %q: %w. Ensure the target directory exists and is accessible before retrying",
				clean, err,
			)
		}
		if avail < MinFreeDiskBytes {
			return fmt.Errorf(
				"insufficient free disk space to run selene safely: %d MiB available at %s (minimum required: %d MiB). "+
					"Recovery: free disk space (for example, run `go clean -cache` when no other Go builds are running "+
					"or remove stale files in TMPDIR) and retry with fewer workers or a narrower packages target",
				avail/bytesPerMiB, clean, MinFreeDiskBytes/bytesPerMiB,
			)
		}
	}
	return nil
}

// cleanupTempDir removes the temporary directory, relaxing read-only permissions
// on regular entries if a first RemoveAll attempt fails.
func cleanupTempDir(dir string) {
	if dir == "" {
		return
	}
	if os.RemoveAll(dir) == nil {
		return
	}
	makeTreeWritable(dir)
	_ = os.RemoveAll(dir)
}

func makeTreeWritable(dir string) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()

	var walk func(rel string)
	walk = func(rel string) {
		dirPath := dir
		if rel != "" {
			dirPath = filepath.Join(dir, rel)
		}
		entries, readErr := os.ReadDir(dirPath)
		if readErr != nil {
			return
		}
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			childRel := entry.Name()
			if rel != "" {
				childRel = filepath.Join(rel, entry.Name())
			}
			if entry.IsDir() {
				// #nosec G302 -- Directory requires owner execute bit (0700) to traverse and remove read-only temp subtrees
				_ = root.Chmod(childRel, 0o700)
				walk(childRel)
			} else {
				_ = root.Chmod(childRel, 0o600)
			}
		}
	}
	walk("")
}
