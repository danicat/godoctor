// Copyright 2025 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package readdocs_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/danicat/godoctor/internal/godoc"
	readdocs "github.com/danicat/godoctor/internal/tools/read_docs"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	symbolPrintln = "Println"
	pkgFmt        = "fmt"
)

type docTestCase struct {
	name        string
	params      readdocs.Params
	wantErr     bool
	wantContent string
	validate    func(t *testing.T, output string)
}

func getDocTestCases() []docTestCase {
	return []docTestCase{
		{
			name:        "Standard Library Function (Markdown Check)",
			params:      readdocs.Params{ImportPath: pkgFmt, SymbolName: symbolPrintln},
			wantErr:     false,
			wantContent: "func Println",
		},
		{
			name:        "Fuzzy Match Symbol",
			params:      readdocs.Params{ImportPath: pkgFmt, SymbolName: "Pritln"}, // Typo
			wantErr:     true,
			wantContent: symbolPrintln, // Expect the correct suggestion to appear in the error
		},
		{
			name:        "Package-Level Documentation",
			params:      readdocs.Params{ImportPath: "os"},
			wantErr:     false,
			wantContent: "# os",
		},
		{
			name:        "Symbol Not Found",
			params:      readdocs.Params{ImportPath: pkgFmt, SymbolName: "NonExistentSymbol"},
			wantErr:     true,
			wantContent: `symbol "NonExistentSymbol" not found in package fmt`,
		},
		{
			name:        "Package Not Found",
			params:      readdocs.Params{ImportPath: "non/existent/package"},
			wantErr:     true,
			wantContent: "could not find documentation for non/existent/package",
		},
		{
			name:        "Empty Package Path",
			params:      readdocs.Params{ImportPath: ""},
			wantErr:     true,
			wantContent: "import_path cannot be empty",
		},
		{
			name:    "JSON Format Output",
			params:  readdocs.Params{ImportPath: pkgFmt, SymbolName: symbolPrintln, Format: "json"},
			wantErr: false,
			validate: func(t *testing.T, output string) {
				t.Helper()
				var d godoc.Doc
				if err := json.Unmarshal([]byte(output), &d); err != nil {
					t.Fatalf("json.Unmarshal failed: %v\nOutput:\n%s", err, output)
				}
				if d.Package != pkgFmt || d.SymbolName != symbolPrintln {
					t.Errorf("got package=%q symbol=%q, want package=%q symbol=%q", d.Package, d.SymbolName, pkgFmt, symbolPrintln)
				}
				if !strings.Contains(d.Definition, "func Println") {
					t.Errorf("Definition = %q, want 'func Println'", d.Definition)
				}
			},
		},
		{
			name:        "Invalid Format",
			params:      readdocs.Params{ImportPath: pkgFmt, Format: "yaml"},
			wantErr:     true,
			wantContent: "invalid format: must be 'markdown' or 'json'",
		},
	}
}

func TestToolHandler(t *testing.T) {
	t.Setenv("GOPROXY", "off")
	ctx := context.Background()

	for _, tc := range getDocTestCases() {
		t.Run(tc.name, func(t *testing.T) {
			result, _, err := readdocs.Handler(ctx, nil, tc.params)
			if err != nil {
				t.Fatalf("ToolHandler returned an unexpected error: %v", err)
			}
			verifyResult(t, result, tc)
		})
	}
}

func verifyResult(t *testing.T, result *mcp.CallToolResult, tc docTestCase) {
	t.Helper()
	if len(result.Content) == 0 {
		t.Fatal("Expected content, but got none.")
	}
	textContent, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatal("Expected TextContent, but got a different type.")
	}

	if tc.wantErr {
		if !result.IsError {
			t.Errorf("Expected an error, but got none.")
		}
	} else if result.IsError {
		t.Errorf("Did not expect an error, but got one: %v", result.Content)
	}

	if tc.wantContent != "" && !strings.Contains(textContent.Text, tc.wantContent) {
		t.Errorf("Expected content to contain %q, but got %q", tc.wantContent, textContent.Text)
	}
	if tc.validate != nil {
		tc.validate(t, textContent.Text)
	}
}
