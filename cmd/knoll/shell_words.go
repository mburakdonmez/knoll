package main

import (
	"slices"
	"strings"
)

// commandLine is cmd with flags, as a line to copy into the shell of goos. A flag is a name and a
// value: an empty value leaves it out, and an empty name is the file argument. note is about the words
// that stand in the line for values that the shell has no safe form of, for example FILE.
// The line is empty when a value has a control character: such a command is not for a copy.
func commandLine(goos, cmd string, flags [][2]string) (line, note string) {
	words, missing := []string{cmd}, []string(nil)
	for _, f := range flags {
		name, value := f[0], f[1]
		if value == "" {
			continue
		}
		if visible(value) != value {
			return "", ""
		}
		word, ok := shellWord(goos, value)
		if !ok {
			word = "FILE"
			if name != "" {
				word = strings.ToUpper(strings.TrimLeft(name, "-"))
			}
			if !slices.Contains(missing, word) {
				missing = append(missing, word)
			}
		}
		if name != "" {
			words = append(words, name)
		}
		words = append(words, word)
	}
	if len(missing) > 0 {
		note = "\nPut the value from your own command in place of " + strings.Join(missing, ", ") + "."
	}
	return strings.TrimSpace(strings.Join(words, " ")), note
}

const plainChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:"

// shellWord is s as one word for the shell of goos. It must be the same in each usual shell: cmd.exe and
// PowerShell on Windows, else sh, zsh, fish and PowerShell. Some values have no such form.
func shellWord(goos, s string) (word string, ok bool) {
	if goos != "windows" {
		if strings.Trim(s, plainChars+"@") == "" {
			return s, true
		}
		// fish reads \' as a quote, and PowerShell reads U+2018 to U+201B as one.
		if strings.ContainsAny(s, "\\'\u2018\u2019\u201a\u201b") {
			return "", false
		}
		return "'" + s + "'", true
	}
	if strings.Trim(s, plainChars+`\`) == "" {
		return s, true
	}
	if strings.ContainsAny(s, "\"\u201c\u201d\u201e$`%!") || strings.HasSuffix(s, `\`) {
		return "", false
	}
	return `"` + s + `"`, true
}
