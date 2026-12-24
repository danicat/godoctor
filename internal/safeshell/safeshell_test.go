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

package safeshell_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/danicat/godoctor/internal/safeshell"
)

func TestValidate(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		wantErr     bool
		errContains string
	}{
		// Valid inputs (direct execve passes arguments directly without shell evaluation)
		{"Simple command", "go", false, ""},
		{"Subcommand", "version", false, ""},
		{"Flag", "-f", false, ""},
		{"Format string without dollar/pipe", "{{.Dir}}", false, ""},
		{"Import path", "github.com/google/uuid", false, ""},
		{"Path with dots and slashes", "./foo/bar/baz.go", false, ""},
		{"Alphanumeric with dashes and underscores", "my-arg_123", false, ""},

		// Regex filters with dollar signs and anchors
		{"Regex test filter", "-run=^TestAuth$", false, ""},
		{"Benchmark regex filter", "-bench=^BenchmarkHash$", false, ""},

		// SQL queries with operators (<, >, ;, newlines, carriage returns)
		{"SQL query with comparisons", "SELECT * FROM all_coverage WHERE count < 5 AND count > 0\nORDER BY count", false, ""},
		{"SQL query with semicolon", "SELECT * FROM all_tests WHERE action = 'fail';", false, ""},

		// Arguments with pipes, redirects, dollar signs, backticks
		{"Pipe in argument", "cat|sh", false, ""},
		{"Backgrounding in argument", "echo&", false, ""},
		{"Semicolon in argument", "echo;rm -rf /", false, ""},
		{"Redirect input in argument", "cat<file", false, ""},
		{"Redirect output in argument", "echo>file", false, ""},
		{"Backticks in argument", "`whoami`", false, ""},
		{"Dollar variable in argument", "$PATH", false, ""},
		{"Subshell expansion in argument", "$(id)", false, ""},
		{"Newline in argument", "echo\nhello", false, ""},
		{"Carriage return in argument", "echo\rhello", false, ""},

		// Disallowed null bytes
		{"Null byte", "echo\x00hello", true, "null byte"},
		{"Trailing null byte", "go\x00", true, "null byte"},
		{"Leading null byte", "\x00go", true, "null byte"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := safeshell.Validate(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("Validate(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
			}
			if tt.errContains != "" && (err == nil || !strings.Contains(err.Error(), tt.errContains)) {
				t.Errorf("Validate(%q) error = %v, want substring %q", tt.input, err, tt.errContains)
			}
		})
	}
}

func TestValidateCommandName(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		wantErr     bool
		errContains string
	}{
		{"Valid command", "go", false, ""},
		{"Valid binary with path", "/usr/local/bin/go", false, ""},
		{"Valid binary with space (ASCII 32 boundary)", "/Applications/My App/bin/go", false, ""},
		{"Valid binary with tilde (ASCII 126 boundary)", "/home/~user/bin/go", false, ""},
		{"Valid binary with non-ASCII UTF-8 (>127)", "/opt/café/bin/go", false, ""},
		{"Valid binary with dashes", "golangci-lint", false, ""},
		{"Empty command name", "", true, "cannot be empty"},
		{"Whitespace only command name", "   ", true, "cannot be empty"},
		{"Command name with newline", "go\n", true, "control character"},
		{"Command name with carriage return", "go\r", true, "control character"},
		{"Command name with null byte", "go\x00", true, "null byte"},
		{"Command name with tab", "go\t", true, "control character"},
		{"Command name with escape", "go\x1b", true, "control character"},
		{"Command name with unit separator (ASCII 31 boundary)", "go\x1f", true, "control character"},
		{"Command name with SOH", "go\x01", true, "control character"},
		{"Command name with DEL (ASCII 127 boundary)", "go\x7f", true, "control character"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := safeshell.ValidateCommandName(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateCommandName(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
			}
			if tt.errContains != "" && (err == nil || !strings.Contains(err.Error(), tt.errContains)) {
				t.Errorf("ValidateCommandName(%q) error = %v, want substring %q", tt.input, err, tt.errContains)
			}
		})
	}
}

func TestCommandContext(t *testing.T) {
	ctx := context.Background()

	testValidCommandContext(ctx, t)
	testInvalidCommandContext(ctx, t)
}

func testValidCommandContext(ctx context.Context, t *testing.T) {
	t.Run("Valid command and args", func(t *testing.T) {
		cmd, err := safeshell.CommandContext(ctx, "go", "version")
		if err != nil {
			t.Fatalf("CommandContext() unexpected error: %v", err)
		}
		if cmd == nil {
			t.Fatal("CommandContext() returned nil cmd")
		}
		if len(cmd.Args) != 2 || cmd.Args[0] != "go" || cmd.Args[1] != "version" {
			t.Errorf("CommandContext() args = %v, want [go version]", cmd.Args)
		}
	})

	t.Run("Valid command with regex and operators", func(t *testing.T) {
		query := "SELECT * FROM all_coverage WHERE count < 5"
		cmd, err := safeshell.CommandContext(ctx, "go", "test", "-run=^TestAuth$", query)
		if err != nil {
			t.Fatalf("CommandContext() unexpected error: %v", err)
		}
		if cmd == nil {
			t.Fatal("CommandContext() returned nil cmd")
		}
		if len(cmd.Args) != 4 {
			t.Errorf("CommandContext() args length = %d, want 4", len(cmd.Args))
		}
	})
}

func testInvalidCommandContext(ctx context.Context, t *testing.T) {
	t.Run("Invalid command name - empty", func(t *testing.T) {
		cmd, err := safeshell.CommandContext(ctx, "", "version")
		if err == nil {
			t.Error("CommandContext() expected error for empty command name, got nil")
		}
		if cmd != nil {
			t.Errorf("CommandContext() expected nil cmd, got %v", cmd)
		}
		if err != nil && !strings.Contains(err.Error(), "invalid command name") {
			t.Errorf("CommandContext() error = %v, want containing 'invalid command name'", err)
		}
	})

	t.Run("Invalid command name - newline", func(t *testing.T) {
		cmd, err := safeshell.CommandContext(ctx, "go\n", "version")
		if err == nil {
			t.Error("CommandContext() expected error for newline in command name, got nil")
		}
		if cmd != nil {
			t.Errorf("CommandContext() expected nil cmd, got %v", cmd)
		}
		if err != nil && !strings.Contains(err.Error(), "invalid command name") {
			t.Errorf("CommandContext() error = %v, want containing 'invalid command name'", err)
		}
	})

	t.Run("Invalid command name - null byte", func(t *testing.T) {
		cmd, err := safeshell.CommandContext(ctx, "go\x00", "version")
		if err == nil {
			t.Error("CommandContext() expected error for null byte in command name, got nil")
		}
		if cmd != nil {
			t.Errorf("CommandContext() expected nil cmd, got %v", cmd)
		}
		if err != nil && (!strings.Contains(err.Error(), "invalid command name") || !strings.Contains(err.Error(), "null byte")) {
			t.Errorf("CommandContext() error = %v, want containing 'invalid command name' and 'null byte'", err)
		}
	})

	t.Run("Invalid argument - null byte", func(t *testing.T) {
		cmd, err := safeshell.CommandContext(ctx, "go", "list\x00")
		if err == nil {
			t.Error("CommandContext() expected error for null byte in argument, got nil")
		}
		if cmd != nil {
			t.Errorf("CommandContext() expected nil cmd, got %v", cmd)
		}
		if err != nil && !strings.Contains(err.Error(), "invalid argument") {
			t.Errorf("CommandContext() error = %v, want containing 'invalid argument'", err)
		}
	})
}

func TestValidatePackagePattern(t *testing.T) {
	tests := []struct {
		name        string
		pattern     string
		wantErr     bool
		errContains string
	}{
		{"all packages", "./...", false, ""},
		{"relative subpath", "./internal/safeshell", false, ""},
		{"current dir", ".", false, ""},
		{"stdlib package", "net/http", false, ""},
		{"module import path", "github.com/danicat/godoctor/cmd/godoctor", false, ""},
		{"toolexec injection", "-toolexec=/bin/sh", true, "must not start with '-'"},
		{"exec flag injection", "-exec=id", true, "must not start with '-'"},
		{"double-dash flag", "--help", true, "must not start with '-'"},
		{"single dash", "-", true, "must not start with '-'"},
		{"empty pattern", "", true, "cannot be empty"},
		{"whitespace only", "   ", true, "cannot be empty"},
		{"embedded space", "./pkg -toolexec=id", true, "contains whitespace"},
		{"null byte", "./pkg\x00", true, "null byte"},
		{"control char", "./pkg\n", true, "control character"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := safeshell.ValidatePackagePattern(tt.pattern)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidatePackagePattern(%q) err = %v, wantErr %v", tt.pattern, err, tt.wantErr)
			}
			if tt.errContains != "" && (err == nil || !strings.Contains(err.Error(), tt.errContains)) {
				t.Errorf("ValidatePackagePattern(%q) err = %v, want substring %q", tt.pattern, err, tt.errContains)
			}
		})
	}
}

func TestConfinePath(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()

	realWS, err := filepath.EvalSymlinks(ws)
	if err != nil {
		t.Fatal(err)
	}

	// Valid relative target inside workspace (including non-existent nested dir).
	got, err := safeshell.ConfinePath(ws, filepath.Join("bin", "godoctor"))
	if err != nil {
		t.Fatalf("ConfinePath(valid relative) unexpected error: %v", err)
	}
	want := filepath.Join(realWS, "bin", "godoctor")
	if got != want {
		t.Errorf("ConfinePath(valid relative) = %q, want %q", got, want)
	}

	// Valid absolute path inside workspace.
	gotAbs, err := safeshell.ConfinePath(ws, filepath.Join(ws, "out", "app"))
	if err != nil {
		t.Fatalf("ConfinePath(valid abs) unexpected error: %v", err)
	}
	if gotAbs != filepath.Join(realWS, "out", "app") {
		t.Errorf("ConfinePath(valid abs) = %q", gotAbs)
	}

	// Lexical traversal and outside absolute paths must be rejected.
	badTargets := []string{
		"../escape",
		filepath.Join("sub", "..", "..", "escape"),
		filepath.Join(outside, "pwn.bin"),
		"-flaglike",
		"",
		"bad\x00path",
	}
	for _, target := range badTargets {
		if _, err := safeshell.ConfinePath(ws, target); err == nil {
			t.Errorf("ConfinePath(%q) expected error, got nil", target)
		}
	}

	// Symlink inside workspace pointing outside workspace must be rejected.
	escapeLink := filepath.Join(ws, "escape_link")
	if symErr := os.Symlink(outside, escapeLink); symErr != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("skipping symlink test on Windows without symlink privilege: %v", symErr)
		}
		t.Fatalf("os.Symlink failed: %v", symErr)
	}
	if _, err := safeshell.ConfinePath(ws, filepath.Join("escape_link", "pwn.bin")); err == nil {
		t.Errorf("ConfinePath(symlink escape) expected error, got nil")
	}
}
