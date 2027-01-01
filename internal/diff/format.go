package diff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/RudraBhungaliya/SplitLine/pkg/api"
)

const maxValue = 120 // characters of a value shown to people

// WriteJSON writes r as indented JSON.
func WriteJSON(w io.Writer, r api.DiffResult) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

var styles = map[api.Kind]struct{ symbol, color string }{
	api.KindMissing: {"-", "\x1b[31m"}, // red
	api.KindExtra:   {"+", "\x1b[32m"}, // green
	api.KindChanged: {"~", "\x1b[33m"}, // yellow
	api.KindType:    {"!", "\x1b[35m"}, // magenta
}

// WriteHuman writes one line per difference, with ANSI colors if color is set.
func WriteHuman(w io.Writer, r api.DiffResult, color bool) error {
	var b bytes.Buffer
	if r.Match {
		b.WriteString("responses match\n")
	} else {
		count := fmt.Sprint(len(r.Differences))
		if r.Truncated {
			count = "more than " + count
		}
		noun := "differences"
		if count == "1" {
			noun = "difference"
		}
		fmt.Fprintf(&b, "%s %s\n", count, noun)
	}
	for _, d := range r.Differences {
		style := styles[d.Kind]
		line := style.symbol + " " + string(d.Part)
		if d.Path != "" {
			line += " " + printable(d.Path)
		}
		switch d.Kind {
		case api.KindMissing:
			line += ": " + formatValue(d.Primary)
		case api.KindExtra:
			line += ": " + formatValue(d.Shadow)
		default:
			line += ": " + formatValue(d.Primary) + " → " + formatValue(d.Shadow)
		}
		if color {
			line = style.color + line + "\x1b[0m"
		}
		b.WriteString(line + "\n")
	}
	_, err := w.Write(b.Bytes())
	return err
}

func formatValue(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return printable(fmt.Sprint(v))
	}
	text := []rune(strings.TrimSuffix(b.String(), "\n"))
	if len(text) > maxValue {
		text = append(text[:maxValue], '…')
	}
	return printable(string(text))
}

// printable replaces control characters, which a response could otherwise use
// to manipulate the reader's terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return unicode.ReplacementChar
		}
		return r
	}, s)
}
