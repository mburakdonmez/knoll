package model

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	denIDRE   = regexp.MustCompile(`^[0-9a-f]{12}$`)
	denNameRE = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)
	nodeRE    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	nodeIDRE  = regexp.MustCompile(`^[0-9a-f]{16}$`)
	wordRE    = regexp.MustCompile(`^[A-Za-z0-9._:@%+/\[\]-]*$`)
	plainRE   = regexp.MustCompile(`^[A-Za-z0-9._:@%+][A-Za-z0-9._:@%+-]{0,255}$`)
)

// ValidDenID reports whether id has the form of a den id. A node makes the id.
func ValidDenID(id string) bool { return denIDRE.MatchString(id) }

// ValidDenName reports whether name is a valid den name.
func ValidDenName(name string) bool { return denNameRE.MatchString(name) }

// ValidNodeID reports whether id has the form of a node id. A relay registers no other id.
func ValidNodeID(id string) bool { return nodeRE.MatchString(id) }

// GeneratedNodeID reports whether id has the form of the node ids that Knoll
// makes. The owner of a node can also choose another id.
func GeneratedNodeID(id string) bool { return nodeIDRE.MatchString(id) }

// PlainArg reports whether a message may propose s as a value in a command. Others choose names and
// ids, and a user or an agent copies the command: no shell reads a plain value in another way.
func PlainArg(s string) bool { return plainRE.MatchString(s) }

// PlainChars are the characters that each shell reads as they are, also in a path or a URL.
const PlainChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:"

// CommandArg is s when it is plain, else instead: another value, or a placeholder such as "<ref>".
func CommandArg(s, instead string) string {
	if PlainArg(s) {
		return s
	}
	return instead
}

// MaxLabel is the longest name of others in a message, in characters. A name that Knoll accepts has at most 40.
const MaxLabel = 64

// Quoted is s in quotes with Go escapes, for a name that others chose: the quotes show where it ends. It cuts s
// after limit characters, not in an escape, and shows … there.
func Quoted(s string, limit int) string {
	var out strings.Builder
	n := 0
	for _, r := range s {
		q := strconv.Quote(string(r))
		q = q[1 : len(q)-1]
		if n += utf8.RuneCountInString(q); n > limit {
			return `"` + out.String() + `…"`
		}
		out.WriteString(q)
	}
	return `"` + out.String() + `"`
}

// Word is s as it is when it is short and has only plain characters, for example a relay host. Else it is
// Quoted: a value with spaces must not look like the text around it.
func Word(s string, limit int) string {
	if len(s) <= limit && wordRE.MatchString(s) {
		return s
	}
	return Quoted(s, limit)
}

// Valid reports whether the id and the name of b are valid. Knoll does not use
// a den that is not valid: a node makes both, and only its runner checked them.
func (b *Den) Valid() bool { return ValidDenID(b.ID) && ValidDenName(b.Name) }

// InvalidDen is the error for a node that sent a den that is not valid.
const InvalidDen = "the node sent a den with an id or a name that is not valid. Knoll does not use that den"

// InvalidDensHeader is set by a relay on the den list and the metrics of one node, when it
// left out dens that are not valid. A list has no place for errors, so the hub reads it here.
const InvalidDensHeader = "X-Knoll-Invalid-Dens"

// ValidDens removes the dens that are not valid from list, in place. The error
// text is InvalidDen when there was one, else "".
func ValidDens(list []Den) (valid []Den, problem string) {
	n := len(list)
	valid = slices.DeleteFunc(list, func(b Den) bool { return !b.Valid() })
	if len(valid) < n {
		problem = InvalidDen
	}
	return valid, problem
}
