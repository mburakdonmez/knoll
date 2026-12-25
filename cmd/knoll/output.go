package main

import (
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Text that a node, a relay, a den or a team member chose goes to the terminal only
// through this file. JSON, and the raw output of exec, shell, logs and cp, do not.

// visible returns s with each control, format and line separator character as a
// Go escape, for example \x1b. Text from a node goes through it to the terminal.
func visible(s string) string {
	var out strings.Builder
	for _, r := range s {
		out.WriteString(visibleRune(r))
	}
	return out.String()
}

func visibleRune(r rune) string {
	if strconv.IsGraphic(r) {
		return string(r)
	}
	q := strconv.QuoteRuneToASCII(r)
	return q[1 : len(q)-1]
}

// maxLabel is the longest name or id of others in a question or an output line, in characters.
const maxLabel = model.MaxLabel

// label is visible for a name or an id of a den. It cuts a long one between two
// characters or escapes, and shows … there.
func label(s string) string {
	var out strings.Builder
	n := 0
	for _, r := range s {
		v := visibleRune(r)
		if n += utf8.RuneCountInString(v); n > maxLabel {
			return out.String() + "…"
		}
		out.WriteString(v)
	}
	return out.String()
}

// say is fmt.Fprintf for the terminal: each text in args goes through visible. Line
// breaks and tabs in format stay.
func say(w io.Writer, format string, args ...any) (int, error) {
	return fmt.Fprintf(w, format, visibleArgs(args)...)
}

// sayln is fmt.Fprintln for the terminal, as say.
func sayln(w io.Writer, args ...any) {
	fmt.Fprintln(w, visibleArgs(args)...)
}

// ownText is an argument of say whose line breaks and tabs are ours, or of a command on this
// machine. The rest of it goes through visible.
type ownText string

func (t ownText) visible() string {
	var out strings.Builder
	for _, r := range string(t) {
		if r == '\n' || r == '\t' {
			out.WriteRune(r)
		} else {
			out.WriteString(visibleRune(r))
		}
	}
	return out.String()
}

func visibleArgs(args []any) []any {
	out := make([]any, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case ownText:
			out[i] = v.visible()
		case error:
			out[i] = errorText(v)
		case fmt.Stringer:
			out[i] = visible(v.String())
		default:
			out[i] = a
			if rv := reflect.ValueOf(a); rv.Kind() == reflect.String {
				out[i] = visible(rv.String())
			}
		}
	}
	return out
}

// table is a list with aligned columns. It takes no raw text: a tab or a line break in
// a cell would make another column or row.
type table struct{ tw *tabwriter.Writer }

func newTable(w io.Writer) *table { return paddedTable(w, 2) }

// paddedTable has pad blanks between the columns.
func paddedTable(w io.Writer, pad int) *table {
	return &table{tabwriter.NewWriter(w, 0, 4, pad, ' ', 0)}
}

// row adds one line. The tabs in format divide the cells.
func (t *table) row(format string, args ...any) { say(t.tw, format+"\n", args...) }

// cells adds one line with a cell for each text.
func (t *table) cells(texts ...string) {
	args := make([]any, len(texts))
	for i, s := range texts {
		args[i] = s
	}
	t.row(strings.TrimSuffix(strings.Repeat("%s\t", len(texts)), "\t"), args...)
}

func (t *table) flush() error { return t.tw.Flush() }

// visibleError is an error with visible text.
type visibleError struct{ err error }

func (e visibleError) Error() string { return errorText(e.err) }
func (e visibleError) Unwrap() error { return e.err }

// ownLines is an error whose line breaks are ours. The text of others in it went
// through visible.
type ownLines struct{ err error }

func (e ownLines) Error() string { return e.err.Error() }
func (e ownLines) Unwrap() error { return e.err }
func (e ownLines) OwnLines()     {}

// commandError keeps the line breaks of the error of cobra for an unknown command of root:
// it has suggestions.
func commandError(root *cobra.Command, args []string, err error) error {
	if _, _, unknown := root.Find(args); unknown != nil {
		return ownLines{err}
	}
	return err
}

// withHint adds a line with the next step to err.
func withHint(err error, format string, args ...any) error {
	return ownLines{fmt.Errorf("%w\n%s", visibleError{err}, fmt.Sprintf(format, visibleArgs(args)...))}
}

// errorText is the visible text of err. Only the line breaks of errors with OwnLines
// (ownLines, update.OutputError) and between joined errors stay.
func errorText(err error) string {
	switch e := err.(type) {
	case interface{ OwnLines() }:
		return ownText(err.Error()).visible()
	case interface{ Unwrap() []error }:
		var raw, text []string
		for _, e := range e.Unwrap() {
			raw, text = append(raw, e.Error()), append(text, errorText(e))
		}
		if strings.Join(raw, "\n") == err.Error() {
			return strings.Join(text, "\n")
		}
	case interface{ Unwrap() error }:
		if in := e.Unwrap(); in != nil {
			if before, after, ok := strings.Cut(err.Error(), in.Error()); ok {
				return visible(before) + errorText(in) + visible(after)
			}
		}
	}
	return visible(err.Error())
}
