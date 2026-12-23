package text_test

import (
	"math"
	"strings"
	"testing"

	"github.com/danicat/godoctor/internal/text"
)

func TestLevenshtein(t *testing.T) {
	tests := []struct {
		s1, s2   string
		expected int
	}{
		{"kitten", "sitting", 3},
		{"hello", "hello", 0},
		{"", "", 0},
		{"", "abc", 3},
		{"abc", "", 3},
		{"a", "", 1},
		{"", "a", 1},
		{"gopher", "go", 4},
		{"go", "gopher", 4},
		{"こんにちは", "こんばんは", 2},
		{"🚀go", "🛸go", 1},
	}

	for _, tt := range tests {
		got := text.Levenshtein(tt.s1, tt.s2)
		if got != tt.expected {
			t.Errorf("Levenshtein(%q, %q) = %d; want %d", tt.s1, tt.s2, got, tt.expected)
		}
	}
}

func TestGetLineOffsets(t *testing.T) {
	content := "line 1\nline 2\nline 3\nline 4"

	tests := []struct {
		name        string
		startLine   int
		endLine     int
		wantSlice   string
		wantErr     bool
		errContains string
	}{
		{
			name:      "lines 1 to 2",
			startLine: 1,
			endLine:   2,
			wantSlice: "line 1\nline 2\n",
		},
		{
			name:      "middle range lines 2 to 3",
			startLine: 2,
			endLine:   3,
			wantSlice: "line 2\nline 3\n",
		},
		{
			name:      "single line start equals end",
			startLine: 2,
			endLine:   2,
			wantSlice: "line 2\n",
		},
		{
			name:      "last line to EOF",
			startLine: 4,
			endLine:   0,
			wantSlice: "line 4",
		},
		{
			name:      "zero start and end returns full content",
			startLine: 0,
			endLine:   0,
			wantSlice: content,
		},
		{
			name:      "negative end line reads to EOF",
			startLine: 2,
			endLine:   -1,
			wantSlice: "line 2\nline 3\nline 4",
		},
		{
			name:        "start line one past EOF errors",
			startLine:   5,
			endLine:     0,
			wantErr:     true,
			errContains: "beyond file length",
		},
		{
			name:        "start line well beyond EOF errors",
			startLine:   10,
			endLine:     0,
			wantErr:     true,
			errContains: "beyond file length",
		},
		{
			name:        "endLine less than startLine errors",
			startLine:   3,
			endLine:     1,
			wantErr:     true,
			errContains: "cannot be less than",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, e, err := text.GetLineOffsets(content, tt.startLine, tt.endLine)
			if (err != nil) != tt.wantErr {
				t.Fatalf("GetLineOffsets(%d, %d) err = %v, wantErr %v", tt.startLine, tt.endLine, err, tt.wantErr)
			}
			if tt.wantErr {
				if s != 0 || e != 0 {
					t.Errorf("GetLineOffsets(%d, %d) error offsets = (%d, %d), want (0, 0)", tt.startLine, tt.endLine, s, e)
				}
				if !strings.Contains(err.Error(), tt.errContains) {
					t.Errorf("GetLineOffsets(%d, %d) error = %q, want substring %q", tt.startLine, tt.endLine, err.Error(), tt.errContains)
				}
				return
			}
			if got := content[s:e]; got != tt.wantSlice {
				t.Errorf("GetLineOffsets(%d, %d) slice = %q (offsets %d..%d), want %q", tt.startLine, tt.endLine, got, s, e, tt.wantSlice)
			}
		})
	}
}

func TestGetLineFromOffset(t *testing.T) {
	content := "line 1\nline 2\nline 3"
	tests := []struct {
		offset int
		want   int
	}{
		{-1, 0},
		{0, 1},
		{6, 1},
		{7, 2},
		{len(content), 3},
		{len(content) + 1, 0},
	}
	for _, tt := range tests {
		if got := text.GetLineFromOffset(content, tt.offset); got != tt.want {
			t.Errorf("GetLineFromOffset(offset=%d) = %d, want %d", tt.offset, got, tt.want)
		}
	}
}

func TestGetSnippet(t *testing.T) {
	content := "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\nl11\nl12\nl13\nl14\nl15"

	// Out-of-bounds boundaries return empty string.
	if got := text.GetSnippet(content, 0); got != "" {
		t.Errorf("GetSnippet(0) = %q, want empty", got)
	}
	if got := text.GetSnippet(content, 16); got != "" {
		t.Errorf("GetSnippet(16) = %q, want empty", got)
	}

	// Middle line shows exact ±5 line window with arrow marker on target line.
	mid := text.GetSnippet(content, 8)
	wantMid := "  3 | l3\n  4 | l4\n  5 | l5\n  6 | l6\n  7 | l7\n-> 8 | l8\n  9 | l9\n  10 | l10\n  11 | l11\n  12 | l12\n  13 | l13\n"
	if mid != wantMid {
		t.Errorf("GetSnippet(8) =\n%q\nwant:\n%q", mid, wantMid)
	}

	// First line clamps start to 1.
	first := text.GetSnippet(content, 1)
	wantFirst := "-> 1 | l1\n  2 | l2\n  3 | l3\n  4 | l4\n  5 | l5\n  6 | l6\n"
	if first != wantFirst {
		t.Errorf("GetSnippet(1) =\n%q\nwant:\n%q", first, wantFirst)
	}

	// Last line clamps end to len(lines).
	last := text.GetSnippet(content, 15)
	wantLast := "  10 | l10\n  11 | l11\n  12 | l12\n  13 | l13\n  14 | l14\n-> 15 | l15\n"
	if last != wantLast {
		t.Errorf("GetSnippet(15) =\n%q\nwant:\n%q", last, wantLast)
	}
}

func TestNormalizeAndIsWhitespace(t *testing.T) {
	raw := "  hello \t world \n "
	norm := text.Normalize(raw)
	if norm != "helloworld" {
		t.Errorf("expected 'helloworld', got %q", norm)
	}

	// Non-breaking space and other unicode whitespace
	unicodeRaw := "foo\u00A0bar\u3000baz\u2002qux"
	unicodeNorm := text.Normalize(unicodeRaw)
	if unicodeNorm != "foobarbazqux" {
		t.Errorf("expected 'foobarbazqux', got %q", unicodeNorm)
	}

	if !text.IsWhitespace('\u00A0') {
		t.Error("expected non-breaking space (\\u00A0) to be whitespace")
	}
	if !text.IsWhitespace('\u3000') {
		t.Error("expected ideographic space (\\u3000) to be whitespace")
	}
	if text.IsWhitespace('a') {
		t.Error("expected 'a' not to be whitespace")
	}
}

func TestSimilarity(t *testing.T) {
	tests := []struct {
		s1, s2 string
		want   float64
	}{
		{"hello", "hello", 1.0},
		{"", "", 1.0},
		{"a", "b", 0.0},
		{"go", "gopher", 1.0 - 4.0/6.0},
		{"gopher", "go", 1.0 - 4.0/6.0},
		{"こんにちは", "こんにちは", 1.0},
		{"こんにちは", "こんばんは", 0.6},
	}
	for _, tt := range tests {
		got := text.Similarity(tt.s1, tt.s2)
		if math.Abs(got-tt.want) > 1e-9 {
			t.Errorf("Similarity(%q, %q) = %f, want %f", tt.s1, tt.s2, got, tt.want)
		}
	}
}

func BenchmarkLevenshtein(b *testing.B) {
	s1 := "func CalculateTotal(items []Item) (int, error)"
	s2 := "func CalculateTotals(items []Item) (int, error)"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		text.Levenshtein(s1, s2)
	}
}

func BenchmarkSimilarity(b *testing.B) {
	s1 := "func CalculateTotal(items []Item) (int, error)"
	s2 := "func CalculateTotals(items []Item) (int, error)"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		text.Similarity(s1, s2)
	}
}

func BenchmarkNormalize(b *testing.B) {
	raw := "   func   main()   {\n\tfmt.Println(\"hello\")\n}\n"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		text.Normalize(raw)
	}
}
