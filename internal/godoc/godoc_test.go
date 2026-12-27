// Copyright 2025 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package godoc

import (
	"context"
	"errors"
	"go/ast"
	godocpkg "go/doc"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func clearCacheForTest() {
	ResetCacheForTest()
}

func TestDoc_RenderJSON_Nil(t *testing.T) {
	var d *Doc
	got, err := d.RenderJSON()
	if err != nil {
		t.Fatalf("RenderJSON() on nil returned error: %v", err)
	}
	if got != "{}" {
		t.Errorf("RenderJSON() on nil = %q, want %q", got, "{}")
	}
}

func TestDoc_RenderMarkdown_Package(t *testing.T) {
	d := &Doc{
		Package:     "samplepkg",
		ImportPath:  "example.com/samplepkg",
		Definition:  "package samplepkg // import \"example.com/samplepkg\"",
		Description: "Sample package documentation.",
		Examples: []Example{
			{Name: "ExampleSample", Code: "samplepkg.Do()", Output: "done"},
			{Name: "", Code: "samplepkg.Simple()"},
		},
		Consts:      []string{"const Answer = 42"},
		Vars:        []string{"var Status = \"ok\""},
		Funcs:       []string{"func Do() error"},
		Types:       []string{"type Config struct{}"},
		SubPackages: []string{"example.com/samplepkg/sub1", "example.com/samplepkg/sub2"},
		References:  []string{"cmd/app/main.go:10"},
		PkgGoDevURL: "https://pkg.go.dev/example.com/samplepkg",
	}

	got := d.RenderMarkdown()
	wants := []string{
		"# example.com/samplepkg",
		`package samplepkg // import "example.com/samplepkg"`,
		"Sample package documentation.",
		"### Examples",
		"#### ExampleSample",
		"samplepkg.Do()",
		"done",
		"#### Package Example",
		"samplepkg.Simple()",
		"### Constants",
		"const Answer = 42",
		"### Variables",
		`var Status = "ok"`,
		"### Functions",
		"func Do() error",
		"### Types",
		"type Config struct{}",
		"### Usages",
		"cmd/app/main.go:10",
		"### Sub-packages",
		"example.com/samplepkg/sub1",
		"example.com/samplepkg/sub2",
		"https://pkg.go.dev/example.com/samplepkg",
	}

	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("RenderMarkdown() missing content %q.\nGot:\n%s", want, got)
		}
	}

	if gotDirect := Render(d); gotDirect != got {
		t.Errorf("Render(d) does not match d.RenderMarkdown()")
	}
}

func TestDoc_RenderMarkdown_ResolvedPath(t *testing.T) {
	tests := []struct {
		name      string
		doc       *Doc
		wants     []string
		unwanteds []string
	}{
		{
			name: "parent module fallback",
			doc: &Doc{
				ImportPath:   "example.com/parent",
				ResolvedPath: "example.com/parent/sub/missing",
				PkgGoDevURL:  "https://pkg.go.dev/example.com/parent",
			},
			wants:     []string{"example.com/parent/sub/missing", "example.com/parent", "parent module"},
			unwanteds: []string{"Redirected"},
		},
		{
			name: "vanity redirect",
			doc: &Doc{
				ImportPath:   "google.golang.org/adk",
				ResolvedPath: "github.com/google/adk-go",
				PkgGoDevURL:  "https://pkg.go.dev/google.golang.org/adk",
			},
			wants:     []string{"google.golang.org/adk", "github.com/google/adk-go", "Redirected"},
			unwanteds: []string{"parent module"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Render(tt.doc)
			for _, want := range tt.wants {
				if !strings.Contains(got, want) {
					t.Errorf("Render() missing %q.\nGot:\n%s", want, got)
				}
			}
			for _, unwanted := range tt.unwanteds {
				if strings.Contains(got, unwanted) {
					t.Errorf("Render() unexpectedly contained %q.\nGot:\n%s", unwanted, got)
				}
			}
		})
	}
}

func TestDoc_RenderMarkdown_Symbol(t *testing.T) {
	d := &Doc{
		Package:     "samplepkg",
		ImportPath:  "example.com/samplepkg",
		SymbolName:  "Worker",
		Type:        TypeType,
		SourcePath:  "worker.go",
		Line:        28,
		Definition:  "type Worker struct{}",
		Description: "Worker processes jobs.",
		References:  []string{"cmd/app/worker.go:12", "cmd/app/pool.go:45"},
		PkgGoDevURL: "https://pkg.go.dev/example.com/samplepkg#Worker",
	}
	got := Render(d)
	wants := []string{
		"# example.com/samplepkg",
		"## type Worker",
		"worker.go:28",
		"type Worker struct{}",
		"Worker processes jobs.",
		"### Usages",
		"cmd/app/worker.go:12",
		"cmd/app/pool.go:45",
		"https://pkg.go.dev/example.com/samplepkg#Worker",
	}
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("Render() missing symbol documentation content %q.\nGot:\n%s", want, got)
		}
	}
}

func TestLoadWithFallback(t *testing.T) {
	BlockGoGetForTest(t)
	ctx := context.Background()

	t.Run("stdlib fmt", func(t *testing.T) {
		d, err := LoadWithFallback(ctx, "fmt", "")
		if err != nil {
			t.Fatalf("LoadWithFallback(\"fmt\", \"\") error = %v", err)
		}
		if d.Package != "fmt" {
			t.Errorf("LoadWithFallback() Package = %q, want %q", d.Package, "fmt")
		}
		md := Render(d)
		if !strings.Contains(md, "# fmt") {
			t.Errorf("Render(d) missing '# fmt'. Got:\n%s", md)
		}
	})

	t.Run("non-existent package", func(t *testing.T) {
		_, err := LoadWithFallback(ctx, "nonexistent/invalid/package/path/xyz987", "")
		if err == nil {
			t.Fatal("LoadWithFallback() expected error for non-existent package, got nil")
		}
		if !strings.Contains(err.Error(), "could not find documentation for") {
			t.Errorf("unexpected error message: %v", err)
		}
	})
}

func TestSymbolDocumentation_Lookups(t *testing.T) {
	BlockGoGetForTest(t)
	ctx := context.Background()

	tests := []struct {
		name        string
		pkgPath     string
		symbol      string
		wantType    string
		wantDef     string
		wantErr     bool
		wantErrSubs []string
	}{
		{
			name:     "function",
			pkgPath:  "fmt",
			symbol:   "Println",
			wantType: TypeFunction,
			wantDef:  "func Println",
		},
		{
			name:     "type Stringer",
			pkgPath:  "fmt",
			symbol:   "Stringer",
			wantType: TypeType,
			wantDef:  "Stringer",
		},
		{
			name:     "type Formatter",
			pkgPath:  "fmt",
			symbol:   "Formatter",
			wantType: TypeType,
			wantDef:  "Formatter",
		},
		{
			name:     "type State",
			pkgPath:  "fmt",
			symbol:   "State",
			wantType: TypeType,
			wantDef:  "State",
		},
		{
			name:     "method",
			pkgPath:  "os/exec",
			symbol:   "Run",
			wantType: TypeMethod,
			wantDef:  "func (c *Cmd) Run()",
		},
		{
			name:     "variable",
			pkgPath:  "io",
			symbol:   "EOF",
			wantType: TypeVar,
		},
		{
			name:     "constant",
			pkgPath:  "io",
			symbol:   "SeekStart",
			wantType: TypeConst,
		},
		{
			name:        "non-existent with fuzzy suggestion",
			pkgPath:     "fmt",
			symbol:      "Printfln",
			wantErr:     true,
			wantErrSubs: []string{`symbol "Printfln" not found in package fmt`, "Did you mean:"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, err := LoadWithFallback(ctx, tt.pkgPath, tt.symbol)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %s.%s, got nil", tt.pkgPath, tt.symbol)
				}
				for _, sub := range tt.wantErrSubs {
					if !strings.Contains(err.Error(), sub) {
						t.Errorf("error %q missing substring %q", err.Error(), sub)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadWithFallback(%q, %q) error = %v", tt.pkgPath, tt.symbol, err)
			}
			if d.Type != tt.wantType || d.SymbolName != tt.symbol {
				t.Errorf("got type=%q name=%q, want type=%q name=%q", d.Type, d.SymbolName, tt.wantType, tt.symbol)
			}
			if tt.wantDef != "" && !strings.Contains(d.Definition, tt.wantDef) {
				t.Errorf("Definition missing %q: %q", tt.wantDef, d.Definition)
			}
		})
	}
}

func TestHandleEmptyFiles(t *testing.T) {
	t.Run("with subpackages", func(t *testing.T) {
		d := &Doc{
			SubPackages: []string{"example.com/mod/sub1", "example.com/mod/sub2"},
		}
		res, err := handleEmptyFiles(d, "example.com/mod")
		if err != nil {
			t.Fatalf("handleEmptyFiles() error = %v", err)
		}
		if res.Package != "module_root" {
			t.Errorf("Package = %q, want 'module_root'", res.Package)
		}
		if !strings.Contains(res.Description, "Module root for example.com/mod") {
			t.Errorf("Description missing module root note: %q", res.Description)
		}
	})

	t.Run("without subpackages", func(t *testing.T) {
		d := &Doc{
			SubPackages: nil,
		}
		res, err := handleEmptyFiles(d, "example.com/empty")
		if err == nil {
			t.Fatal("handleEmptyFiles() expected error, got nil")
		}
		if res != nil {
			t.Errorf("expected nil Doc, got %+v", res)
		}
		if !strings.Contains(err.Error(), "no files found in package example.com/empty") {
			t.Errorf("unexpected error message: %v", err)
		}
	})
}

func TestSuggestPackages(t *testing.T) {
	BlockGoGetForTest(t)
	ctx := context.Background()
	suggestions := suggestPackages(ctx, "fmtr")

	found := false
	for _, s := range suggestions {
		if s == "fmt" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("suggestPackages(\"fmtr\") did not include 'fmt', got %v", suggestions)
	}
}

func setupTestPkgForReturnTypeDef(t *testing.T) (*token.FileSet, *godocpkg.Package, map[string]*godocpkg.Func) {
	t.Helper()
	src := `package testpkg

type MyResult struct {
	ID string
}

type OtherResult struct {
	Count int
}

func ReturnPtr() *MyResult { return nil }
func ReturnVal() MyResult { return MyResult{} }
func ReturnSliceVal() []MyResult { return nil }
func ReturnSlicePtr() []*MyResult { return nil }
func ReturnMulti() (int, *MyResult, error) { return 0, nil, nil }
func ReturnMultiCustom() (*MyResult, *OtherResult, error) { return nil, nil, nil }
func ReturnMap() map[string]*MyResult { return nil }
func ReturnChan() <-chan *MyResult { return nil }
func ReturnNone() {}
func ReturnBuiltin() int { return 0 }
func ReturnUnknown() (*UnknownType, *OtherUnknown) { return nil, nil }
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "testpkg.go", src, parser.ParseComments)
	if err != nil {
		t.Fatalf("parser.ParseFile failed: %v", err)
	}

	docPkg, err := godocpkg.NewFromFiles(fset, []*ast.File{file}, "testpkg")
	if err != nil {
		t.Fatalf("doc.NewFromFiles failed: %v", err)
	}

	funcMap := make(map[string]*godocpkg.Func)
	for _, f := range docPkg.Funcs {
		funcMap[f.Name] = f
	}
	for _, typ := range docPkg.Types {
		for _, f := range typ.Funcs {
			funcMap[f.Name] = f
		}
	}
	return fset, docPkg, funcMap
}

func TestFindReturnTypeDefinition_Table(t *testing.T) {
	fset, docPkg, funcMap := setupTestPkgForReturnTypeDef(t)

	tests := []struct {
		funcName string
		wantDefs []string
	}{
		{"ReturnPtr", []string{"type MyResult struct"}},
		{"ReturnVal", []string{"type MyResult struct"}},
		{"ReturnSliceVal", []string{"type MyResult struct"}},
		{"ReturnSlicePtr", []string{"type MyResult struct"}},
		{"ReturnMulti", []string{"type MyResult struct"}},
		{"ReturnMultiCustom", []string{"type MyResult struct", "type OtherResult struct"}},
		{"ReturnMap", []string{"type MyResult struct"}},
		{"ReturnChan", []string{"type MyResult struct"}},
		{"ReturnNone", nil},
		{"ReturnBuiltin", nil},
		{"ReturnUnknown", nil},
	}

	for _, tt := range tests {
		t.Run(tt.funcName, func(t *testing.T) {
			fn, ok := funcMap[tt.funcName]
			if !ok {
				t.Fatalf("function %q not found in parsed package", tt.funcName)
			}
			got := findReturnTypeDefinition(fset, docPkg, fn)
			if len(tt.wantDefs) > 0 {
				for _, want := range tt.wantDefs {
					if !strings.Contains(got, want) {
						t.Errorf("findReturnTypeDefinition(%s) = %q, want definition containing %q", tt.funcName, got, want)
					}
				}
			} else if got != "" {
				t.Errorf("findReturnTypeDefinition(%s) = %q, want empty string", tt.funcName, got)
			}
		})
	}
}

func TestSetPackageName(t *testing.T) {
	t.Run("empty package name fallback to import path basename", func(t *testing.T) {
		d := &Doc{}
		setPackageName(d, &godocpkg.Package{Name: ""}, "github.com/foo/bar")
		if d.Package != "bar" {
			t.Errorf("setPackageName() Package = %q, want 'bar'", d.Package)
		}
	})

	t.Run("explicit package name", func(t *testing.T) {
		d := &Doc{}
		setPackageName(d, &godocpkg.Package{Name: "custom"}, "github.com/foo/bar")
		if d.Package != "custom" {
			t.Errorf("setPackageName() Package = %q, want 'custom'", d.Package)
		}
	})
}

func TestParsePackageDocs_Direct(t *testing.T) {
	tempDir := t.TempDir()
	code := `// Package mypkg provides test utilities.
package mypkg

// Add returns the sum of two integers.
func Add(a, b int) int { return a + b }

// Config holds configuration values.
type Config struct {
	Port int
}
`
	if err := os.WriteFile(filepath.Join(tempDir, "mypkg.go"), []byte(code), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	ctx := context.Background()

	t.Run("package level doc", func(t *testing.T) {
		d, err := parsePackageDocs(ctx, "mypkg", tempDir, "", "mypkg")
		if err != nil {
			t.Fatalf("parsePackageDocs failed: %v", err)
		}
		if d.Package != "mypkg" {
			t.Errorf("doc.Package = %q, want 'mypkg'", d.Package)
		}
		if !strings.Contains(d.Description, "Package mypkg provides test utilities.") {
			t.Errorf("doc.Description missing expected doc: %q", d.Description)
		}
		if len(d.Funcs) != 1 || len(d.Types) != 1 {
			t.Errorf("expected 1 func and 1 type, got %d funcs and %d types", len(d.Funcs), len(d.Types))
		}
	})

	t.Run("symbol level doc", func(t *testing.T) {
		docSym, err := parsePackageDocs(ctx, "mypkg", tempDir, "Add", "mypkg")
		if err != nil {
			t.Fatalf("parsePackageDocs(Add) failed: %v", err)
		}
		if docSym.SymbolName != "Add" || docSym.Type != TypeFunction {
			t.Errorf("docSym unexpected: %+v", docSym)
		}
	})
}

func TestListSubPackages_And_ResolvePackageDir(t *testing.T) {
	BlockGoGetForTest(t)
	ctx := context.Background()

	t.Run("ListSubPackages on non-existent directory", func(t *testing.T) {
		subs := ListSubPackages(ctx, "/nonexistent/directory/path/that/does/not/exist")
		if subs != nil {
			t.Errorf("ListSubPackages on invalid dir = %v, want nil", subs)
		}
	})

	t.Run("resolvePackageDir on invalid package", func(t *testing.T) {
		_, err := resolvePackageDir(ctx, "invalid/package/that/does/not/exist/12345")
		if err == nil {
			t.Fatal("resolvePackageDir() expected error, got nil")
		}
	})
}

func TestSetupTempModule(t *testing.T) {
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	ResetCacheForTest()
	t.Cleanup(ResetCacheForTest)
	ctx := context.Background()
	dir, err := setupTempModule(ctx)
	if err != nil {
		t.Fatalf("setupTempModule() error = %v", err)
	}
	defer func() {
		_ = os.RemoveAll(dir)
	}()

	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		t.Errorf("expected go.mod to exist in temp dir: %v", err)
	}
}

func TestFindFuzzyMatches(t *testing.T) {
	candidates := []string{"Println", "Printf", "Sprintf", "Stringer", "Scan", "fmt"}

	tests := []struct {
		query string
		want  []string
	}{
		{"Prntln", []string{"Println"}},                      // Typo
		{"printf", []string{"Println", "Printf", "Sprintf"}}, // Case insensitivity + close matches
		{"sprint", []string{"Printf", "Sprintf"}},            // Partial/Close
		{"ftm", []string{"fmt"}},                             // Package typo
		{"Xyz", nil},                                         // No match
	}

	for _, tt := range tests {
		got := findFuzzyMatches(tt.query, candidates)

		if len(got) != len(tt.want) {
			t.Errorf("findFuzzyMatches(%q) got %v, want %v", tt.query, got, tt.want)
			continue
		}

		for i := range got {
			if got[i] != tt.want[i] {
				t.Errorf("findFuzzyMatches(%q) index %d: got %q, want %q", tt.query, i, got[i], tt.want[i])
			}
		}
	}

	t.Run("candidate limit", func(t *testing.T) {
		many := []string{"item1", "item2", "item3", "item4", "item5", "item6", "item7"}
		got := findFuzzyMatches("item", many)
		if len(got) != 5 {
			t.Errorf("findFuzzyMatches() returned %d matches, want 5: %v", len(got), got)
		}
	})
}

func TestMemoryCache(t *testing.T) {
	newTestCache := func(ttl time.Duration, enabled bool) *memoryCache {
		return &memoryCache{
			docs:       make(map[string]cacheEntry[*Doc]),
			dirs:       make(map[string]cacheEntry[string]),
			subpkgs:    make(map[string]cacheEntry[[]string]),
			defaultTTL: ttl,
			enabled:    enabled,
		}
	}

	t.Run("hit, miss, and clone isolation", func(t *testing.T) {
		c := newTestCache(time.Minute, true)

		if _, ok := c.getDoc("fmt|Println|true"); ok {
			t.Fatal("expected cache miss on empty cache")
		}

		orig := &Doc{
			Package:     "fmt",
			SymbolName:  "Println",
			Type:        TypeFunction,
			SubPackages: []string{"fmt/sub"},
		}
		c.setDoc("fmt|Println|true", orig)
		orig.SymbolName = "MutatedInput"
		orig.SubPackages[0] = "mutated/sub"

		got1, ok := c.getDoc("fmt|Println|true")
		if !ok {
			t.Fatal("expected cache hit")
		}
		if got1.SymbolName != "Println" || got1.SubPackages[0] != "fmt/sub" {
			t.Errorf("input mutation leaked into cache: %+v", got1)
		}

		got1.SymbolName = "MutatedOutput"
		got1.SubPackages[0] = "mutated/out"

		got2, ok := c.getDoc("fmt|Println|true")
		if !ok {
			t.Fatal("expected second cache hit")
		}
		if got2.SymbolName != "Println" || got2.SubPackages[0] != "fmt/sub" {
			t.Errorf("output mutation leaked into cache: %+v", got2)
		}

		// Dir and subpkgs hit/miss and slice isolation
		c.setDir("fmt", "/go/src/fmt")
		if dir, ok := c.getDir("fmt"); !ok || dir != "/go/src/fmt" {
			t.Errorf("getDir() = (%q, %v), want (/go/src/fmt, true)", dir, ok)
		}
		c.setSubpkgs("/go/src/fmt", []string{"fmt/a"})
		subs, ok := c.getSubpkgs("/go/src/fmt")
		if !ok || len(subs) != 1 || subs[0] != "fmt/a" {
			t.Fatalf("getSubpkgs() = (%v, %v), want ([fmt/a], true)", subs, ok)
		}
		subs[0] = "mutated"
		if subs2, _ := c.getSubpkgs("/go/src/fmt"); subs2[0] != "fmt/a" {
			t.Errorf("subpkgs slice mutation leaked into cache: %v", subs2)
		}
	})

	t.Run("disabled cache ignores reads and writes", func(t *testing.T) {
		c := newTestCache(time.Minute, false)
		c.setDoc("k", &Doc{Package: "fmt"})
		c.setDir("fmt", "/go/src/fmt")
		c.setSubpkgs("/go/src/fmt", []string{"fmt/a"})

		if _, ok := c.getDoc("k"); ok {
			t.Error("expected doc miss when disabled")
		}
		if _, ok := c.getDir("fmt"); ok {
			t.Error("expected dir miss when disabled")
		}
		if _, ok := c.getSubpkgs("/go/src/fmt"); ok {
			t.Error("expected subpkgs miss when disabled")
		}

		// Even with an existing entry, disabling cache forces misses.
		c.enabled = true
		c.setDoc("k", &Doc{Package: "fmt"})
		c.enabled = false
		if _, ok := c.getDoc("k"); ok {
			t.Error("expected doc miss after disabling cache")
		}
	})

	t.Run("TTL expiry", func(t *testing.T) {
		c := newTestCache(time.Minute, true)
		c.setDoc("k", &Doc{Package: "fmt"})
		c.setDir("fmt", "/go/src/fmt")
		c.setSubpkgs("/go/src/fmt", []string{"fmt/a"})

		if _, ok := c.getDoc("k"); !ok {
			t.Fatal("expected hit before expiry")
		}

		past := time.Now().Add(-time.Second)
		docEntry := c.docs["k"]
		docEntry.expiresAt = past
		c.docs["k"] = docEntry

		dirEntry := c.dirs["fmt"]
		dirEntry.expiresAt = past
		c.dirs["fmt"] = dirEntry

		subEntry := c.subpkgs["/go/src/fmt"]
		subEntry.expiresAt = past
		c.subpkgs["/go/src/fmt"] = subEntry

		if _, ok := c.getDoc("k"); ok {
			t.Error("expected expired doc to miss")
		}
		if _, ok := c.getDir("fmt"); ok {
			t.Error("expected expired dir to miss")
		}
		if _, ok := c.getSubpkgs("/go/src/fmt"); ok {
			t.Error("expected expired subpkgs to miss")
		}
	})
}

func TestLoadPackageFiles(t *testing.T) {
	tempDir := t.TempDir()

	// Regular Go file
	mainCode := `package mypkg
func Hello() string { return "hello" }
`
	if err := os.WriteFile(filepath.Join(tempDir, "main.go"), []byte(mainCode), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	// Example test file (should be included)
	exampleCode := `package mypkg_test
import "fmt"
func ExampleHello() {
	fmt.Println("hello")
}
`
	if err := os.WriteFile(filepath.Join(tempDir, "example_test.go"), []byte(exampleCode), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	// Unit test file (should be excluded)
	unitTestCode := `package mypkg
import "testing"
func TestHello(t *testing.T) {}
`
	if err := os.WriteFile(filepath.Join(tempDir, "main_test.go"), []byte(unitTestCode), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	fset := token.NewFileSet()
	files, err := loadPackageFiles(fset, tempDir)
	if err != nil {
		t.Fatalf("loadPackageFiles failed: %v", err)
	}

	// Should have main.go and example_test.go, but not main_test.go
	if len(files) != 2 {
		t.Fatalf("loadPackageFiles expected 2 files, got %d", len(files))
	}
}

func TestDoc_Clone(t *testing.T) {
	var nilDoc *Doc
	if nilDoc.Clone() != nil {
		t.Error("nilDoc.Clone() expected nil")
	}

	orig := &Doc{
		Package:     "test",
		Examples:    []Example{{Name: "Ex1"}},
		SubPackages: []string{"sub1"},
		Funcs:       []string{"func1"},
		Types:       []string{"type1"},
		Vars:        []string{"var1"},
		Consts:      []string{"const1"},
		References:  []string{"ref1"},
	}

	clone := orig.Clone()
	if clone == nil {
		t.Fatal("clone is nil")
	}

	// Modify slices on clone to ensure deep copy
	clone.Examples[0].Name = "MutatedEx"
	clone.SubPackages[0] = "MutatedSub"
	clone.Funcs[0] = "MutatedFunc"
	clone.Types[0] = "MutatedType"
	clone.Vars[0] = "MutatedVar"
	clone.Consts[0] = "MutatedConst"
	clone.References[0] = "MutatedRef"

	if orig.Examples[0].Name != "Ex1" ||
		orig.SubPackages[0] != "sub1" ||
		orig.Funcs[0] != "func1" ||
		orig.Types[0] != "type1" ||
		orig.Vars[0] != "var1" ||
		orig.Consts[0] != "const1" ||
		orig.References[0] != "ref1" {
		t.Errorf("Original doc was mutated by clone modifications: %+v", orig)
	}
}

func TestIsExampleFile(t *testing.T) {
	tests := []struct {
		filename string
		want     bool
	}{
		{"example_test.go", true},
		{"example_foo_test.go", true},
		{"foo_example_test.go", true},
		{"foo_example_bar_test.go", true},
		{"EXAMPLE_TEST.GO", true},
		{"EXAMPLE_FOO_TEST.GO", true},
		{"main_test.go", false},
		{"foo_test.go", false},
		{"test.go", false},
		{"doc.go", false},
		{"main.go", false},
	}

	for _, tt := range tests {
		t.Run(tt.filename, func(t *testing.T) {
			got := isExampleFile(tt.filename)
			if got != tt.want {
				t.Errorf("isExampleFile(%q) = %v, want %v", tt.filename, got, tt.want)
			}
		})
	}
}

func TestResolvePackageDir_Security_TraversalAndFlagInjectionRejected(t *testing.T) {
	BlockGoGetForTest(t)
	ctx := context.Background()

	badPaths := []struct {
		name        string
		pkgPath     string
		wantContain string
	}{
		{"parent dir", "..", "path traversal"},
		{"parent relative", "../secret", "path traversal"},
		{"deep parent traversal", "../../etc/passwd", "path traversal"},
		{"dot-slash parent traversal", "./../sibling", "path traversal"},
		{"mid-path traversal", "internal/../../outside", "path traversal"},
		{"trailing traversal", "internal/..", "path traversal"},
		{"posix absolute path", "/etc/passwd", "absolute filesystem paths"},
		{"windows backslash traversal", `..\outside`, "backslashes are not allowed"},
		{"windows drive path", `C:/Windows/System32`, "absolute filesystem paths"},
		{"flag injection toolexec", "-toolexec=/bin/sh", "must not start with '-'"},
		{"flag injection format", "-f={{.Dir}}", "must not start with '-'"},
		{"double-dash flag", "--help", "must not start with '-'"},
	}

	for _, tc := range badPaths {
		t.Run("resolvePackageDir/"+tc.name, func(t *testing.T) {
			if _, err := resolvePackageDir(ctx, tc.pkgPath); err == nil {
				t.Fatalf("resolvePackageDir(%q) expected security error, got nil", tc.pkgPath)
			} else if !strings.Contains(err.Error(), tc.wantContain) {
				t.Errorf("resolvePackageDir(%q) err = %v, want substring %q", tc.pkgPath, err, tc.wantContain)
			}
		})
		t.Run("LoadWithFallback/"+tc.name, func(t *testing.T) {
			if _, err := LoadWithFallback(ctx, tc.pkgPath, ""); err == nil {
				t.Fatalf("LoadWithFallback(%q) expected security error, got nil", tc.pkgPath)
			} else if !strings.Contains(err.Error(), tc.wantContain) {
				t.Errorf("LoadWithFallback(%q) err = %v, want substring %q", tc.pkgPath, err, tc.wantContain)
			}
		})
	}
}

func withMockGoRunner(t *testing.T, fn goCmdRunner) {
	t.Helper()
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	ResetCacheForTest()

	orig := runGoCommand
	runGoCommand = fn
	t.Cleanup(func() {
		runGoCommand = orig
		ResetCacheForTest()
	})
}

func writeSampleGoPackage(t *testing.T, pkgName, symbolName string) string {
	t.Helper()
	dir := t.TempDir()
	src := "// Package " + pkgName + " provides offline test docs.\npackage " + pkgName + "\n\n" +
		"// " + symbolName + " is an exported test symbol.\nfunc " + symbolName + "() {}\n"
	if err := os.WriteFile(filepath.Join(dir, pkgName+".go"), []byte(src), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	return dir
}

func TestDownloadPackage_VanityRedirect_Offline(t *testing.T) {
	t.Run("vanity redirect resolves package dir", func(t *testing.T) {
		pkgDir := writeSampleGoPackage(t, "adk", "Run")
		var calls []string
		withMockGoRunner(t, func(_ context.Context, _ string, args ...string) ([]byte, error) {
			cmdLine := strings.Join(args, " ")
			calls = append(calls, cmdLine)
			switch cmdLine {
			case "get -- github.com/google/adk-go":
				return []byte("go: parsing go.mod:\n\tmodule declares its path as: google.golang.org/adk\n"),
					errors.New("exit status 1")
			case "get -- google.golang.org/adk":
				return nil, nil
			case "list -f {{.Dir}} -- google.golang.org/adk":
				return []byte(pkgDir + "\n"), nil
			default:
				return nil, errors.New("unexpected go call: " + cmdLine)
			}
		})

		gotDir, gotPath, err := downloadPackage(context.Background(), t.TempDir(), "github.com/google/adk-go")
		if err != nil {
			t.Fatalf("downloadPackage() error = %v", err)
		}
		if gotDir != pkgDir || gotPath != "google.golang.org/adk" {
			t.Errorf("downloadPackage() = (%q, %q), want (%q, %q)", gotDir, gotPath, pkgDir, "google.golang.org/adk")
		}
		if len(calls) != 3 {
			t.Errorf("expected 3 go invocations, got %d: %v", len(calls), calls)
		}
	})

	t.Run("vanity redirect falls back to module root", func(t *testing.T) {
		modDir := t.TempDir()
		withMockGoRunner(t, func(_ context.Context, _ string, args ...string) ([]byte, error) {
			switch strings.Join(args, " ") {
			case "get -- github.com/google/adk-go":
				return []byte("module declares its path as: google.golang.org/adk\n"), errors.New("exit status 1")
			case "get -- google.golang.org/adk":
				return nil, nil
			case "list -f {{.Dir}} -- google.golang.org/adk":
				return []byte("no Go files in root"), errors.New("exit status 1")
			case "list -m -f {{.Dir}} -- google.golang.org/adk":
				return []byte(modDir + "\n"), nil
			default:
				return nil, errors.New("unexpected go call")
			}
		})

		gotDir, gotPath, err := downloadPackage(context.Background(), t.TempDir(), "github.com/google/adk-go")
		if err != nil {
			t.Fatalf("downloadPackage() error = %v", err)
		}
		if gotDir != modDir || gotPath != "google.golang.org/adk" {
			t.Errorf("downloadPackage() = (%q, %q), want (%q, %q)", gotDir, gotPath, modDir, "google.golang.org/adk")
		}
	})

	t.Run("malicious vanity redirect path is rejected", func(t *testing.T) {
		badTargets := []string{"../outside", "-toolexec=/bin/sh"}
		for _, target := range badTargets {
			retried := false
			withMockGoRunner(t, func(_ context.Context, _ string, args ...string) ([]byte, error) {
				if strings.Join(args, " ") == "get -- example.com/org/repo" {
					return []byte("module declares its path as: " + target + "\n"), errors.New("exit status 1")
				}
				retried = true
				return nil, errors.New("should not retry unsafe vanity path")
			})

			_, _, err := downloadPackage(context.Background(), t.TempDir(), "example.com/org/repo")
			if err == nil || !strings.Contains(err.Error(), "secure validation failed for vanity path") {
				t.Errorf("target %q: got err = %v, want secure validation error", target, err)
			}
			if retried {
				t.Errorf("target %q: unexpectedly retried go get with unsafe vanity path", target)
			}
		}
	})
}

func TestLoadWithFallback_VanityAndParentFallback_Offline(t *testing.T) {
	t.Run("end-to-end vanity redirect sets ResolvedPath", func(t *testing.T) {
		pkgDir := writeSampleGoPackage(t, "adk", "Start")
		withMockGoRunner(t, func(_ context.Context, _ string, args ...string) ([]byte, error) {
			switch strings.Join(args, " ") {
			case "list -f {{.Dir}} -- github.com/google/adk-go":
				return []byte("not in module"), errors.New("exit status 1")
			case "mod init temp_docs_fetcher":
				return nil, nil
			case "get -- github.com/google/adk-go":
				return []byte("module declares its path as: google.golang.org/adk\n"), errors.New("exit status 1")
			case "get -- google.golang.org/adk":
				return nil, nil
			case "list -f {{.Dir}} -- google.golang.org/adk":
				return []byte(pkgDir + "\n"), nil
			default:
				return nil, errors.New("unexpected go call: " + strings.Join(args, " "))
			}
		})

		d, err := LoadWithFallback(context.Background(), "github.com/google/adk-go", "Start")
		if err != nil {
			t.Fatalf("LoadWithFallback() error = %v", err)
		}
		if d.ImportPath != "google.golang.org/adk" || d.ResolvedPath != "github.com/google/adk-go" {
			t.Errorf("got ImportPath=%q ResolvedPath=%q, want google.golang.org/adk / github.com/google/adk-go",
				d.ImportPath, d.ResolvedPath)
		}
		if d.SymbolName != "Start" || d.Type != TypeFunction {
			t.Errorf("got SymbolName=%q Type=%q, want Start / %q", d.SymbolName, d.Type, TypeFunction)
		}
	})

	t.Run("walks up to parent package and sets ResolvedPath", func(t *testing.T) {
		parentDir := writeSampleGoPackage(t, "mod", "Serve")
		withMockGoRunner(t, func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if strings.Join(args, " ") == "list -f {{.Dir}} -- example.com/org/mod" {
				return []byte(parentDir + "\n"), nil
			}
			return []byte("offline miss"), errors.New("offline miss")
		})

		d, err := LoadWithFallback(context.Background(), "example.com/org/mod/sub/missing", "")
		if err != nil {
			t.Fatalf("LoadWithFallback() error = %v", err)
		}
		if d.ImportPath != "example.com/org/mod" || d.ResolvedPath != "example.com/org/mod/sub/missing" {
			t.Errorf("got ImportPath=%q ResolvedPath=%q, want example.com/org/mod / example.com/org/mod/sub/missing",
				d.ImportPath, d.ResolvedPath)
		}
		if !strings.Contains(d.RenderMarkdown(), "parent module") {
			t.Errorf("expected parent module note in Markdown output:\n%s", d.RenderMarkdown())
		}
	})

	t.Run("domain paths stop at minParts=3", func(t *testing.T) {
		var queried []string
		withMockGoRunner(t, func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if len(args) >= 4 && args[0] == "list" {
				queried = append(queried, args[len(args)-1])
			}
			return []byte("offline miss"), errors.New("offline miss")
		})

		_, err := LoadWithFallback(context.Background(), "example.com/org/missing", "")
		if err == nil {
			t.Fatal("expected error when no parent >= 3 segments exists, got nil")
		}
		for _, p := range queried {
			if p == "example.com/org" || p == "example.com" {
				t.Errorf("parent fallback walked above minParts=3 to %q", p)
			}
		}
	})

	t.Run("stdlib parent fallback offline", func(t *testing.T) {
		BlockGoGetForTest(t)
		d, err := LoadWithFallback(context.Background(), "fmt/nonexistent", "")
		if err != nil {
			t.Fatalf("LoadWithFallback(fmt/nonexistent) error = %v", err)
		}
		if d.ImportPath != "fmt" || d.ResolvedPath != "fmt/nonexistent" {
			t.Errorf("got ImportPath=%q ResolvedPath=%q, want fmt / fmt/nonexistent", d.ImportPath, d.ResolvedPath)
		}
	})
}

func TestGlobalCache_IsolationAcrossTests(t *testing.T) {
	ResetCacheForTest()
	globalCache.setDoc("k", &Doc{Package: "sample"})
	globalCache.setDir("sample", "/tmp/sample")
	globalCache.setSubpkgs("/tmp/sample", []string{"sample/sub"})

	ResetCacheForTest()
	if _, ok := globalCache.getDoc("k"); ok {
		t.Error("expected docs cache empty after ResetCacheForTest")
	}
	if _, ok := globalCache.getDir("sample"); ok {
		t.Error("expected dirs cache empty after ResetCacheForTest")
	}
	if _, ok := globalCache.getSubpkgs("/tmp/sample"); ok {
		t.Error("expected subpkgs cache empty after ResetCacheForTest")
	}
}
