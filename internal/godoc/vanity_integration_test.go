//go:build integration

package godoc

import (
	"context"
	"testing"
)

func TestGetDocumentation_VanityAndModules(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	ctx := context.Background()

	tests := []struct {
		name            string
		pkgPath         string
		wantImportPath  string
		wantResolved    string
		wantPackage     string
		wantSubPackages bool
	}{
		{
			name:            "Vanity Import Redirect (adk-go)",
			pkgPath:         "github.com/google/adk-go",
			wantImportPath:  "google.golang.org/adk",
			wantResolved:    "github.com/google/adk-go",
			wantPackage:     "module_root",
			wantSubPackages: true,
		},
		{
			name:           "Standard External Package (uuid)",
			pkgPath:        "github.com/google/uuid",
			wantImportPath: "github.com/google/uuid",
			wantPackage:    "uuid",
		},
		{
			name:            "Module Root with Subpackages (genkit)",
			pkgPath:         "github.com/firebase/genkit/go",
			wantImportPath:  "github.com/firebase/genkit/go",
			wantPackage:     "module_root",
			wantSubPackages: true,
		},
		{
			name:           "Parent Fallback (Non-existent Subpackage)",
			pkgPath:        "github.com/google/uuid/foo/bar",
			wantImportPath: "github.com/google/uuid",
			wantResolved:   "github.com/google/uuid/foo/bar",
			wantPackage:    "uuid",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, err := LoadWithFallback(ctx, tt.pkgPath, "")
			if err != nil {
				t.Fatalf("LoadWithFallback(%q) failed: %v", tt.pkgPath, err)
			}
			if d.ImportPath != tt.wantImportPath {
				t.Errorf("ImportPath = %q, want %q", d.ImportPath, tt.wantImportPath)
			}
			if d.ResolvedPath != tt.wantResolved {
				t.Errorf("ResolvedPath = %q, want %q", d.ResolvedPath, tt.wantResolved)
			}
			if d.Package != tt.wantPackage {
				t.Errorf("Package = %q, want %q", d.Package, tt.wantPackage)
			}
			if tt.wantSubPackages && len(d.SubPackages) == 0 {
				t.Errorf("expected non-empty SubPackages for %q", tt.pkgPath)
			}
		})
	}
}
