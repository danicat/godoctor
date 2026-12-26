package smartedit

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/danicat/godoctor/internal/text"
)

const (
	// maxCandidates caps how many candidate windows undergo Levenshtein scoring.
	maxCandidates = 64

	// maxFuzzySearchLen caps the normalized search length (in runes) for O(M^2) fuzzy matching.
	// Exact whitespace-insensitive matches bypass this limit because strings.Cut is linear.
	maxFuzzySearchLen = 2048

	// maxFuzzyWorkBudget caps the approximate total DP cell evaluations per evaluateCandidatesContext call.
	maxFuzzyWorkBudget = 16 * 1024 * 1024

	// maxSeeds caps the number of seed offsets scanned in collectCandidates.
	maxSeeds = 64

	// maxHitsPerSeed caps occurrences recorded per seed in collectCandidates.
	maxHitsPerSeed = 256
)

// findBestMatch locates the best match for 'search' within 'content' ignoring whitespace and newlines.
// It returns the start and end byte offsets in the original content and a similarity score (0-1).
func findBestMatch(content, search string) (int, int, float64) {
	return findBestMatchContext(context.Background(), content, search)
}

// findBestMatchContext locates the best match for 'search' within 'content' ignoring whitespace and newlines,
// respecting context cancellation during fuzzy evaluation.
func findBestMatchContext(ctx context.Context, content, search string) (int, int, float64) {
	if ctx.Err() != nil {
		return 0, 0, 0
	}

	normSearch := text.Normalize(search)
	if normSearch == "" {
		return 0, 0, 0
	}

	type charMap struct {
		char   rune
		offset int
		size   int
	}
	var mapped []charMap
	for offset := 0; offset < len(content); {
		char, size := utf8.DecodeRuneInString(content[offset:])
		if !text.IsWhitespace(char) {
			mapped = append(mapped, charMap{char, offset, size})
		}
		offset += size
	}
	if len(mapped) == 0 {
		return 0, 0, 0
	}

	normContentRunes := make([]rune, len(mapped))
	for i, cm := range mapped {
		normContentRunes[i] = cm.char
	}
	normContent := string(normContentRunes)

	if before, _, ok := strings.Cut(normContent, normSearch); ok {
		runeIdx := utf8.RuneCountInString(before)
		searchRuneCount := utf8.RuneCountInString(normSearch)
		start := mapped[runeIdx].offset
		lastMapped := mapped[runeIdx+searchRuneCount-1]
		end := lastMapped.offset + lastMapped.size
		return start, end, 1.0
	}

	searchRunes := []rune(normSearch)
	searchLen := len(searchRunes)
	contentLen := len(normContentRunes)

	if searchLen > contentLen {
		if searchLen > maxFuzzySearchLen || contentLen > maxFuzzySearchLen {
			return 0, 0, 0
		}
		score := text.Similarity(normSearch, normContent)
		return 0, len(content), score
	}

	if searchLen > maxFuzzySearchLen {
		return 0, 0, 0
	}

	candidates := collectCandidates(normContent, normContentRunes, searchRunes, searchLen)
	bestScore, bestStartIdx, bestEndIdx := evaluateCandidatesContext(
		ctx, normContentRunes, normSearch, searchLen, candidates,
	)

	if bestScore > 0 {
		start := mapped[bestStartIdx].offset
		lastMapped := mapped[bestEndIdx-1]
		end := lastMapped.offset + lastMapped.size
		return start, end, bestScore
	}

	return 0, 0, 0
}

func computeSeedAndStep(searchLen int) (int, int) {
	switch {
	case searchLen < 4:
		return 1, 1
	case searchLen < 8:
		return 2, 1
	case searchLen < 16:
		return 4, 2
	case searchLen < 64:
		return 8, 4
	default:
		return 16, 8
	}
}

func buildByteToRuneMap(normContent string) []int {
	byteToNormRune := make([]int, len(normContent)+1)
	runeIdx := 0
	for byteOffset := range normContent {
		byteToNormRune[byteOffset] = runeIdx
		runeIdx++
	}
	byteToNormRune[len(normContent)] = runeIdx
	return byteToNormRune
}

func collectCandidates(normContent string, normContentRunes, searchRunes []rune, searchLen int) map[int]int {
	seedLen, step := computeSeedAndStep(searchLen)
	byteToNormRune := buildByteToRuneMap(normContent)
	candidates := make(map[int]int)

	checkSeed := func(offset int) {
		seed := string(searchRunes[offset : offset+seedLen])
		startSearch := 0
		hits := 0
		for hits < maxHitsPerSeed {
			idx := strings.Index(normContent[startSearch:], seed)
			if idx == -1 {
				break
			}
			realIdx := startSearch + idx
			runePos := byteToNormRune[realIdx]
			projectedStart := runePos - offset
			if projectedStart >= 0 && projectedStart <= len(normContentRunes)-searchLen {
				candidates[projectedStart]++
				hits++
			}
			startSearch = realIdx + 1
			if startSearch >= len(normContent) {
				break
			}
		}
	}

	seedStep := step
	if searchLen > seedLen {
		if totalSeeds := (searchLen-seedLen)/step + 1; totalSeeds > maxSeeds {
			seedStep = max(step, (searchLen-seedLen)/(maxSeeds-1))
		}
	}
	for i := 0; i <= searchLen-seedLen; i += seedStep {
		checkSeed(i)
	}

	if searchLen >= seedLen {
		tailOffset := searchLen - seedLen
		if tailOffset%seedStep != 0 {
			checkSeed(tailOffset)
		}
	}

	// Fallback for short searches or small files if no seeds matched
	if len(candidates) == 0 && (searchLen <= 8 || len(normContentRunes) <= 256) {
		for i := 0; i <= len(normContentRunes)-searchLen; i++ {
			candidates[i] = 1
		}
	}

	return candidates
}

func evaluateCandidates(
	normContentRunes []rune,
	normSearch string,
	searchLen int,
	candidates map[int]int,
) (float64, int, int) {
	return evaluateCandidatesContext(context.Background(), normContentRunes, normSearch, searchLen, candidates)
}

func evaluateCandidatesContext(
	ctx context.Context,
	normContentRunes []rune,
	normSearch string,
	searchLen int,
	candidates map[int]int,
) (float64, int, int) {
	if ctx.Err() != nil || len(candidates) == 0 || searchLen <= 0 || searchLen > maxFuzzySearchLen {
		return 0, 0, 0
	}

	type scoredCandidate struct {
		startIdx int
		hits     int
	}
	ranked := make([]scoredCandidate, 0, len(candidates))
	for startIdx, hits := range candidates {
		if startIdx < 0 || startIdx >= len(normContentRunes) {
			continue
		}
		ranked = append(ranked, scoredCandidate{startIdx: startIdx, hits: hits})
	}
	if len(ranked) == 0 {
		return 0, 0, 0
	}

	slices.SortFunc(ranked, func(a, b scoredCandidate) int {
		if c := cmp.Compare(b.hits, a.hits); c != 0 {
			return c
		}
		return cmp.Compare(a.startIdx, b.startIdx)
	})

	limit := min(len(ranked), maxCandidates)
	costPerCandidate := max(searchLen*searchLen, 1)
	budgetLimit := max(maxFuzzyWorkBudget/costPerCandidate, 1)
	if limit > budgetLimit {
		limit = budgetLimit
	}
	ranked = ranked[:limit]

	bestScore := 0.0
	bestStartIdx := 0
	bestEndIdx := 0

	for _, cand := range ranked {
		if ctx.Err() != nil {
			return 0, 0, 0
		}
		startIdx := cand.startIdx
		endIdx := min(startIdx+searchLen, len(normContentRunes))

		window := string(normContentRunes[startIdx:endIdx])
		score := text.Similarity(normSearch, window)

		if score > bestScore {
			bestScore = score
			bestStartIdx = startIdx
			bestEndIdx = endIdx
		}
	}
	return bestScore, bestStartIdx, bestEndIdx
}
