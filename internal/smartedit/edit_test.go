package smartedit

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var editTests = []struct {
	name     string
	search   string
	replace  string
	expected string
}{
	{
		"Simple Replace",
		"fmt.Println(\"Hello\")",
		"fmt.Println(\"Goodbye\")",
		"fmt.Println(\"Goodbye\")",
	},
	{
		"Whitespace Agnostic",
		"func main() { fmt.Println(\"Hello\") }",
		"func main() { fmt.Println(\"Modified\") }",
		"fmt.Println(\"Modified\")",
	},
}

func TestEdit_InvalidParams(t *testing.T) {
	testCases := []string{"", "main.go", "./pkg/file.go", "internal/server.go"}
	for _, fn := range testCases {
		res, _, err := Handler(context.TODO(), nil, SingleEditParams{Filename: fn})
		if err != nil {
			t.Fatalf("unexpected go error: %v", err)
		}
		if !res.IsError {
			t.Errorf("expected error for non-absolute filename %q", fn)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(text, "filename is required and must be an absolute path") {
			t.Errorf("expected absolute path error message, got: %s", text)
		}
	}
}

func TestEdit_TableDriven(t *testing.T) {
	initialContent := `package main
import "fmt"

func main() {
	fmt.Println("Hello")
}
`

	for _, tt := range editTests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte("module test\n\ngo 1.26.0\n"), 0600); err != nil {
				t.Fatal(err)
			}

			filePath := filepath.Join(tmpDir, "main.go")
			if err := os.WriteFile(filePath, []byte(initialContent), 0600); err != nil {
				t.Fatal(err)
			}

			res, _, err := Handler(context.TODO(), nil, SingleEditParams{
				Filename:   filePath,
				OldContent: tt.search,
				NewContent: tt.replace,
			})
			if err != nil {
				t.Fatalf("singleEditHandler failed: %v", err)
			}
			if res.IsError {
				t.Fatalf("Tool returned error: %v", res.Content[0].(*mcp.TextContent).Text)
			}

			newContent, err := os.ReadFile(filepath.Clean(filePath))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(newContent), tt.expected) {
				t.Errorf("expected %q in content, got: %s", tt.expected, string(newContent))
			}
		})
	}
}

func TestEdit_Broken(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte("module broken\n\ngo 1.26.0\n"), 0600); err != nil {
		t.Fatal(err)
	}

	filePath := filepath.Join(tmpDir, "main.go")
	if err := os.WriteFile(filePath, []byte("package main\n\nfunc main() {}"), 0600); err != nil {
		t.Fatal(err)
	}

	// 1. Invalid Syntax (should fail immediately in imports.Process)
	res, _, _ := Handler(context.TODO(), nil, SingleEditParams{
		Filename:   filePath,
		OldContent: "func main() {}",
		NewContent: "func main() { invalid syntax }",
	})
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "edit produced invalid Go code") {
		t.Errorf("expected error for invalid syntax, got: %s", res.Content[0].(*mcp.TextContent).Text)
	}

	// 2. Broken Implementation (Valid syntax but undefined symbol - caught in Post-Check go vet)
	res2, _, err := Handler(context.TODO(), nil, SingleEditParams{
		Filename:   filePath,
		OldContent: "func main() {}",
		NewContent: "func main() { undefinedVar() }",
	})
	if err != nil {
		t.Fatalf("unexpected handler error: %v", err)
	}
	if res2 == nil || !res2.IsError {
		t.Fatalf("expected error from post-edit compiler check, got success")
	}
	output := res2.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(output, "Post-edit diagnostics check failed") {
		t.Errorf("expected diagnostics check failure, got: %s", output)
	}

	// Verify rollback restored original content
	restored, err := os.ReadFile(filepath.Clean(filePath))
	if err != nil {
		t.Fatalf("failed to read file after rollback: %v", err)
	}
	if string(restored) != "package main\n\nfunc main() {}" {
		t.Errorf("expected content to be rolled back to original, got: %q", string(restored))
	}
}

func TestExecuteEdits_TransactionBehaviors(t *testing.T) {
	ctx := context.Background()

	t.Run("empty edits list rejected", func(t *testing.T) {
		res, err := ExecuteEdits(ctx, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res == nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "no edit operations provided") {
			t.Errorf("expected empty edits error, got: %v", res)
		}
	})

	t.Run("direct ExecuteEdits rejects relative path", func(t *testing.T) {
		t.Chdir(t.TempDir())
		res, err := ExecuteEdits(ctx, nil, []FileEdit{{Filename: "relative/file.go", NewContent: "package main\n"}})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res == nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "must be an absolute path") {
			t.Errorf("expected absolute path error, got: %v", res)
		}
	})

	t.Run("trailing whitespace on absolute filename edits target in place", func(t *testing.T) {
		tmpDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte("module ws\n\ngo 1.26.0\n"), 0600); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(tmpDir, "main.go")
		if err := os.WriteFile(target, []byte("package main\n\nfunc main() {\n\t_ = 1\n}\n"), 0600); err != nil {
			t.Fatal(err)
		}

		res, err := ExecuteEdits(ctx, nil, []FileEdit{{
			Filename:   " " + target + " ",
			OldContent: "_ = 1",
			NewContent: "_ = 2",
		}})
		if err != nil || res.IsError {
			t.Fatalf("expected trimmed path edit to succeed, err=%v res=%v", err, res)
		}
		got, err := os.ReadFile(filepath.Clean(target))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(got), "_ = 2") {
			t.Errorf("expected target file to be updated, got:\n%s", string(got))
		}
		entries, err := os.ReadDir(tmpDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 2 {
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Errorf("expected only go.mod and main.go in %s, got %v", tmpDir, names)
		}
	})
}

func TestExecuteEdits_CreateAppendRangeAndThreshold(t *testing.T) {
	ctx := context.Background()

	t.Run("create new file in nested directory and rollback on vet failure", func(t *testing.T) {
		tmpDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte("module newmod\n\ngo 1.26.0\n"), 0600); err != nil {
			t.Fatal(err)
		}

		// Valid new file in nested nonexistent directories succeeds.
		goodPath := filepath.Join(tmpDir, "sub", "pkg", "good.go")
		res, err := ExecuteEdits(ctx, nil, []FileEdit{{
			Filename:   goodPath,
			NewContent: "package pkg\n\nfunc Value() int { return 42 }\n",
		}})
		if err != nil || res.IsError {
			t.Fatalf("expected new file creation to succeed, err=%v res=%v", err, res)
		}
		if _, err := os.Stat(goodPath); err != nil {
			t.Fatalf("expected created file to exist: %v", err)
		}

		// Invalid new file in fresh nested directory rolls back both file and created dirs.
		badDir := filepath.Join(tmpDir, "rolledback")
		badPath := filepath.Join(badDir, "inner", "bad.go")
		res, err = ExecuteEdits(ctx, nil, []FileEdit{{
			Filename:   badPath,
			NewContent: "package inner\n\nfunc Bad() { missingSymbol() }\n",
		}})
		if err == nil || res == nil || !res.IsError {
			t.Fatalf("expected vet failure for invalid new file, err=%v res=%v", err, res)
		}
		if _, statErr := os.Stat(badPath); !os.IsNotExist(statErr) {
			t.Errorf("expected rolled-back file to be removed")
		}
		if _, statErr := os.Stat(badDir); !os.IsNotExist(statErr) {
			t.Errorf("expected newly created parent directory %s to be removed on rollback", badDir)
		}
	})

	t.Run("append mode with and without trailing newline", func(t *testing.T) {
		tmpDir := t.TempDir()
		noNL := filepath.Join(tmpDir, "notes.txt")
		if err := os.WriteFile(noNL, []byte("first"), 0600); err != nil {
			t.Fatal(err)
		}
		res, err := ExecuteEdits(ctx, nil, []FileEdit{{
			Filename:   noNL,
			NewContent: "second\n",
			Append:     true,
		}})
		if err != nil || res.IsError {
			t.Fatalf("append without trailing newline failed: err=%v res=%v", err, res)
		}
		got, err := os.ReadFile(filepath.Clean(noNL))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "first\nsecond\n" {
			t.Errorf("append without trailing newline = %q, want %q", string(got), "first\nsecond\n")
		}

		// Now file already ends with '\n'; appending must not insert a duplicate blank line.
		res, err = ExecuteEdits(ctx, nil, []FileEdit{{
			Filename:   noNL,
			NewContent: "third\n",
			Append:     true,
		}})
		if err != nil || res.IsError {
			t.Fatalf("append with trailing newline failed: err=%v res=%v", err, res)
		}
		got, err = os.ReadFile(filepath.Clean(noNL))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "first\nsecond\nthird\n" {
			t.Errorf("append with trailing newline = %q, want %q", string(got), "first\nsecond\nthird\n")
		}
	})
}

func TestExecuteEdits_LineRangeAndThreshold(t *testing.T) {
	ctx := context.Background()

	t.Run("line range restricts replacement to matching window and rejects bad range", func(t *testing.T) {
		tmpDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte("module rng\n\ngo 1.26.0\n"), 0600); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(tmpDir, "main.go")
		src := "package main\n\nimport \"fmt\"\n\nfunc first() {\n\tfmt.Println(\"dup\")\n}\n\nfunc second() {\n\tfmt.Println(\"dup\")\n}\n"
		if err := os.WriteFile(target, []byte(src), 0600); err != nil {
			t.Fatal(err)
		}

		// Invalid line range (end < start) returns line range error without modifying file.
		badRes, err := ExecuteEdits(ctx, nil, []FileEdit{{
			Filename:   target,
			OldContent: `fmt.Println("dup")`,
			NewContent: `fmt.Println("changed")`,
			StartLine:  9,
			EndLine:    5,
		}})
		if err != nil || badRes == nil || !badRes.IsError || !strings.Contains(badRes.Content[0].(*mcp.TextContent).Text, "line range error") {
			t.Fatalf("expected line range error, err=%v res=%v", err, badRes)
		}

		// Restricted range [9..11] replaces ONLY the second occurrence.
		okRes, err := ExecuteEdits(ctx, nil, []FileEdit{{
			Filename:   target,
			OldContent: `fmt.Println("dup")`,
			NewContent: `fmt.Println("second_only")`,
			StartLine:  9,
			EndLine:    11,
		}})
		if err != nil || okRes.IsError {
			t.Fatalf("line-scoped edit failed: err=%v res=%v", err, okRes)
		}
		got, err := os.ReadFile(filepath.Clean(target))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(got), `"dup"`) != 1 || !strings.Contains(string(got), `"second_only"`) {
			t.Errorf("expected first occurrence preserved and second updated, got:\n%s", string(got))
		}
	})

	t.Run("confidence threshold rejection and clamping", func(t *testing.T) {
		tmpDir := t.TempDir()
		target := filepath.Join(tmpDir, "notes.txt")
		if err := os.WriteFile(target, []byte("alpha\nbeta_value\ngamma\n"), 0600); err != nil {
			t.Fatal(err)
		}

		// Default 0.95 threshold rejects a low-confidence fuzzy match and reports Best Match Found.
		rejRes, err := ExecuteEdits(ctx, nil, []FileEdit{{
			Filename:   target,
			OldContent: "beta_XXXXX",
			NewContent: "beta_new",
		}})
		if err != nil || rejRes == nil || !rejRes.IsError {
			t.Fatalf("expected low-confidence rejection, err=%v res=%v", err, rejRes)
		}
		msg := rejRes.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(msg, "match not found with sufficient confidence") || !strings.Contains(msg, "Best Match Found (Lines 2-2)") {
			t.Errorf("unexpected rejection message:\n%s", msg)
		}

		// Threshold > 1.0 clamps to 1.0 so an exact match still succeeds.
		clampHigh, err := ExecuteEdits(ctx, nil, []FileEdit{{
			Filename:   target,
			OldContent: "beta_value",
			NewContent: "beta_exact",
			Threshold:  1.5,
		}})
		if err != nil || clampHigh.IsError {
			t.Fatalf("expected threshold > 1.0 clamped to 1.0 to allow exact match, err=%v res=%v", err, clampHigh)
		}

		// Lower explicit threshold accepts the fuzzy match.
		fuzzyOK, err := ExecuteEdits(ctx, nil, []FileEdit{{
			Filename:   target,
			OldContent: "beta_XXXXX",
			NewContent: "beta_fuzzy",
			Threshold:  0.4,
		}})
		if err != nil || fuzzyOK.IsError {
			t.Fatalf("expected explicit 0.4 threshold to accept fuzzy match, err=%v res=%v", err, fuzzyOK)
		}
		got, err := os.ReadFile(filepath.Clean(target))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(got), "beta_fuzzy") {
			t.Errorf("expected fuzzy replacement in file, got:\n%s", string(got))
		}
	})
}

func TestExecuteEdits_NewFileNeverWorldWritable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows os.Stat synthesizes 0666 without POSIX mode bits")
	}
	ctx := context.Background()
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte("module permtest\n\ngo 1.26.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Newly created file must NEVER be world-writable (mode & 0002 == 0).
	newFile := filepath.Join(tmpDir, "created.go")
	res, err := ExecuteEdits(ctx, nil, []FileEdit{{
		Filename:   newFile,
		NewContent: "package permtest\n\nfunc Hello() string { return \"ok\" }\n",
	}})
	if err != nil || res.IsError {
		t.Fatalf("new file creation failed: err=%v res=%v", err, res)
	}
	info, err := os.Stat(newFile)
	if err != nil {
		t.Fatalf("stat new file: %v", err)
	}
	perm := info.Mode().Perm()
	if perm&0o002 != 0 {
		t.Errorf("newly created file %s is world-writable: mode=%#o (want mode & 0002 == 0)", newFile, perm)
	}
	if perm&0o600 != 0o600 {
		t.Errorf("newly created file %s missing owner rw bits: mode=%#o", newFile, perm)
	}

	// 2. Overwriting an existing restrictive (0600) file preserves its mode.
	privateFile := filepath.Join(tmpDir, "private.go")
	if err := os.WriteFile(privateFile, []byte("package permtest\n\nfunc Secret() int { return 1 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = ExecuteEdits(ctx, nil, []FileEdit{{
		Filename:   privateFile,
		OldContent: "return 1",
		NewContent: "return 2",
	}})
	if err != nil || res.IsError {
		t.Fatalf("overwrite failed: err=%v res=%v", err, res)
	}
	privInfo, err := os.Stat(privateFile)
	if err != nil {
		t.Fatalf("stat private file: %v", err)
	}
	if privInfo.Mode().Perm()&0o002 != 0 {
		t.Errorf("overwritten file is world-writable: mode=%#o", privInfo.Mode().Perm())
	}
}
