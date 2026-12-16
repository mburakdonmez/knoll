package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestInputCmdImmediateNewLines(t *testing.T) {
	sh := func(lines ...string) []string {
		return append([]string{"/bin/sh", "-c", immediateTypeScript, "sh"}, lines...)
	}
	tests := []struct {
		text string
		want []string
	}{
		{"-rf ü", []string{"xdotool", "type", "--clearmodifiers", "--delay", "12", "--", "-rf ü"}},
		{"a\nb", sh("a", "b")},
		{"\nfirst\n\n-rf ü 中\n", sh("", "first", "", "-rf ü 中", "")},
		{"x\r\ny\rz", sh("x", "y", "z")},
		{"\n", sh("", "")},
	}
	for _, tt := range tests {
		got, err := inputCmd(model.InputRequest{Action: model.InputType, Text: tt.text}, nil)
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%q: got %q %v\nwant %q", tt.text, got, err, tt.want)
		}
	}
	if got, err := inputCmd(model.InputRequest{Action: model.InputKey, Keys: "Return"}, nil); err != nil || got[0] != "xdotool" {
		t.Fatalf("key: %q %v", got, err)
	}
}

// The script runs with a fake xdotool that logs its arguments.
func TestImmediateTypeScriptPressesReturn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sh")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	fake := "#!/bin/sh\nfor a; do printf '[%s]' \"$a\" >> " + log + "; done; echo >> " + log + "\n"
	if err := os.WriteFile(filepath.Join(dir, "xdotool"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd, err := inputCmd(model.InputRequest{Action: model.InputType, Text: "\nfirst\n\n-rf $HOME \"q\" ü\n"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(cmd[0], cmd[1:]...)
	c.Env = append(os.Environ(), "PATH="+dir+":/usr/bin:/bin")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("script: %v %s", err, out)
	}
	got, _ := os.ReadFile(log)
	want := "[key][--clearmodifiers][Return]\n" +
		"[type][--clearmodifiers][--delay][12][--][first]\n" +
		"[key][--clearmodifiers][Return]\n" +
		"[key][--clearmodifiers][Return]\n" +
		"[type][--clearmodifiers][--delay][12][--][-rf $HOME \"q\" ü]\n" +
		"[key][--clearmodifiers][Return]\n"
	if string(got) != want {
		t.Fatalf("xdotool calls\n%s\nwant\n%s", got, want)
	}

	if err := os.WriteFile(filepath.Join(dir, "xdotool"), []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c = exec.Command(cmd[0], cmd[1:]...)
	c.Env = append(os.Environ(), "PATH="+dir+":/usr/bin:/bin")
	if err := c.Run(); err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("a failing xdotool must stop the script with its status: %v", err)
	}
}
