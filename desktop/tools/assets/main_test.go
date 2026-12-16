package main

import (
	"encoding/binary"
	"os"
	"testing"
)

func TestWindowsVersion(t *testing.T) {
	cases := map[string][4]uint16{
		"v1.2.3":        {1, 2, 3, 0},
		"1.2.3-rc.1":    {1, 2, 3, 0},
		"v2.0.0+abc":    {2, 0, 0, 0},
		"v1.2.3.4.5":    {1, 2, 3, 0}, // the fourth part "4.5" is not a number
		"dev":           {0, 0, 0, 0},
		"v1.x.7":        {1, 0, 7, 0},
		"v70000.1.1":    {0, 1, 1, 0}, // over uint16
		"0a1b2c3-dirty": {0, 0, 0, 0},
	}
	for in, want := range cases {
		if got := windowsVersion(in); got != want {
			t.Errorf("windowsVersion(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestEncodeICNS(t *testing.T) {
	b, err := encodeICNS([]icnsElement{{"ic07", []byte("abc")}, {"ic08", []byte("defgh")}})
	if err != nil {
		t.Fatal(err)
	}
	if string(b[:4]) != "icns" || int(binary.BigEndian.Uint32(b[4:8])) != len(b) || len(b) != 8+11+13 {
		t.Fatalf("bad header: % x", b[:8])
	}
	if string(b[8:12]) != "ic07" || binary.BigEndian.Uint32(b[12:16]) != 11 || string(b[16:19]) != "abc" {
		t.Fatalf("bad first element: % x", b[8:19])
	}
	if string(b[19:23]) != "ic08" || binary.BigEndian.Uint32(b[23:27]) != 13 {
		t.Fatalf("bad second element: % x", b[19:27])
	}
	if _, err := encodeICNS([]icnsElement{{"ic7", nil}}); err == nil {
		t.Fatal("accepted a three-character type")
	}
}

func TestIconSVGRendersInStrictMode(t *testing.T) {
	for _, name := range []string{"../../assets/icon.svg", "../../assets/tray.svg"} {
		svg, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		img, err := renderImage(svg, 32)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if img.NRGBAAt(16, 27).A == 0 {
			t.Fatalf("%s: nothing drawn at the bottom center", name)
		}
	}
}
