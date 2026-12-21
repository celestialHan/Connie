// Package textnorm implements NFC for persisted Connie names.
package textnorm

import "slices"

// NFC preserves Unicode 17 normalization across toolchains. The stream-safe
// form inserts joiners in long combining sequences, changing name hashes.
func NFC(s string) string {
	const (
		hangul   = 0xAC00
		leading  = 0x1100
		vowel    = 0x1161
		trailing = 0x11A7
		tCount   = 28
		vCount   = 21
		lCount   = 19
		sCount   = lCount * vCount * tCount
	)
	decomposed := make([]rune, 0, len(s))
	for _, r := range s {
		if offset := r - hangul; offset >= 0 && offset < sCount {
			decomposed = append(decomposed, leading+offset/(tCount*vCount), vowel+(offset/tCount)%vCount)
			if t := offset % tCount; t != 0 {
				decomposed = append(decomposed, trailing+t)
			}
		} else if d := canonicalDecomposition[r]; d != "" {
			decomposed = append(decomposed, []rune(d)...)
		} else {
			decomposed = append(decomposed, r)
		}
	}

	// Sort each run of nonstarters without crossing a starter or reordering equal classes.
	for start := 0; start < len(decomposed); {
		if canonicalCombiningClass[decomposed[start]] == 0 {
			start++
			continue
		}
		end := start + 1
		for end < len(decomposed) && canonicalCombiningClass[decomposed[end]] != 0 {
			end++
		}
		slices.SortStableFunc(decomposed[start:end], func(a, b rune) int {
			return int(canonicalCombiningClass[a]) - int(canonicalCombiningClass[b])
		})
		start = end
	}

	result := decomposed[:0]
	starter := -1
	var previous uint8
	for _, r := range decomposed {
		class := canonicalCombiningClass[r]
		if starter >= 0 && (previous == 0 || previous < class) {
			a := result[starter]
			composed := canonicalComposition[[2]rune{a, r}]
			switch {
			case a >= leading && a < leading+lCount && r >= vowel && r < vowel+vCount:
				composed = hangul + ((a-leading)*vCount+r-vowel)*tCount
			case a >= hangul && a < hangul+sCount && (a-hangul)%tCount == 0 && r > trailing && r < trailing+tCount:
				composed = a + r - trailing
			}
			if composed != 0 {
				result[starter] = composed
				continue
			}
		}
		if class == 0 {
			starter = len(result)
		}
		result = append(result, r)
		previous = class
	}
	return string(result)
}
