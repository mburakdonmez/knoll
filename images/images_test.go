package images

import (
	"archive/tar"
	"bytes"
	"io"
	"regexp"
	"strings"
	"testing"
)

func TestContext(t *testing.T) {
	if !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(Version) {
		t.Fatalf("version %q", Version)
	}
	if Tag("shell") != "knoll/shell:"+Version {
		t.Fatalf("tag %s", Tag("shell"))
	}
	for _, kind := range Kinds() {
		data, err := Context(kind)
		if err != nil {
			t.Fatal(err)
		}
		again, _ := Context(kind)
		if !bytes.Equal(data, again) {
			t.Fatalf("%s: context must be stable for the build cache", kind)
		}
		files := map[string]*tar.Header{}
		tr := tar.NewReader(bytes.NewReader(data))
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(h.Name, "/") || strings.Contains(h.Name, "..") {
				t.Fatalf("%s: unsafe path %q", kind, h.Name)
			}
			files[h.Name] = h
		}
		if files["Dockerfile"] == nil {
			t.Fatalf("%s: no Dockerfile at the root: %v", kind, files)
		}
		if kind == "desktop" {
			init := files["knoll-desktop-init"]
			if init == nil || init.Mode&0o111 == 0 {
				t.Fatalf("desktop init script missing or not executable: %+v", init)
			}
			if files[".config/xfce4/xfconf/xfce-perchannel-xml/xsettings.xml"] == nil &&
				files["skel/.config/xfce4/xfconf/xfce-perchannel-xml/xsettings.xml"] == nil {
				t.Fatal("dot directories must be embedded")
			}
		}
	}
	if _, err := Context("vm"); err == nil {
		t.Fatal("unknown kind must fail")
	}
}
