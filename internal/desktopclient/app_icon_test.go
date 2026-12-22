package desktopclient

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func solidPNG(t *testing.T, width, height int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func decodedIcon(t *testing.T, data []byte) image.Image {
	t.Helper()
	normalized, err := NormalizeAppIcon(data)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(normalized))
	if err != nil {
		t.Fatalf("normalized icon is not a PNG: %v", err)
	}
	return img
}

func nrgbaAt(img image.Image, x, y int) color.NRGBA {
	return color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
}

// icoFile builds an ICO directory; side 256 is written as 0.
func icoFile(entries ...[]byte) []byte {
	var head, body bytes.Buffer
	head.Write([]byte{0, 0, 1, 0})
	binary.Write(&head, binary.LittleEndian, uint16(len(entries)))
	offset := 6 + 16*len(entries)
	for _, payload := range entries {
		side := byte(16)
		if bytes.HasPrefix(payload, pngSignature) {
			config, _ := png.DecodeConfig(bytes.NewReader(payload))
			side = byte(config.Width % 256)
		}
		head.Write([]byte{side, side, 0, 0, 1, 0, 32, 0})
		binary.Write(&head, binary.LittleEndian, uint32(len(payload)))
		binary.Write(&head, binary.LittleEndian, uint32(offset+body.Len()))
		body.Write(payload)
	}
	return append(head.Bytes(), body.Bytes()...)
}

// icoBitmap is a 16x16 bottom-up BGRA DIB whose top row is red and the rest blue.
func icoBitmap(bits uint16) []byte {
	var b bytes.Buffer
	for _, v := range []any{uint32(40), int32(16), int32(32), uint16(1), bits, uint32(0), uint32(0), int32(0), int32(0), uint32(0), uint32(0)} {
		binary.Write(&b, binary.LittleEndian, v)
	}
	for row := 15; row >= 0; row-- {
		for range 16 {
			if row == 0 {
				b.Write([]byte{0, 0, 255, 255})
			} else {
				b.Write([]byte{255, 0, 0, 255})
			}
		}
	}
	b.Write(make([]byte, 16*4)) // AND mask
	return b.Bytes()
}

func icnsFile(members map[string][]byte) []byte {
	var body bytes.Buffer
	for _, kind := range []string{"TOC ", "ic07", "ic08", "ic09"} {
		payload, ok := members[kind]
		if !ok {
			continue
		}
		body.WriteString(kind)
		binary.Write(&body, binary.BigEndian, uint32(8+len(payload)))
		body.Write(payload)
	}
	var out bytes.Buffer
	out.WriteString("icns")
	binary.Write(&out, binary.BigEndian, uint32(8+body.Len()))
	out.Write(body.Bytes())
	return out.Bytes()
}

func TestNormalizeAppIconProducesBoundedSquarePNG(t *testing.T) {
	red := color.NRGBA{255, 0, 0, 255}
	wide := decodedIcon(t, solidPNG(t, 64, 32, red))
	if b := wide.Bounds(); b.Dx() != 64 || b.Dy() != 64 {
		t.Fatalf("non-square icon was not padded to a square: %v", b)
	}
	if got := nrgbaAt(wide, 32, 32); got != red {
		t.Fatalf("image content lost: %v", got)
	}
	if got := nrgbaAt(wide, 32, 2); got.A != 0 {
		t.Fatalf("padding is not transparent: %v", got)
	}
	if b := decodedIcon(t, solidPNG(t, 1024, 1024, red)).Bounds(); b.Dx() != appIconStoredSide || b.Dy() != appIconStoredSide {
		t.Fatalf("large icon was not reduced: %v", b)
	}
}

func TestNormalizeAppIconReadsICOAndICNS(t *testing.T) {
	green := color.NRGBA{0, 200, 0, 255}
	// The largest usable ICO entry wins over a smaller bitmap.
	if b := decodedIcon(t, icoFile(icoBitmap(32), solidPNG(t, 48, 48, green))).Bounds(); b.Dx() != 48 {
		t.Fatalf("ICO did not use its largest entry: %v", b)
	}
	// A 32-bit bitmap entry is read bottom-up and converted from BGRA.
	bitmap := decodedIcon(t, icoFile(icoBitmap(32)))
	if top, rest := nrgbaAt(bitmap, 8, 0), nrgbaAt(bitmap, 8, 8); top != (color.NRGBA{255, 0, 0, 255}) || rest != (color.NRGBA{0, 0, 255, 255}) {
		t.Fatalf("ICO bitmap orientation or channels wrong: top %v rest %v", top, rest)
	}
	// ICNS uses its largest PNG member and skips other members.
	icns := icnsFile(map[string][]byte{"TOC ": {1, 2, 3, 4}, "ic07": solidPNG(t, 128, 128, green), "ic08": solidPNG(t, 256, 256, green)})
	if b := decodedIcon(t, icns).Bounds(); b.Dx() != 256 {
		t.Fatalf("ICNS did not use its largest PNG: %v", b)
	}
}

func TestNormalizeAppIconRejectsUnsafeOrUnusableFiles(t *testing.T) {
	valid := solidPNG(t, 32, 32, color.NRGBA{1, 2, 3, 255})
	badOffset := icoFile(valid)
	binary.LittleEndian.PutUint32(badOffset[18:], 1<<30)
	for name, tc := range map[string]struct {
		data []byte
		want error
	}{
		"empty":            {nil, errAppIconFormat},
		"jpeg":             {[]byte("\xff\xd8\xff\xe0garbage"), errAppIconFormat},
		"truncated png":    {valid[:len(valid)/2], errAppIconDamaged},
		"too small":        {solidPNG(t, 8, 8, color.NRGBA{A: 255}), errAppIconSize},
		"too large":        {solidPNG(t, appIconMaxSide+1, 16, color.NRGBA{A: 255}), errAppIconSize},
		"oversized file":   {append(append([]byte{}, valid...), make([]byte, AppIconSourceLimit)...), errAppIconLarge},
		"ico 8-bit only":   {icoFile(icoBitmap(8)), errAppIconEmpty},
		"ico bad offset":   {badOffset, errAppIconEmpty},
		"ico no entries":   {[]byte{0, 0, 1, 0, 0, 0}, errAppIconDamaged},
		"icns without png": {icnsFile(map[string][]byte{"TOC ": {1, 2, 3, 4}}), errAppIconEmpty},
		"icns bad length":  {[]byte("icns\x00\x00\x00\x10ic07\xff\xff\xff\xff"), errAppIconDamaged},
		"icns no members":  {[]byte("icns\x00\x00\x00\x08"), errAppIconEmpty},
	} {
		if _, err := NormalizeAppIcon(tc.data); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", name, err, tc.want)
		}
	}
}

func TestLoadAppIconPreferenceDropsDamagedImage(t *testing.T) {
	profile := t.TempDir()
	if err := os.WriteFile(filepath.Join(profile, AppIconFile), []byte(`{"png":"bm90IGEgcG5n","menu_bar_icon":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if pref := LoadAppIconPreference(profile); pref.PNG != nil || !pref.MenuBarIcon {
		t.Fatalf("damaged saved image must fall back to the default icon and keep the toggle: %+v", pref)
	}
	if err := os.WriteFile(filepath.Join(profile, AppIconFile), []byte(`{`), 0600); err != nil {
		t.Fatal(err)
	}
	if pref := LoadAppIconPreference(profile); pref.PNG != nil || pref.MenuBarIcon {
		t.Fatalf("unreadable file must fall back to defaults: %+v", pref)
	}
}
