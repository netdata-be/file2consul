package diff

import (
	"cmp"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/netdata-be/file2consul/internal/values"
)

const (
	colRed     = "\x1b[31m"
	colGreen   = "\x1b[32m"
	colCyan    = "\x1b[36m"
	colDim     = "\x1b[2m"
	colRedHL   = "\x1b[38;5;15;48;5;88m" // white on dark red: removed words
	colGreenHL = "\x1b[38;5;15;48;5;28m" // white on dark green: added words
	colReset   = "\x1b[0m"
	colNotice  = "\x1b[30;43m" // black on yellow: notices such as dry run

	// DefaultContext is the number of unchanged lines shown around each
	// change; the rest is folded into "N unchanged context lines".
	DefaultContext = 0
)

// Printer prints old/new values of Consul keys as a line diff with
// word-level highlighting of what changed inside a line.
type Printer struct {
	Out     io.Writer
	Color   bool
	Context int
}

// NewPrinter returns a printer writing to w. With color false the
// changed words are marked as [-old-] and {+new+}.
func NewPrinter(w io.Writer, color bool) *Printer {
	return &Printer{Out: w, Color: color, Context: DefaultContext}
}

// maxPrunedLines caps how much of a pruned value is shown.
const maxPrunedLines = 50

// Removed prints a key that will be deleted from Consul, with a PRUNE
// label (red background) and its current content.
func (d *Printer) Removed(key string, val string, note string) {
	val, label := values.Describe(val)
	fmt.Fprintln(d.Out, d.hl(colRedHL, "[", "]", " PRUNE ")+" "+d.c(colRed, key)+"  "+note+shownAs(label))
	lines := splitLines(val)
	if val == "" {
		lines = nil
		fmt.Fprintln(d.Out, d.c(colDim, "      (empty value)"))
	}
	for i, l := range lines {
		if i == maxPrunedLines {
			fmt.Fprintln(d.Out, d.c(colDim, fmt.Sprintf("      ... %d more line(s) ...", len(lines)-i)))
			break
		}
		fmt.Fprintln(d.Out, d.c(colRed, "    - "+l))
	}
}

// Notice prints a line that must stand out (black on yellow).
func (d *Printer) Notice(s string) {
	fmt.Fprintln(d.Out, d.c(colNotice, s))
}

// PruneSummary prints the list of keys that will be deleted.
func (d *Printer) PruneSummary(keys []string, dryRun bool) {
	if len(keys) == 0 {
		return
	}
	verb := "will be deleted"
	if dryRun {
		verb = "would be deleted (dry run)"
	}
	fmt.Fprintln(d.Out, d.hl(colRedHL, "[", "]", fmt.Sprintf(" PRUNE: %d key(s) %s ", len(keys), verb)))
	for _, k := range keys {
		fmt.Fprintln(d.Out, d.c(colRed, "  - "+k))
	}
}

func (d *Printer) c(col string, s string) string {
	if !d.Color || s == "" {
		return s
	}
	return col + s + colReset
}

// Added prints a key that does not exist yet in Consul.
func (d *Printer) Added(key string, val string) {
	val, label := values.Describe(val)
	fmt.Fprintln(d.Out, d.c(colGreen, "+ "+key)+shownAs(label))
	for _, l := range splitLines(val) {
		fmt.Fprintln(d.Out, d.c(colGreen, "    + "+l))
	}
}

// renderedLine is one output line of a diff.
type renderedLine struct {
	kind byte // ' ', '-', '+'
	text string
}

// Changed prints a key whose value differs. Lines are diffed first; a
// removed line that resembles an added line is then diffed word by word
// and only the differing words are highlighted. Long unchanged stretches
// are folded so a small change in a big file stays readable.
//
// Certificates and base64 text are diffed in their readable form (see
// values.Describe), so e.g. only the changed expiry date shows up.
func (d *Printer) Changed(key string, oldVal string, newVal string, note string) {
	oldVal, oldLabel := values.Describe(oldVal)
	newVal, newLabel := values.Describe(newVal)
	fmt.Fprintln(d.Out, d.c(colCyan, "~ "+key)+"  "+note+shownAs(cmp.Or(newLabel, oldLabel)))
	ops := diffLines(splitLines(oldVal), splitLines(newVal))

	var out []renderedLine
	for i := 0; i < len(ops); {
		if ops[i].kind == ' ' {
			out = append(out, renderedLine{' ', ops[i].text})
			i++
			continue
		}
		// Collect a change block: consecutive removed and added lines.
		var dels, adds []string
		for ; i < len(ops) && ops[i].kind != ' '; i++ {
			if ops[i].kind == '-' {
				dels = append(dels, ops[i].text)
			} else {
				adds = append(adds, ops[i].text)
			}
		}
		out = append(out, d.renderBlock(dels, adds)...)
	}
	d.printFolded(out)
}

// printFolded prints the rendered lines, keeping only Context unchanged
// lines around each change.
func (d *Printer) printFolded(lines []renderedLine) {
	ctx := d.Context
	keep := make([]bool, len(lines))
	for i, l := range lines {
		if l.kind == ' ' {
			continue
		}
		for j := i - ctx; j <= i+ctx; j++ {
			if j >= 0 && j < len(lines) {
				keep[j] = true
			}
		}
	}
	for i := 0; i < len(lines); {
		if !keep[i] {
			n := 0
			for ; i < len(lines) && !keep[i]; i++ {
				n++
			}
			fmt.Fprintln(d.Out, "    "+unchangedText(n))
			continue
		}
		l := lines[i]
		switch l.kind {
		case '-':
			fmt.Fprintln(d.Out, d.c(colRed, "    - ")+l.text)
		case '+':
			fmt.Fprintln(d.Out, d.c(colGreen, "    + ")+l.text)
		default:
			fmt.Fprintln(d.Out, "      "+l.text)
		}
		i++
	}
}

// renderBlock pairs similar removed/added lines and word-diffs each pair.
// Unpaired lines are highlighted completely. Output keeps git order:
// all removed lines, then all added lines.
func (d *Printer) renderBlock(dels []string, adds []string) []renderedLine {
	pairOf := alignSimilar(dels, adds) // dels index -> adds index or -1
	addRendered := make([]string, len(adds))
	addPaired := make([]bool, len(adds))
	out := make([]renderedLine, 0, len(dels)+len(adds))

	for i, del := range dels {
		j := pairOf[i]
		if j < 0 {
			out = append(out, renderedLine{'-', d.hl(colRedHL, "[-", "-]", del)})
			continue
		}
		delText, addText := d.wordDiff(del, adds[j])
		out = append(out, renderedLine{'-', delText})
		addRendered[j] = addText
		addPaired[j] = true
	}
	for j, add := range adds {
		if addPaired[j] {
			out = append(out, renderedLine{'+', addRendered[j]})
		} else {
			out = append(out, renderedLine{'+', d.hl(colGreenHL, "{+", "+}", add)})
		}
	}
	return out
}

// hl highlights text: background colour on a terminal, git --word-diff
// style markers ([-removed-] / {+added+}) otherwise.
func (d *Printer) hl(col string, open string, close string, s string) string {
	if s == "" {
		return ""
	}
	if d.Color {
		return col + s + colReset
	}
	return open + s + close
}

// wordDiff returns the old and new line with differing words highlighted.
func (d *Printer) wordDiff(a string, b string) (string, string) {
	var sa, sb strings.Builder
	// Runs of changed / unchanged tokens are emitted as one span each.
	var pendA, pendB, same strings.Builder
	flushChanged := func() {
		sa.WriteString(d.hl(colRedHL, "[-", "-]", pendA.String()))
		sb.WriteString(d.hl(colGreenHL, "{+", "+}", pendB.String()))
		pendA.Reset()
		pendB.Reset()
	}
	flushSame := func() {
		sa.WriteString(d.c(colRed, same.String()))
		sb.WriteString(d.c(colGreen, same.String()))
		same.Reset()
	}
	for _, op := range diffLines(tokenize(a), tokenize(b)) {
		switch op.kind {
		case '-':
			flushSame()
			pendA.WriteString(op.text)
		case '+':
			flushSame()
			pendB.WriteString(op.text)
		default:
			flushChanged()
			same.WriteString(op.text)
		}
	}
	flushChanged()
	flushSame()
	return sa.String(), sb.String()
}

// tokenize splits a line into words (letters/digits/_), whitespace runs
// and single punctuation characters, so "70.27%" -> "70" "." "27" "%".
func tokenize(s string) []string {
	var toks []string
	class := func(r rune) int {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
			return 1
		case unicode.IsSpace(r):
			return 2
		}
		return 3
	}
	start := 0
	prev := 0
	for i, r := range s {
		cl := class(r)
		if i > start && (cl != prev || cl == 3) {
			toks = append(toks, s[start:i])
			start = i
		}
		prev = cl
	}
	if start < len(s) {
		toks = append(toks, s[start:])
	}
	return toks
}

// similarity is the fraction of characters two lines share (0..1),
// based on a word-level LCS.
func similarity(a string, b string) float64 {
	total := utf8.RuneCountInString(a) + utf8.RuneCountInString(b)
	if total == 0 {
		return 1
	}
	common := 0
	for _, op := range diffLines(tokenize(a), tokenize(b)) {
		if op.kind == ' ' {
			common += utf8.RuneCountInString(op.text)
		}
	}
	return 2 * float64(common) / float64(total)
}

// alignSimilar matches removed lines to added lines (keeping order) so
// that the total similarity is maximal; pairs below 50% are not matched.
func alignSimilar(dels []string, adds []string) []int {
	const minSim = 0.5
	n, m := len(dels), len(adds)
	pair := make([]int, n)
	for i := range pair {
		pair[i] = -1
	}
	if n == 0 || m == 0 {
		return pair
	}
	if n*m > 2500 { // huge rewrite: cheap positional pairing
		for i := 0; i < n && i < m; i++ {
			if similarity(dels[i], adds[i]) >= minSim {
				pair[i] = i
			}
		}
		return pair
	}
	sim := make([][]float64, n)
	for i := range sim {
		sim[i] = make([]float64, m)
		for j := range sim[i] {
			sim[i][j] = similarity(dels[i], adds[j])
		}
	}
	best := make([][]float64, n+1)
	for i := range best {
		best[i] = make([]float64, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			v := best[i+1][j]
			if best[i][j+1] > v {
				v = best[i][j+1]
			}
			if sim[i][j] >= minSim && sim[i][j]+best[i+1][j+1] > v {
				v = sim[i][j] + best[i+1][j+1]
			}
			best[i][j] = v
		}
	}
	for i, j := 0, 0; i < n && j < m; {
		switch {
		case sim[i][j] >= minSim && best[i][j] == sim[i][j]+best[i+1][j+1]:
			pair[i] = j
			i++
			j++
		case best[i][j] == best[i+1][j]:
			i++
		default:
			j++
		}
	}
	return pair
}

func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	// The "+" continuation syntax joins lines with tabs; show them as lines.
	if !strings.Contains(s, "\n") && strings.Contains(s, "\t") {
		return strings.Split(s, "\t")
	}
	return strings.Split(s, "\n")
}

type lineOp struct {
	kind byte // ' ', '-', '+'
	text string
}

// diffLines is an LCS diff over a sequence of strings (lines or words).
// Config values are small so O(n*m) is fine; very large inputs fall back
// to a full replace.
func diffLines(a []string, b []string) []lineOp {
	// Strip common prefix/suffix first: cheap and keeps the matrix small
	// when a big file has a small change.
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	ops := make([]lineOp, 0, len(a)+len(b))
	for _, t := range a[:pre] {
		ops = append(ops, lineOp{' ', t})
	}
	ops = append(ops, lcsDiff(a[pre:len(a)-suf], b[pre:len(b)-suf])...)
	for _, t := range a[len(a)-suf:] {
		ops = append(ops, lineOp{' ', t})
	}
	return ops
}

func lcsDiff(a []string, b []string) []lineOp {
	var ops []lineOp
	if len(a)*len(b) > 4_000_000 {
		for _, l := range a {
			ops = append(ops, lineOp{'-', l})
		}
		for _, l := range b {
			ops = append(ops, lineOp{'+', l})
		}
		return ops
	}
	n, m := len(a), len(b)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, lineOp{' ', a[i]})
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			ops = append(ops, lineOp{'-', a[i]})
			i++
		default:
			ops = append(ops, lineOp{'+', b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, lineOp{'-', a[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, lineOp{'+', b[j]})
	}
	return ops
}

func unchangedText(n int) string {
	if n == 1 {
		return "1 unchanged context line"
	}
	return fmt.Sprintf("%d unchanged context lines", n)
}

// shownAs returns the note added to a key header when its value is shown
// in a readable form instead of as is.
func shownAs(label string) string {
	if label == "" {
		return ""
	}
	return "  (shown as " + label + ")"
}
