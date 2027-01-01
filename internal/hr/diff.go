package hr

import (
	"fmt"
	"slices"
	"strings"
)

// diff 逐行比较两段文字，每处改动带 3 行上下文。片段都很短，不需要更快的算法。
func diff(before, after string) []string {
	a, b := splitLines(before), splitLines(after)
	common := make([][]int, len(a)+1) // common[i][j] 是 a[i:] 与 b[j:] 的最长公共行数
	for i := range common {
		common[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	type line struct {
		mark byte
		text string
		i, j int // 这一行之前已经走过的行数
	}
	var all []line
	for i, j := 0, 0; i < len(a) || j < len(b); {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			all = append(all, line{' ', a[i], i, j})
			i, j = i+1, j+1
		case j == len(b) || i < len(a) && common[i+1][j] >= common[i][j+1]:
			all = append(all, line{'-', a[i], i, j})
			i++
		default:
			all = append(all, line{'+', b[j], i, j})
			j++
		}
	}
	const context = 3
	var out []string
	for at := 0; at < len(all); {
		next := slices.IndexFunc(all[at:], func(l line) bool { return l.mark != ' ' })
		if next < 0 {
			break
		}
		first := at + next
		last := first // 最后一处改动。相隔不超过两段上下文的合在一起
		for k := first; k < len(all) && k <= last+2*context+1; k++ {
			if all[k].mark != ' ' {
				last = k
			}
		}
		start, end := max(at, first-context), min(len(all), last+context+1)
		old, now := 0, 0
		for _, l := range all[start:end] {
			if l.mark != '+' {
				old++
			}
			if l.mark != '-' {
				now++
			}
		}
		out = append(out, fmt.Sprintf("@@ -%s +%s @@", span(all[start].i, old), span(all[start].j, now)))
		for _, l := range all[start:end] {
			out = append(out, string(l.mark)+l.text)
		}
		at = end
	}
	return out
}

func span(start, n int) string {
	if n == 1 {
		return fmt.Sprint(start + 1)
	}
	if n > 0 {
		start++
	}
	return fmt.Sprintf("%d,%d", start, n)
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	return lines
}
