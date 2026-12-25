package model

import (
	"strings"
	"testing"
)

func TestPlainArg(t *testing.T) {
	for s, want := range map[string]bool{
		"dev": true, "4f1c2a9b7d3e": true, "work:t1a2:n3b4": true, "ann@relay.example.com:7780:t1:n1": true, "a%20b:t:n": true, "ann+work@example.com@relay.example.com:t1:n1": true, "rec_1": true,
		"": false, "-rf": false, "a b": false, "$(pwd)": false, "`pwd`": false, "x&pwd": false, "x;pwd": false, "x|y": false, "a'b": false, `a"b`: false,
		"a\nb": false, "a\n": false, "~x": false, "<x>": false, "a=b": false, "\u0430": false, "a\\b": false, strings.Repeat("a", 257): false,
	} {
		if got := PlainArg(s); got != want {
			t.Errorf("PlainArg(%q) = %v", s, got)
		}
	}
	if got := CommandArg("x;pwd", "<id>"); got != "<id>" {
		t.Errorf("CommandArg = %q", got)
	}
}
