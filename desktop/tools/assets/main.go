// Command assets makes the desktop app images (PNG, ICNS, ICO, tray, Windows .syso) from desktop/assets/*.svg.
// Usage: go run ./desktop/tools/assets icons | winres -version v1.2.3
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
)

// Sizes of the Linux hicolor theme icons.
var hicolorSizes = []int{16, 24, 32, 48, 64, 128, 256, 512}

// Sizes inside icon.ico. 256 is the largest size Windows uses.
var icoSizes = []int{16, 20, 24, 32, 40, 48, 64, 128, 256}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "icons":
		err = runIcons(os.Args[2:])
	case "winres":
		err = runWinres(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "assets:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: assets icons [-src desktop/assets] [-out desktop/build]")
	fmt.Fprintln(os.Stderr, "       assets winres [-src desktop/assets] [-out desktop] -version vX.Y.Z")
	os.Exit(2)
}

func runIcons(args []string) error {
	fs := flag.NewFlagSet("icons", flag.ExitOnError)
	src := fs.String("src", "desktop/assets", "directory with icon.svg and tray.svg")
	out := fs.String("out", "desktop/build", "output directory")
	_ = fs.Parse(args)

	appSVG, err := os.ReadFile(filepath.Join(*src, "icon.svg"))
	if err != nil {
		return err
	}
	traySVG, err := os.ReadFile(filepath.Join(*src, "tray.svg"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(*out, "hicolor"), 0o755); err != nil {
		return err
	}

	files := map[string][]byte{}
	put := func(name string, svg []byte, size int) error {
		b, err := renderPNG(svg, size)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		files[name] = b
		return nil
	}
	if err := put("appicon.png", appSVG, 1024); err != nil {
		return err
	}
	// Tray: colored mark for Windows and Linux, template (black + alpha) for macOS.
	if err := put("tray.png", appSVG, 64); err != nil {
		return err
	}
	if err := put("tray-template.png", traySVG, 44); err != nil {
		return err
	}
	for _, s := range hicolorSizes {
		if err := put(filepath.Join("hicolor", fmt.Sprintf("%dx%d.png", s, s)), appSVG, s); err != nil {
			return err
		}
	}

	icns, err := makeICNS(appSVG)
	if err != nil {
		return err
	}
	files["icon.icns"] = icns

	ico, err := makeIcon(appSVG)
	if err != nil {
		return err
	}
	var icoBuf bytes.Buffer
	if err := ico.SaveICO(&icoBuf); err != nil {
		return err
	}
	files["icon.ico"] = icoBuf.Bytes()

	for name, b := range files {
		if err := os.WriteFile(filepath.Join(*out, name), b, 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("wrote %d files to %s\n", len(files), *out)
	return nil
}

func runWinres(args []string) error {
	fs := flag.NewFlagSet("winres", flag.ExitOnError)
	src := fs.String("src", "desktop/assets", "directory with icon.svg")
	out := fs.String("out", "desktop", "directory of the desktop main package")
	ver := fs.String("version", "dev", "version, for example v1.2.3")
	_ = fs.Parse(args)

	appSVG, err := os.ReadFile(filepath.Join(*src, "icon.svg"))
	if err != nil {
		return err
	}
	ico, err := makeIcon(appSVG)
	if err != nil {
		return err
	}
	rs := &winres.ResourceSet{}
	if err := rs.SetIcon(winres.Name("APPICON"), ico); err != nil {
		return err
	}
	rs.SetManifest(winres.AppManifest{
		Identity:            winres.AssemblyIdentity{Name: "Knoll", Version: windowsVersion(*ver)},
		Description:         "Knoll",
		Compatibility:       winres.Win10AndAbove,
		DPIAwareness:        winres.DPIPerMonitorV2,
		LongPathAware:       true,
		UseCommonControlsV6: true, // native task dialogs need comctl32 v6
	})
	vi := version.Info{FileVersion: windowsVersion(*ver), ProductVersion: windowsVersion(*ver)}
	for k, v := range map[string]string{
		version.ProductName:      "Knoll",
		version.FileDescription:  "Knoll",
		version.CompanyName:      "Knoll",
		version.InternalName:     "knoll-desktop",
		version.OriginalFilename: "knoll-desktop.exe",
		version.ProductVersion:   *ver,
		version.FileVersion:      *ver,
	} {
		if err := vi.Set(version.LangDefault, k, v); err != nil {
			return err
		}
	}
	rs.SetVersionInfo(vi)

	for _, arch := range []winres.Arch{winres.ArchAMD64, winres.ArchARM64} {
		name := filepath.Join(*out, "rsrc_windows_"+string(arch)+".syso")
		var buf bytes.Buffer
		if err := rs.WriteObject(&buf, arch); err != nil {
			return err
		}
		if err := os.WriteFile(name, buf.Bytes(), 0o644); err != nil {
			return err
		}
		fmt.Println("wrote", name)
	}
	return nil
}

// windowsVersion turns "v1.2.3", "1.2.3-rc.1" or "dev" into the four numbers
// Windows resources use. Parts that are not numbers become 0.
func windowsVersion(v string) [4]uint16 {
	var out [4]uint16
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	for i, part := range strings.SplitN(v, ".", 4) {
		n, err := strconv.ParseUint(part, 10, 16)
		if err != nil {
			continue
		}
		out[i] = uint16(n)
	}
	return out
}

func renderImage(svg []byte, size int) (*image.NRGBA, error) {
	icon, err := oksvg.ReadIconStream(bytes.NewReader(svg), oksvg.StrictErrorMode)
	if err != nil {
		return nil, err
	}
	icon.SetTarget(0, 0, float64(size), float64(size))
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	scanner := rasterx.NewScannerGV(size, size, img, img.Bounds())
	icon.Draw(rasterx.NewDasher(size, size, scanner), 1)
	return img, nil
}

func renderPNG(svg []byte, size int) ([]byte, error) {
	img, err := renderImage(svg, size)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func makeIcon(svg []byte) (*winres.Icon, error) {
	imgs := make([]image.Image, 0, len(icoSizes))
	for _, s := range icoSizes {
		img, err := renderImage(svg, s)
		if err != nil {
			return nil, err
		}
		imgs = append(imgs, img)
	}
	return winres.NewIconFromImages(imgs)
}

// icnsTypes maps ICNS element types to the pixel size of their PNG.
var icnsTypes = []struct {
	typ  string
	size int
}{
	{"icp4", 16}, {"ic11", 32}, {"icp5", 32}, {"ic12", 64},
	{"ic07", 128}, {"ic13", 256}, {"ic08", 256}, {"ic14", 512},
	{"ic09", 512}, {"ic10", 1024},
}

func makeICNS(svg []byte) ([]byte, error) {
	cache := map[int][]byte{}
	elems := make([]icnsElement, 0, len(icnsTypes))
	for _, t := range icnsTypes {
		b, ok := cache[t.size]
		if !ok {
			var err error
			if b, err = renderPNG(svg, t.size); err != nil {
				return nil, err
			}
			cache[t.size] = b
		}
		elems = append(elems, icnsElement{Type: t.typ, Data: b})
	}
	return encodeICNS(elems)
}

type icnsElement struct {
	Type string // four ASCII characters
	Data []byte
}

// encodeICNS writes an Apple icon image file: "icns", total length, then
// each element as type, length (header included) and data. Big endian.
func encodeICNS(elems []icnsElement) ([]byte, error) {
	total := 8
	for _, e := range elems {
		if len(e.Type) != 4 {
			return nil, fmt.Errorf("icns type %q is not four characters", e.Type)
		}
		total += 8 + len(e.Data)
	}
	if total > 1<<31-1 {
		return nil, errors.New("icns file too large")
	}
	buf := make([]byte, 0, total)
	buf = append(buf, "icns"...)
	buf = appendU32(buf, uint32(total))
	for _, e := range elems {
		buf = append(buf, e.Type...)
		buf = appendU32(buf, uint32(8+len(e.Data)))
		buf = append(buf, e.Data...)
	}
	return buf, nil
}

func appendU32(b []byte, v uint32) []byte {
	return append(b, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}
