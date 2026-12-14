package prompts

import "strings"

// Line is one line of a diff.
type Line struct {
	// Op is "same", "add" (only in the newer text) or "del" (only in the
	// older one).
	Op   string `json:"op"`
	Text string `json:"text"`
}

// maxDiffLines bounds the quadratic table; longer texts are compared as
// one block removed and one added.
const maxDiffLines = 5000

// Diff compares two texts line by line (longest common subsequence).
func Diff(from, to string) []Line {
	a, b := split(from), split(to)
	if len(a)*len(b) > maxDiffLines*maxDiffLines/4 {
		out := make([]Line, 0, len(a)+len(b))
		for _, l := range a {
			out = append(out, Line{"del", l})
		}
		for _, l := range b {
			out = append(out, Line{"add", l})
		}
		return out
	}
	// lcs[i][j] is the length of the common subsequence of a[i:] and b[j:].
	lcs := make([][]int, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out []Line
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			out = append(out, Line{"same", a[i]})
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			out = append(out, Line{"del", a[i]})
			i++
		default:
			out = append(out, Line{"add", b[j]})
			j++
		}
	}
	for ; i < len(a); i++ {
		out = append(out, Line{"del", a[i]})
	}
	for ; j < len(b); j++ {
		out = append(out, Line{"add", b[j]})
	}
	return out
}

func split(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}
