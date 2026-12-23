package main

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/sys/windows"
)

type report struct{ w io.Writer }

func (r *report) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(r.w, strings.ReplaceAll(format, "\n", "\r\n"), args...)
}

func (r *report) answer(question string, yes bool, format string, evidence ...any) {
	word := "NO "
	if yes {
		word = "YES"
	}
	r.line(word, question, fmt.Sprintf(format, evidence...))
}

func (r *report) unknown(question string, why error) { r.line(" ? ", question, text(why)) }

// ask is an answer, or unknown when finding out failed.
func (r *report) ask(question string, yes bool, err error, format string, evidence ...any) {
	if err != nil {
		r.unknown(question, err)
		return
	}
	r.answer(question, yes, format, evidence...)
}

func (r *report) line(word, question, evidence string) {
	r.printf("%s | %s | %s\n", word, question, strings.Join(strings.Fields(evidence), " "))
}

func (r *report) list(title, body string) {
	r.printf("\n-- %s\n%s\n\n", title, strings.TrimSpace(body))
}

// text is err with its number: Windows words it in the machine's language.
func text(err error) string {
	if err == nil {
		return "as expected"
	}
	var e windows.Errno
	if errors.As(err, &e) {
		return fmt.Sprintf("%v (%d, %#x)", err, uintptr(e), uintptr(e))
	}
	return err.Error()
}
