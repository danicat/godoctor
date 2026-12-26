package smartedit

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const mainFunc = "func main() {}"

var findBestMatchTests = []struct {
	name        string
	content     string
	search      string
	expectMatch bool
	minScore    float64
}{
	{
		name:        "Exact Match",
		content:     "func main() {\n\tfmt.Println(\"Hello\")\n}",
		search:      "fmt.Println(\"Hello\")",
		expectMatch: true,
		minScore:    1.0,
	},
	{
		name:        "Whitespace Normalization (Tabs vs Spaces)",
		content:     "func main() {\tfmt.Println(\"Hello\")\n}",
		search:      "func main() { fmt.Println(\"Hello\") }",
		expectMatch: true,
		minScore:    1.0,
	},
	{
		name:        "Typo (1 char)",
		content:     "func main() {\n\tfmt.Println(\"Hello\")\n}",
		search:      "fmt.Prontln(\"Hello\")",
		expectMatch: true,
		minScore:    0.8,
	},
	{
		name:        "Long Block with Typo (Seeding)",
		content:     "func long() {\n\tline1()\n\tline2()\n\tline3()\n\tline4()\n}",
		search:      "func long() { line1() line2() line3-typo() line4() }",
		expectMatch: true,
		minScore:    0.85,
	},
	{
		name:        "Short String (< 16 chars)",
		content:     "var x = 10",
		search:      "var x = 10",
		expectMatch: true,
		minScore:    1.0,
	},
	{
		name:        "No Match (Garbage)",
		content:     mainFunc,
		search:      "completely different string",
		expectMatch: false,
	},
	{
		name:        "Empty File",
		content:     "",
		search:      "func main()",
		expectMatch: false,
	},
	{
		name:        "Search Larger Than File",
		content:     "short",
		search:      "longer search string",
		expectMatch: false,
	},
	{
		name:        "Unicode Support",
		content:     "func main() { fmt.Println(\"こんにちは\") }",
		search:      "fmt.Println(\"こんにちは\")",
		expectMatch: true,
		minScore:    1.0,
	},
	{
		name:        "Unicode Fuzzy Typo (Japanese)",
		content:     "func greet() { fmt.Println(\"こんにちは世界\") }",
		search:      "fmt.Println(\"こんには世界\")", // 1 missing rune
		expectMatch: true,
		minScore:    0.85,
	},
	{
		name:        "Unicode Fuzzy Typo (Cyrillic)",
		content:     "func greet() { return \"Привет мир\" }",
		search:      "return \"Привед мир\"", // 1 typo in Cyrillic
		expectMatch: true,
		minScore:    0.9,
	},
	{
		name:        "Unicode Emoji Fuzzy Typo",
		content:     "const rocket = \"🚀 launch sequence\"",
		search:      "rocket = \"🚀 luanch sequence\"",
		expectMatch: true,
		minScore:    0.9,
	},
	{
		name:        "Short Expression with Typo (< 4 chars)",
		content:     "x = 10\ni++\ny = 20",
		search:      "i+-", // 3 chars with 1 typo
		expectMatch: true,
		minScore:    0.6,
	},
	{
		name:        "Typos at Start",
		content:     "func main() { body }",
		search:      "fync main() { body }", // typo in first seed
		expectMatch: true,
		minScore:    0.9,
	},
	{
		name:        "Typos at End",
		content:     "func main() { body }",
		search:      "func main() { budy }", // typo in last seed
		expectMatch: true,
		minScore:    0.9,
	},
	{
		name:        "Partial Match (Substring)",
		content:     "prefix func target() {} suffix",
		search:      "func target() {}",
		expectMatch: true,
		minScore:    1.0,
	},
	{
		name:        "Empty and Whitespace-Only Search",
		content:     "func main() {}",
		search:      "   \n\t ",
		expectMatch: false,
	},
	{
		name:        "Whitespace-Only Content",
		content:     "   \n\t ",
		search:      "func main()",
		expectMatch: false,
	},
	{
		name:        "Medium Search 4-7 Chars with Typo",
		content:     "alpha\nbeta12\ngamma",
		search:      "beta13",
		expectMatch: true,
		minScore:    0.8,
	},
	{
		name:        "Medium Search 8-15 Chars with Tail Seed Only",
		content:     "prefix\nabcdefghijk\nsuffix",
		search:      "aXcdXfghijk", // len=11 (seedLen=4, step=2, tailOffset=7): only tail seed 'hijk' matches
		expectMatch: true,
		minScore:    0.8,
	},
	{
		name:        "Long Search >= 64 Chars with Typo",
		content:     "package p\nfunc longFunctionNameWithManyParameters(alpha, beta, gamma, delta int) error {\n\treturn nil\n}\n",
		search:      "func longFunctionNameWithManyParameterz(alpha, beta, gamma, delta int) error { return nil }",
		expectMatch: true,
		minScore:    0.95,
	},
	{
		name:        "Brute-Force Fallback When No Seeds Match (Short Search)",
		content:     "xxxx\na1b2c3\nyyyy",
		search:      "axbxcx", // len=6 (seedLen=2): no 2-rune seed appears in content, triggers brute-force fallback
		expectMatch: true,
		minScore:    0.5,
	},
}

func TestFindBestMatch(t *testing.T) {
	for _, tt := range findBestMatchTests {
		t.Run(tt.name, func(t *testing.T) {
			start, end, score := findBestMatch(tt.content, tt.search)

			if !tt.expectMatch {
				if score > 0.6 {
					t.Errorf("expected no match, got score %.2f at %d-%d", score, start, end)
				}
				return
			}

			if score < tt.minScore {
				t.Errorf("score %.2f < minScore %.2f. Bounds: %d-%d", score, tt.minScore, start, end)
			}

			if start > end {
				t.Errorf("invalid bounds start > end: %d-%d", start, end)
			}

			if start < 0 || end > len(tt.content) {
				t.Errorf("bounds out of range: %d-%d (content len: %d)", start, end, len(tt.content))
			}

			// Validate UTF-8 slice boundary
			matchedSlice := tt.content[start:end]
			if !utf8.ValidString(matchedSlice) {
				t.Errorf("matched slice %q is not valid UTF-8", matchedSlice)
			}
		})
	}
}

func TestFindBestMatch_UTF8_Boundary(t *testing.T) {
	// Search target ends with multi-byte rune 'は'
	content := "prefix こんにちは suffix"
	search := "こんにちは"

	start, end, score := findBestMatch(content, search)
	if score != 1.0 {
		t.Fatalf("expected 1.0 score, got %f", score)
	}

	got := content[start:end]
	if got != "こんにちは" {
		t.Errorf("expected %q, got %q (bytes: %d..%d)", "こんにちは", got, start, end)
	}
	if !utf8.ValidString(got) {
		t.Errorf("expected valid UTF-8 slice, got invalid: %x", got)
	}
}

func TestFindBestMatch_ExactBoundsAndFallbacks(t *testing.T) {
	// Empty search and whitespace-only content must return exact zeros.
	if s, e, score := findBestMatch("func main() {}", " \t\n "); s != 0 || e != 0 || score != 0 {
		t.Errorf("whitespace search = (%d, %d, %f), want (0, 0, 0)", s, e, score)
	}
	if s, e, score := findBestMatch(" \t\n ", "abc"); s != 0 || e != 0 || score != 0 {
		t.Errorf("whitespace content = (%d, %d, %f), want (0, 0, 0)", s, e, score)
	}

	// Search longer than content returns full content span with similarity score.
	content := "short"
	if s, e, score := findBestMatch(content, "short_longer"); s != 0 || e != len(content) || score <= 0 || score >= 1.0 {
		t.Errorf("search > content = (%d, %d, %f), want (0, %d, 0<score<1)", s, e, score, len(content))
	}

	// Brute-force fallback on short search returns exact matched substring.
	bfContent := "0000\na1b2c3\n9999"
	s, e, score := findBestMatch(bfContent, "axbxcx")
	if bfContent[s:e] != "a1b2c3" || score < 0.49 {
		t.Errorf("brute-force match = %q (score %f), want %q", bfContent[s:e], score, "a1b2c3")
	}

	// Large content (>256 non-whitespace runes) with long search (>8 runes) and no matching seeds returns (0,0,0).
	large := strings.Repeat("abcdefghij", 30)
	if s, e, score := findBestMatch(large, "zzzzzzzzzz"); s != 0 || e != 0 || score != 0 {
		t.Errorf("no-seed large content = (%d, %d, %f), want (0, 0, 0)", s, e, score)
	}
}

func TestFindBestMatch_InvalidUTF8(t *testing.T) {
	tests := []struct {
		name      string
		content   string
		search    string
		wantStart int
		wantEnd   int
		wantSlice string
		minScore  float64
	}{
		{
			name:      "Single invalid byte exact match",
			content:   "\xff",
			search:    "\xff",
			wantStart: 0,
			wantEnd:   1,
			wantSlice: "\xff",
			minScore:  1.0,
		},
		{
			name:      "Trailing invalid byte exact match",
			content:   "foo\xff",
			search:    "foo\xff",
			wantStart: 0,
			wantEnd:   4,
			wantSlice: "foo\xff",
			minScore:  1.0,
		},
		{
			name:      "Non-trailing invalid byte exact match",
			content:   "a\xffbcdef",
			search:    "a\xff",
			wantStart: 0,
			wantEnd:   2,
			wantSlice: "a\xff",
			minScore:  1.0,
		},
		{
			name:      "Fuzzy match ending on invalid byte",
			content:   "abc\xff",
			search:    "abX\xff",
			wantStart: 0,
			wantEnd:   4,
			wantSlice: "abc\xff",
			minScore:  0.5,
		},
		{
			name:      "Valid U+FFFD replacement char keeps 3-byte width",
			content:   "a\xef\xbf\xbdb",
			search:    "a\xef\xbf\xbd",
			wantStart: 0,
			wantEnd:   4,
			wantSlice: "a\xef\xbf\xbd",
			minScore:  1.0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start, end, score := findBestMatch(tt.content, tt.search)
			if score < tt.minScore {
				t.Errorf("score = %f, want >= %f", score, tt.minScore)
			}
			if start != tt.wantStart || end != tt.wantEnd {
				t.Errorf("bounds = (%d, %d), want (%d, %d) (content len %d)", start, end, tt.wantStart, tt.wantEnd, len(tt.content))
			}
			if end > len(tt.content) {
				t.Fatalf("end %d out of bounds for content len %d", end, len(tt.content))
			}
			if got := tt.content[start:end]; got != tt.wantSlice {
				t.Errorf("slice = %x, want %x", got, tt.wantSlice)
			}
		})
	}

	got, errRes := applySingleMemoryEdit(context.Background(), FileEdit{
		Filename:   "/tmp/test.txt",
		OldContent: "\xff",
		NewContent: "ok",
	}, "\xff", 0.95)
	if errRes != nil {
		t.Fatalf("unexpected error result: %v", errRes)
	}
	if got != "ok" {
		t.Errorf("applySingleMemoryEdit got %q, want %q", got, "ok")
	}
}

func TestFindBestMatch_BoundedFuzzyComplexity(t *testing.T) {
	content := strings.Repeat("a", 50000)
	search := strings.Repeat("a", 4999) + "b"

	start := time.Now()
	s, e, score := findBestMatch(content, search)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("findBestMatch took %v for oversized repetitive search, want < 1s", elapsed)
	}
	if s != 0 || e != 0 || score != 0 {
		t.Errorf("oversized fuzzy search = (%d, %d, %f), want (0, 0, 0)", s, e, score)
	}

	searchNearLimit := strings.Repeat("a", maxFuzzySearchLen-1) + "b"
	start = time.Now()
	s, e, score = findBestMatch(content, searchNearLimit)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("findBestMatch took %v for near-limit repetitive search, want < 2s (got %d,%d,%f)", elapsed, s, e, score)
	}

	start = time.Now()
	s, e, score = findBestMatch(strings.Repeat("a", maxFuzzySearchLen+10), strings.Repeat("a", maxFuzzySearchLen+20))
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("findBestMatch took %v for oversized search > content, want < 1s", elapsed)
	}
	if s != 0 || e != 0 || score != 0 {
		t.Errorf("oversized search > content = (%d, %d, %f), want (0, 0, 0)", s, e, score)
	}

	exactLong := strings.Repeat("funcItem", 400)
	s, e, score = findBestMatch("prefix\n"+exactLong+"\nsuffix", exactLong)
	if score != 1.0 || ("prefix\n" + exactLong + "\nsuffix")[s:e] != exactLong {
		t.Errorf("exact long match failed: (%d, %d, %f)", s, e, score)
	}
}

func TestEvaluateCandidates_TopKRankingAndCancellation(t *testing.T) {
	buf := []rune(strings.Repeat("x", 6000))
	target := "funcTargetMatchHere"
	copy(buf[5000:], []rune(target))

	candidates := make(map[int]int, 500)
	for i := range 500 {
		candidates[i] = 1
	}
	candidates[5000] = 10

	score, startIdx, endIdx := evaluateCandidates(buf, target, len([]rune(target)), candidates)
	if score != 1.0 || startIdx != 5000 || endIdx != 5000+len([]rune(target)) {
		t.Errorf("evaluateCandidates = (%f, %d, %d), want (1.0, 5000, %d)", score, startIdx, endIdx, 5000+len([]rune(target)))
	}

	if sc, st, en := evaluateCandidates(buf, strings.Repeat("a", maxFuzzySearchLen+1), maxFuzzySearchLen+1, candidates); sc != 0 || st != 0 || en != 0 {
		t.Errorf("oversized evaluateCandidates = (%f, %d, %d), want (0, 0, 0)", sc, st, en)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if sc, st, en := evaluateCandidatesContext(ctx, buf, target, len([]rune(target)), candidates); sc != 0 || st != 0 || en != 0 {
		t.Errorf("canceled evaluateCandidatesContext = (%f, %d, %d), want (0, 0, 0)", sc, st, en)
	}
}

func BenchmarkFindBestMatch_Exact(b *testing.B) {
	content := "package main\n\nfunc ProcessData(items []Item) error {\n\tfor _, item := range items {\n\t\titem.Process()\n\t}\n\treturn nil\n}\n"
	search := "for _, item := range items {\n\titem.Process()\n}"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		findBestMatch(content, search)
	}
}

func BenchmarkFindBestMatch_Fuzzy(b *testing.B) {
	content := "package main\n\nfunc ProcessData(items []Item) error {\n\tfor _, item := range items {\n\t\titem.ExecuteActions()\n\t}\n\treturn nil\n}\n"
	search := "for _, item := range items {\n\titem.ExecuteAction()\n}"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		findBestMatch(content, search)
	}
}
