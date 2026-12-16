package runner

import (
	"bytes"
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// parseListing reads the output of fsListScript. list is true for op list.
// It returns the entries and the chain that made them.
func parseListing(out []byte, list bool, now time.Time) ([]model.FileEntry, string, error) {
	passwd, rest, ok := bytes.Cut(out, []byte{0})
	if !ok {
		return nil, "", errorf(model.ErrInternal, "list: unexpected output %q", clipBytes(out))
	}
	chain, data, ok := bytes.Cut(rest, []byte{'\n'})
	if !ok {
		return nil, "", errorf(model.ErrInternal, "list: no chain in %q", clipBytes(rest))
	}
	users := parsePasswd(passwd)
	var entries []model.FileEntry
	var err error
	switch string(chain) {
	case fsChainGNU:
		entries, err = parseGNU(data)
	case fsChainStat, fsChainLs:
		entries, err = parseTool(data, string(chain), list, now)
	default:
		return nil, "", errorf(model.ErrInternal, "list: unknown chain %q", chain)
	}
	if err != nil {
		return nil, "", err
	}
	for i := range entries {
		entries[i].User = users[entries[i].UID]
	}
	sortEntries(entries)
	return entries, string(chain), nil
}

// parseLinks reads fsLinksScript output into the link entries of a listing.
func parseLinks(out []byte, entries []model.FileEntry) {
	byName := map[string]*model.FileEntry{}
	for i := range entries {
		byName["./"+entries[i].Name] = &entries[i]
	}
	f := nulFields{out}
	for {
		name, ok1 := f.next()
		target, ok2 := f.next()
		typ, ok3 := f.next()
		if !ok1 || !ok2 || !ok3 {
			return
		}
		if e := byName[name]; e != nil && e.Type == model.FileTypeLink {
			e.LinkTarget, e.LinkType = target, shortType(typ)
		}
	}
}

func clipBytes(b []byte) []byte {
	if len(b) > 200 {
		return b[:200]
	}
	return b
}

func parsePasswd(b []byte) map[int]string {
	users := map[int]string{}
	for line := range strings.SplitSeq(string(b), "\n") {
		f := strings.Split(line, ":")
		if len(f) < 3 {
			continue
		}
		if uid, err := strconv.Atoi(f[2]); err == nil {
			if _, dup := users[uid]; !dup {
				users[uid] = f[0]
			}
		}
	}
	return users
}

// sortEntries puts folders (and links to folders) first, then sorts by name.
func sortEntries(entries []model.FileEntry) {
	isDir := func(e model.FileEntry) bool { return e.Type == model.FileTypeDir || e.LinkType == model.FileTypeDir }
	slices.SortFunc(entries, func(a, b model.FileEntry) int {
		if da, db := isDir(a), isDir(b); da != db {
			if da {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.Name, b.Name))
	})
}

// nulFields splits b into NUL-terminated fields.
type nulFields struct{ b []byte }

func (n *nulFields) next() (string, bool) {
	f, rest, ok := bytes.Cut(n.b, []byte{0})
	if !ok {
		return "", false
	}
	n.b = rest
	return string(f), true
}

func gnuType(c byte) string {
	switch c {
	case 'f':
		return model.FileTypeFile
	case 'd':
		return model.FileTypeDir
	case 'l':
		return model.FileTypeLink
	}
	return model.FileTypeOther
}

// parseGNU reads find -printf '%y%Y %s %m %U %G %T@\0%f\0%l\0' records.
func parseGNU(data []byte) ([]model.FileEntry, error) {
	f := nulFields{data}
	var out []model.FileEntry
	for {
		head, ok := f.next()
		if !ok {
			break
		}
		name, ok1 := f.next()
		target, ok2 := f.next()
		if !ok1 || !ok2 {
			return nil, errorf(model.ErrInternal, "list: cut record %q", head)
		}
		h := strings.Fields(head)
		if len(h) != 6 || len(h[0]) != 2 {
			return nil, errorf(model.ErrInternal, "list: bad record %q", head)
		}
		e := model.FileEntry{Name: name, Type: gnuType(h[0][0])}
		e.Size, _ = strconv.ParseInt(h[1], 10, 64)
		mode, _ := strconv.ParseUint(h[2], 8, 32)
		e.Mode = octalMode(uint32(mode))
		e.UID, _ = strconv.Atoi(h[3])
		e.GID, _ = strconv.Atoi(h[4])
		e.MTime = epoch(h[5])
		if e.Type == model.FileTypeLink {
			e.LinkTarget = target
			if t := h[0][1]; t != 'N' && t != 'L' && t != '?' {
				e.LinkType = gnuType(t)
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// epoch reads "seconds[.fraction]" as UTC.
func epoch(s string) time.Time {
	sec, frac, _ := strings.Cut(s, ".")
	n, err := strconv.ParseInt(sec, 10, 64)
	if err != nil {
		return time.Time{}
	}
	var ns int64
	if frac != "" {
		frac = (frac + "000000000")[:9]
		ns, _ = strconv.ParseInt(frac, 10, 64)
	}
	return time.Unix(n, ns).UTC()
}

func octalMode(m uint32) string { return "0" + strconv.FormatUint(uint64(m&0o7777), 8) }

func shortType(s string) string {
	switch s {
	case "d":
		return model.FileTypeDir
	case "f":
		return model.FileTypeFile
	case "l":
		return model.FileTypeLink
	case "o":
		return model.FileTypeOther
	}
	return ""
}

// parseTool reads the stat and ls chains: the entries from the shell, then
// the tool lines. Tool lines are matched to entries by name, so names with
// newlines and an output order other than the shell's both work.
func parseTool(data []byte, chain string, list bool, now time.Time) ([]model.FileEntry, error) {
	f := nulFields{data}
	var entries []model.FileEntry
	index := map[string]int{}
	for {
		name, ok := f.next()
		if !ok {
			return nil, errorf(model.ErrInternal, "list: cut entry section")
		}
		if name == "" {
			break
		}
		e := model.FileEntry{Name: name}
		if list {
			e.Name = strings.TrimPrefix(name, "./")
		} else {
			typ, ok1 := f.next()
			target, ok2 := f.next()
			ltype, ok3 := f.next()
			if !ok1 || !ok2 || !ok3 {
				return nil, errorf(model.ErrInternal, "list: cut entry %q", name)
			}
			e.Type = shortType(typ)
			if e.Type == model.FileTypeLink {
				e.LinkTarget, e.LinkType = target, shortType(ltype)
			}
		}
		if _, dup := index[name]; dup {
			continue
		}
		index[name] = len(entries)
		entries = append(entries, e)
	}
	var esc map[string][]int
	if chain == fsChainLs {
		esc = map[string][]int{}
		for name, i := range index {
			if q := lsEscape(name); q != name {
				esc[q] = append(esc[q], i)
			}
		}
		for _, list := range esc {
			slices.Sort(list)
		}
	}
	lines := f.b
	for len(lines) > 0 {
		var n int
		if chain == fsChainStat {
			n = matchStatLine(lines, index, entries)
		} else {
			n = matchLsLine(lines, index, esc, entries, now)
		}
		if n <= 0 {
			// A line that matches no entry: skip it.
			i := bytes.IndexByte(lines, '\n')
			if i < 0 {
				break
			}
			n = i + 1
		}
		lines = lines[n:]
	}
	// Glob patterns that matched nothing have no tool line.
	return slices.DeleteFunc(entries, func(e model.FileEntry) bool { return e.Type == "" }), nil
}

const maxNameLines = 64

// nameEnd finds the name that starts at rest: it returns the length of the
// first candidate (ended by a newline) that ok accepts, or -1.
func nameEnd(rest []byte, ok func(string) bool) int {
	end := 0
	for range maxNameLines {
		i := bytes.IndexByte(rest[end:], '\n')
		if i < 0 {
			return -1
		}
		end += i
		if ok(string(rest[:end])) {
			return end
		}
		end++
	}
	return -1
}

// fieldsAt reads n blank-separated fields of b and returns them with the
// offset after the single blank that follows the last one.
func fieldsAt(b []byte, n int) ([]string, int) {
	var out []string
	i := 0
	for len(out) < n {
		for i < len(b) && b[i] == ' ' {
			i++
		}
		j := i
		for j < len(b) && b[j] != ' ' && b[j] != '\n' {
			j++
		}
		if j == i || j >= len(b) || b[j] != ' ' {
			return nil, 0
		}
		out = append(out, string(b[i:j]))
		i = j
	}
	return out, i + 1
}

// matchStatLine reads "<hex mode> <size> <uid> <gid> <mtime> <name>\n".
func matchStatLine(b []byte, index map[string]int, entries []model.FileEntry) int {
	h, off := fieldsAt(b, 5)
	if h == nil {
		return 0
	}
	end := nameEnd(b[off:], func(s string) bool { _, ok := index[s]; return ok })
	if end < 0 {
		return 0
	}
	e := &entries[index[string(b[off:off+end])]]
	raw, err := strconv.ParseUint(h[0], 16, 32)
	if err != nil {
		return 0
	}
	if e.Type == "" {
		e.Type = rawType(uint32(raw))
	}
	e.Mode = octalMode(uint32(raw))
	e.Size, _ = strconv.ParseInt(h[1], 10, 64)
	e.UID, _ = strconv.Atoi(h[2])
	e.GID, _ = strconv.Atoi(h[3])
	e.MTime = epoch(h[4])
	return off + end + 1
}

func rawType(m uint32) string {
	switch m & 0o170000 {
	case 0o040000:
		return model.FileTypeDir
	case 0o100000:
		return model.FileTypeFile
	case 0o120000:
		return model.FileTypeLink
	}
	return model.FileTypeOther
}

// matchLsLine reads an "ls -ldn" line:
// "<mode> <links> <uid> <gid> <size> <Mon> <day> <HH:MM|year> <name>[ -> <target>]\n".
// Devices have "<major>, <minor>" for the size.
func matchLsLine(b []byte, index map[string]int, esc map[string][]int, entries []model.FileEntry, now time.Time) int {
	h, off := fieldsAt(b, 5)
	if h == nil || len(h[0]) < 10 {
		return 0
	}
	if strings.HasSuffix(h[4], ",") { // device: skip the minor number
		minor, n := fieldsAt(b[off:], 1)
		if minor == nil {
			return 0
		}
		off += n
	}
	d, n := fieldsAt(b[off:], 3)
	if d == nil {
		return 0
	}
	off += n
	hit := -1
	var target string
	find := func(name string) (int, bool) {
		if i, ok := index[name]; ok {
			return i, true
		}
		// busybox ls prints "?" for each byte that is not printable.
		for _, i := range esc[name] {
			if entries[i].Mode == "" {
				return i, true
			}
		}
		return 0, false
	}
	end := nameEnd(b[off:], func(s string) bool {
		if i, ok := find(s); ok {
			hit, target = i, ""
			return true
		}
		name, t, ok := strings.Cut(s, " -> ")
		for ok {
			if i, found := find(name); found && (entries[i].Type == model.FileTypeLink || entries[i].Type == "") {
				if entries[i].LinkTarget == "" || entries[i].LinkTarget == t {
					hit, target = i, t
					return true
				}
			}
			var more string
			more, t, ok = strings.Cut(t, " -> ")
			name += " -> " + more
		}
		return false
	})
	if end < 0 || hit < 0 {
		return 0
	}
	e := &entries[hit]
	perm, typ := lsMode(h[0])
	if e.Type == "" {
		e.Type = typ
	}
	e.Mode = octalMode(perm)
	e.UID, _ = strconv.Atoi(h[2])
	e.GID, _ = strconv.Atoi(h[3])
	if !strings.HasSuffix(h[4], ",") {
		e.Size, _ = strconv.ParseInt(h[4], 10, 64)
	}
	e.MTime = lsTime(d, now)
	if e.Type == model.FileTypeLink && e.LinkTarget == "" {
		e.LinkTarget = target
	}
	return off + end + 1
}

// lsEscape is a name as busybox ls prints it: bytes that are not printable ASCII become "?".
func lsEscape(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c < 0x20 || c >= 0x7f {
			b[i] = '?'
		}
	}
	return string(b)
}

// lsMode reads "drwxr-sr-t" style modes.
func lsMode(s string) (uint32, string) {
	typ := model.FileTypeOther
	switch s[0] {
	case '-':
		typ = model.FileTypeFile
	case 'd':
		typ = model.FileTypeDir
	case 'l':
		typ = model.FileTypeLink
	}
	var m uint32
	bits := []uint32{0o400, 0o200, 0o100, 0o040, 0o020, 0o010, 0o004, 0o002, 0o001}
	for i, bit := range bits {
		c := s[1+i]
		if c != '-' && c != 'S' && c != 'T' {
			m |= bit
		}
	}
	switch s[3] {
	case 's', 'S':
		m |= 0o4000
	}
	switch s[6] {
	case 's', 'S':
		m |= 0o2000
	}
	switch s[9] {
	case 't', 'T':
		m |= 0o1000
	}
	return m, typ
}

// lsTime reads "Oct 30 12:00" (a recent date, year guessed) or "Oct 30 2024", as UTC.
func lsTime(f []string, now time.Time) time.Time {
	if strings.Contains(f[2], ":") {
		t, err := time.Parse("Jan 2 15:04 2006", strings.Join(f, " ")+" "+strconv.Itoa(now.Year()))
		if err != nil {
			return time.Time{}
		}
		if t.After(now.Add(24 * time.Hour)) {
			t = t.AddDate(-1, 0, 0)
		}
		return t
	}
	t, err := time.Parse("Jan 2 2006", strings.Join(f, " "))
	if err != nil {
		return time.Time{}
	}
	return t
}
