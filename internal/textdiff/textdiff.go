// Package textdiff computes line diffs with surrounding context. Callers
// normalise the input and format the result.
package textdiff

// Hunks groups changes to old and new with nearby context. Each line starts
// with a space for context, '-' for a deletion, or '+' for an addition.
//
// Matching the longest common subsequence preserves duplicate lines. A set
// comparison would miss a second copy of a line.
func Hunks(old, new []string) [][]string {
	return hunks(lcsOps(old, new))
}

type op struct {
	kind byte // ' ' context, '-' removed, '+' added
	text string
}

// lcsOps builds an edit script from the longest common subsequence of a and b.
func lcsOps(a, b []string) []op {
	// table[i][j] = length of the LCS of a[i:] and b[j:].
	table := make([][]int, len(a)+1)
	for i := range table {
		table[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				table[i][j] = table[i+1][j+1] + 1
				continue
			}
			table[i][j] = max(table[i+1][j], table[i][j+1])
		}
	}

	var ops []op
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			ops = append(ops, op{' ', a[i]})
			i, j = i+1, j+1
		case table[i+1][j] >= table[i][j+1]:
			ops = append(ops, op{'-', a[i]})
			i++
		default:
			ops = append(ops, op{'+', b[j]})
			j++
		}
	}
	for ; i < len(a); i++ {
		ops = append(ops, op{'-', a[i]})
	}
	for ; j < len(b); j++ {
		ops = append(ops, op{'+', b[j]})
	}
	return ops
}

// Include enough context to identify the YAML key above a line like `value:
// "3000"`.
const contextLines = 3

// hunks merges changes whose context overlaps or touches.
func hunks(ops []op) [][]string {
	keep := make([]bool, len(ops))
	for i, o := range ops {
		if o.kind == ' ' {
			continue
		}
		for j := max(0, i-contextLines); j < min(len(ops), i+contextLines+1); j++ {
			keep[j] = true
		}
	}

	var out [][]string
	var cur []string
	for i, o := range ops {
		if !keep[i] {
			if cur != nil {
				out, cur = append(out, cur), nil
			}
			continue
		}
		cur = append(cur, string(o.kind)+" "+o.text)
	}
	if cur != nil {
		out = append(out, cur)
	}
	return out
}
