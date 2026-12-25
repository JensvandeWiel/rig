package core

import (
	"slices"
	"strings"
)

// _context is how many unchanged lines a diff shows around a change.
const _context = 2

type diffLine struct {
	mark byte
	text string
}

// Diff returns the changed lines between before and after, with a little
// context, or "" when they are the same.
func Diff(name, before, after string) string {
	if before == after {
		return ""
	}
	lines := diffLines(splitLines(before), splitLines(after))
	show := make([]bool, len(lines))
	for i, line := range lines {
		if line.mark == ' ' {
			continue
		}
		for j := max(0, i-_context); j < min(len(lines), i+_context+1); j++ {
			show[j] = true
		}
	}
	var b strings.Builder
	b.WriteString("--- " + name + "\n")
	skipped := false
	for i, line := range lines {
		if !show[i] {
			skipped = true
			continue
		}
		if skipped {
			b.WriteString("...\n")
			skipped = false
		}
		b.WriteByte(line.mark)
		b.WriteString(line.text + "\n")
	}
	return b.String()
}

func splitLines(s string) []string {
	if s == "" {
		return []string{}
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// diffLines marks every line as kept, removed or added, using a longest common
// subsequence. Project files are small, so the quadratic table is fine.
func diffLines(before, after []string) []diffLine {
	common := make([][]int, len(before)+1)
	for i := range common {
		common[i] = make([]int, len(after)+1)
	}
	for i := range slices.Backward(before) {
		for j := len(after) - 1; j >= 0; j-- {
			if before[i] == after[j] {
				common[i][j] = common[i+1][j+1] + 1
				continue
			}
			common[i][j] = max(common[i+1][j], common[i][j+1])
		}
	}
	var out []diffLine
	i, j := 0, 0
	for i < len(before) || j < len(after) {
		switch {
		case i < len(before) && j < len(after) && before[i] == after[j]:
			out = append(out, diffLine{mark: ' ', text: before[i]})
			i, j = i+1, j+1
		case i < len(before) && (j == len(after) || common[i+1][j] >= common[i][j+1]):
			out = append(out, diffLine{mark: '-', text: before[i]})
			i++
		default:
			out = append(out, diffLine{mark: '+', text: after[j]})
			j++
		}
	}
	return out
}
