package styleguide

import (
	"fmt"
	"strings"
)

type diffKind uint8

const (
	diffEqual diffKind = iota
	diffDelete
	diffInsert
)

type diffOp struct {
	kind diffKind
	line string
	oldN int // 1-based line number in oldText (0 for insert)
	newN int // 1-based line number in newText (0 for delete)
}

func splitDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	trimmed := strings.TrimSuffix(s, "\n")
	if trimmed == "" {
		return []string{""}
	}
	return strings.Split(trimmed, "\n")
}

func computeDiffOps(oldLines, newLines []string) []diffOp {
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(oldLines)-prefix && suffix < len(newLines)-prefix &&
		oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}

	var ops []diffOp
	for i := range prefix {
		ops = append(ops, diffOp{kind: diffEqual, line: oldLines[i], oldN: i + 1, newN: i + 1})
	}

	midA := oldLines[prefix : len(oldLines)-suffix]
	midB := newLines[prefix : len(newLines)-suffix]
	ops = append(ops, lcsMidOps(midA, midB, prefix)...)

	oldStart := len(oldLines) - suffix
	newStart := len(newLines) - suffix
	for i := range suffix {
		ops = append(ops, diffOp{
			kind: diffEqual,
			line: oldLines[oldStart+i],
			oldN: oldStart + i + 1,
			newN: newStart + i + 1,
		})
	}
	return ops
}

func lcsMidOps(a, b []string, baseOffset int) []diffOp {
	m, n := len(a), len(b)
	if m == 0 && n == 0 {
		return nil
	}
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			switch {
			case a[i] == b[j]:
				dp[i][j] = dp[i+1][j+1] + 1
			case dp[i+1][j] >= dp[i][j+1]:
				dp[i][j] = dp[i+1][j]
			default:
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	var ops []diffOp
	i, j := 0, 0
	for i < m || j < n {
		switch {
		case i < m && j < n && a[i] == b[j]:
			ops = append(ops, diffOp{kind: diffEqual, line: a[i], oldN: baseOffset + i + 1, newN: baseOffset + j + 1})
			i++
			j++
		case i < m && (j == n || dp[i+1][j] >= dp[i][j+1]):
			ops = append(ops, diffOp{kind: diffDelete, line: a[i], oldN: baseOffset + i + 1})
			i++
		default:
			ops = append(ops, diffOp{kind: diffInsert, line: b[j], newN: baseOffset + j + 1})
			j++
		}
	}
	return ops
}

type hunkRange struct {
	start int
	end   int
}

func buildHunks(ops []diffOp, ctx int) []hunkRange {
	var hunks []hunkRange
	for i, op := range ops {
		if op.kind == diffEqual {
			continue
		}
		lo := max(0, i-ctx)
		hi := min(len(ops), i+ctx+1)
		if len(hunks) > 0 && lo <= hunks[len(hunks)-1].end {
			hunks[len(hunks)-1].end = hi
		} else {
			hunks = append(hunks, hunkRange{start: lo, end: hi})
		}
	}
	return hunks
}

func formatHunkHeader(slice []diffOp) string {
	oldStart, oldCount := 0, 0
	newStart, newCount := 0, 0
	for _, op := range slice {
		if op.kind != diffInsert {
			if oldStart == 0 {
				oldStart = op.oldN
			}
			oldCount++
		}
		if op.kind != diffDelete {
			if newStart == 0 {
				newStart = op.newN
			}
			newCount++
		}
	}
	return fmt.Sprintf("@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount)
}

// UnifiedDiff returns a unified diff between oldText and newText for path, or "" if identical.
func UnifiedDiff(path, oldText, newText string) string {
	if oldText == newText {
		return ""
	}
	ops := computeDiffOps(splitDiffLines(oldText), splitDiffLines(newText))
	hunks := buildHunks(ops, 3)
	if len(hunks) == 0 {
		return ""
	}
	cleanPath := strings.TrimPrefix(path, "/")
	var b strings.Builder
	fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n", cleanPath, cleanPath)
	for _, h := range hunks {
		slice := ops[h.start:h.end]
		b.WriteString(formatHunkHeader(slice))
		for _, op := range slice {
			switch op.kind {
			case diffEqual:
				b.WriteByte(' ')
			case diffDelete:
				b.WriteByte('-')
			case diffInsert:
				b.WriteByte('+')
			}
			b.WriteString(op.line)
			b.WriteByte('\n')
		}
	}
	return b.String()
}
