package embeddings

import (
	"unicode"
	"unicode/utf8"
)

// SplitWindows is the byte-window splitter shared with retrieval evaluation.
// Callers that require UTF-8 boundaries use a window of at least four bytes.
func SplitWindows(body string, window, stride int) [][2]int {
	n := len(body)
	if n == 0 {
		return nil
	}
	if window <= 0 || n <= window {
		return [][2]int{{0, n}}
	}
	if stride <= 0 || stride > window {
		stride = window
	}
	spans := [][2]int{}
	start := 0
	for {
		end := start + window
		if end >= n {
			spans = append(spans, [2]int{start, n - start})
			break
		}
		end = BackToBoundary(body, start, end, window/5)
		spans = append(spans, [2]int{start, end - start})
		next := start + stride
		if next >= end {
			next = end
		}
		// Moving forward to a word start must not pass this window's end,
		// or the bytes between would belong to no passage.
		next = min(forwardToWordStart(body, next, stride/5), end)
		if next <= start {
			next = end
		}
		start = next
	}
	return spans
}

// BackToBoundary moves end back to just after whitespace within slack bytes,
// else to a rune start.
func BackToBoundary(body string, start, end, slack int) int {
	for i := end; i > end-slack && i > start+1; i-- {
		if r, _ := utf8.DecodeLastRuneInString(body[:i]); unicode.IsSpace(r) {
			return i
		}
	}
	for end > start+1 && !utf8.RuneStart(body[end]) {
		end--
	}
	return end
}

func forwardToWordStart(body string, at, slack int) int {
	for at < len(body) && !utf8.RuneStart(body[at]) {
		at++
	}
	for i := at; i < at+slack && i < len(body); {
		r, size := utf8.DecodeRuneInString(body[i:])
		if unicode.IsSpace(r) {
			return i + size
		}
		i += size
	}
	return at
}
