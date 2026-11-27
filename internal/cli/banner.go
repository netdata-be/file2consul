package cli

import (
	"strings"
	"unicode/utf8"
)

// Banner returns a box of '#' characters with a title line and one
// "name : value" row per entry. All lines have the same length, the
// colons of the rows are aligned and the right border "##" lines up:
//
//	#### File2consul prefix: app/  ##
//	# env  : uat                   ##
//	# path : customers/acme         ##
//	################################
func Banner(title string, rows [][2]string) []string {
	nameWidth := 0
	for _, r := range rows {
		nameWidth = max(nameWidth, utf8.RuneCountInString(r[0]))
	}
	content := []string{"#### " + title}
	for _, r := range rows {
		content = append(content, "# "+pad(r[0], nameWidth)+" : "+r[1])
	}
	width := 0
	for _, c := range content {
		width = max(width, utf8.RuneCountInString(c))
	}
	lines := make([]string, 0, len(content)+1)
	for _, c := range content {
		lines = append(lines, pad(c, width)+"  ##")
	}
	return append(lines, strings.Repeat("#", width+4))
}

func pad(s string, width int) string {
	return s + strings.Repeat(" ", max(width-utf8.RuneCountInString(s), 0))
}
