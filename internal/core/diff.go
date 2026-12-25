package core

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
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
		b.WriteString(visible(line.text) + "\n")
	}
	return b.String()
}

// visible writes out every character a terminal would not show as itself, such
// as a carriage return or a change of writing direction. A file must not be
// able to hide any of its content from the human who reads it.
func visible(line string) string {
	var b strings.Builder
	for len(line) > 0 {
		r, size := utf8.DecodeRuneInString(line)
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, line[0])
		case r == '\t' || unicode.IsPrint(r):
			b.WriteRune(r)
		default:
			fmt.Fprintf(&b, `\u{%04x}`, r)
		}
		line = line[size:]
	}
	return b.String()
}

func splitLines(s string) []string {
	if s == "" {
		return []string{}
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// _maxTable bounds the table of the comparison, which grows with the product of
// the two lengths.
const _maxTable = 4 << 20

// diffLines marks every line as kept, removed or added. Files that are too
// large to compare are shown as all removed and all added: nothing is left out.
func diffLines(before, after []string) []diffLine {
	if (len(before)+1)*(len(after)+1) > _maxTable {
		out := make([]diffLine, 0, len(before)+len(after))
		for _, line := range before {
			out = append(out, diffLine{mark: '-', text: line})
		}
		for _, line := range after {
			out = append(out, diffLine{mark: '+', text: line})
		}
		return out
	}
	return compareLines(before, after)
}

// compareLines uses a longest common subsequence.
func compareLines(before, after []string) []diffLine {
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
