package update

import (
	"strconv"
	"strings"
)

// Version is a release version: x.y.z with an optional pre-release suffix.
type Version struct {
	Major, Minor, Patch int
	Pre                 string // "rc.1" in 1.0.0-rc.1; "" for a release
}

// ParseVersion reads "1.2.3", "v1.2.3" or "1.2.3-rc.1". Build metadata
// ("+abc") is ignored. ok is false for anything else, such as "dev".
func ParseVersion(s string) (v Version, ok bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	core, pre, _ := strings.Cut(s, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return Version{}, false
	}
	nums := [3]int{}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || p == "" || (len(p) > 1 && p[0] == '0') {
			return Version{}, false
		}
		nums[i] = n
	}
	if strings.Contains(s, "-") && pre == "" {
		return Version{}, false
	}
	return Version{Major: nums[0], Minor: nums[1], Patch: nums[2], Pre: pre}, true
}

// String is "1.2.3" or "1.2.3-rc.1" (no "v").
func (v Version) String() string {
	s := strconv.Itoa(v.Major) + "." + strconv.Itoa(v.Minor) + "." + strconv.Itoa(v.Patch)
	if v.Pre != "" {
		s += "-" + v.Pre
	}
	return s
}

// Compare is -1, 0 or 1 by semantic version precedence.
func (v Version) Compare(o Version) int {
	for _, d := range [3]int{v.Major - o.Major, v.Minor - o.Minor, v.Patch - o.Patch} {
		if d != 0 {
			return sign(d)
		}
	}
	switch {
	case v.Pre == o.Pre:
		return 0
	case v.Pre == "":
		return 1
	case o.Pre == "":
		return -1
	}
	a, b := strings.Split(v.Pre, "."), strings.Split(o.Pre, ".")
	for i := range min(len(a), len(b)) {
		if c := comparePreID(a[i], b[i]); c != 0 {
			return c
		}
	}
	return sign(len(a) - len(b))
}

func comparePreID(a, b string) int {
	na, ea := strconv.Atoi(a)
	nb, eb := strconv.Atoi(b)
	switch {
	case ea == nil && eb == nil:
		return sign(na - nb)
	case ea == nil:
		return -1 // numeric identifiers sort before alphanumeric ones
	case eb == nil:
		return 1
	}
	return strings.Compare(a, b)
}

func sign(d int) int {
	switch {
	case d < 0:
		return -1
	case d > 0:
		return 1
	}
	return 0
}

// CurrentVersion is the release version of a build version (buildinfo.Version).
// A development build ("dev", "v0.2.1-3-gabc", "v0.2.1-dirty") has none: ok is false.
func CurrentVersion(build string) (Version, bool) {
	v, ok := ParseVersion(build)
	if !ok {
		return Version{}, false
	}
	// git describe adds "-<n>-g<hash>" and "-dirty"; such builds are not releases.
	for _, id := range strings.Split(v.Pre, ".") {
		if id == "dirty" || strings.Contains(id, "-g") || strings.Contains(id, "dirty") {
			return Version{}, false
		}
	}
	if strings.Contains(v.Pre, "-") {
		return Version{}, false
	}
	return v, true
}
