package clientreport

import (
	"image/color"
	"strings"
)

// span — частина тексту одного кольору.
type span struct {
	text string
	ink  color.NRGBA
}

type line []span

func plain(text string, ink color.NRGBA) []span { return []span{{text, ink}} }

// wrap переносить текст по словах так, щоб рядок не був ширшим за width. Слово, яке не
// вміщується саме, ділиться по символах; рядки після limit відрізаються з «…».
func (s textStyle) wrap(spans []span, width float64, limit int) []line {
	type glyph struct {
		char rune
		ink  color.NRGBA
	}
	var all []glyph
	for _, part := range spans {
		for _, char := range part.text {
			all = append(all, glyph{char, part.ink})
		}
	}
	text := func(from, to int) string {
		var b strings.Builder
		for _, g := range all[from:to] {
			b.WriteRune(g.char)
		}
		return b.String()
	}
	build := func(from, to int, tail string) line {
		var result line
		for _, g := range all[from:to] {
			if n := len(result); n > 0 && result[n-1].ink == g.ink {
				result[n-1].text += string(g.char)
			} else {
				result = append(result, span{string(g.char), g.ink})
			}
		}
		if tail != "" && len(result) > 0 {
			last := &result[len(result)-1]
			last.text = strings.TrimRight(last.text, " ,.:;") + tail
		}
		return result
	}
	var lines []line
	for start := 0; start < len(all); {
		for start < len(all) && all[start].char == ' ' {
			start++
		}
		if start == len(all) {
			break
		}
		end, space := start, -1
		for end < len(all) && s.width(text(start, end+1)) <= width {
			if all[end].char == ' ' {
				space = end
			}
			end++
		}
		if end < len(all) && all[end].char != ' ' && space > start {
			end = space
		}
		end = max(end, start+1)
		if limit > 0 && len(lines) == limit-1 && end < len(all) {
			for end > start+1 && s.width(text(start, end)+"…") > width {
				end--
			}
			return append(lines, build(start, end, "…"))
		}
		stop := end
		for stop > start && all[stop-1].char == ' ' {
			stop--
		}
		lines = append(lines, build(start, stop, ""))
		start = end
	}
	return lines
}

// middle скорочує довгу адресу посередині: початок і кінець важливіші.
func (s textStyle) middle(text string, width float64) string {
	if s.width(text) <= width {
		return text
	}
	runes := []rune(text)
	for keep := len(runes) - 1; keep > 4; keep-- {
		head := keep * 2 / 5
		short := string(runes[:head]) + "…" + string(runes[len(runes)-(keep-head):])
		if s.width(short) <= width {
			return short
		}
	}
	return "…"
}

func (l line) text() string {
	var b strings.Builder
	for _, part := range l {
		b.WriteString(part.text)
	}
	return b.String()
}
