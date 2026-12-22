package desktopclient

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"sort"

	"golang.org/x/image/draw"
)

// The custom application icon belongs to this computer's desktop profile,
// like the interface language. It never follows a selected remote host.
const AppIconFile = "app-icon.json"

const (
	// AppIconSourceLimit bounds the picked file before it is decoded.
	AppIconSourceLimit = 8 << 20
	appIconMinSide     = 16
	appIconMaxSide     = 2048
	// The stored icon is a square PNG; shells scale it to each system size.
	appIconStoredSide = 512
)

var (
	errAppIconFormat  = errors.New("请选择 PNG、ICO 或 ICNS 格式的图标文件")
	errAppIconLarge   = errors.New("图标文件不能超过 8 MB")
	errAppIconDamaged = errors.New("图标文件已损坏或无法读取")
	errAppIconSize    = errors.New("图标尺寸须在 16–2048 像素之间")
	errAppIconEmpty   = errors.New("图标文件中没有可用的图像，请改用 PNG")
	pngSignature      = []byte("\x89PNG\r\n\x1a\n")
)

// AppIconPreference is the saved file. PNG is always a normalized image
// produced by NormalizeAppIcon, never the picked file or its path.
type AppIconPreference struct {
	PNG         []byte `json:"png,omitempty"`
	MenuBarIcon bool   `json:"menu_bar_icon"`
}

type appIconView struct {
	Custom      bool   `json:"custom"`
	PNG         []byte `json:"png,omitempty"`
	MenuBarIcon bool   `json:"menu_bar_icon"`
	MaxBytes    int    `json:"max_bytes"`
}

// LoadAppIconPreference falls back to the default icon when the saved file
// is missing or unreadable, so a damaged file never blocks the window.
func LoadAppIconPreference(profile string) AppIconPreference {
	var pref AppIconPreference
	data, err := os.ReadFile(filepath.Join(profile, AppIconFile))
	if err != nil || json.Unmarshal(data, &pref) != nil {
		return AppIconPreference{}
	}
	if len(pref.PNG) > 0 {
		config, err := png.DecodeConfig(bytes.NewReader(pref.PNG))
		if err != nil || config.Width != config.Height || config.Width < appIconMinSide || config.Width > appIconStoredSide {
			pref.PNG = nil
		}
	}
	return pref
}

func (s *Endpoint) AppIcon(w http.ResponseWriter, r *http.Request) {
	profile := s.desktopProfileDir()
	pref := LoadAppIconPreference(profile)
	if r.Method == http.MethodPost {
		var input struct {
			Action  string `json:"action"`
			Image   []byte `json:"image,omitempty"`
			Enabled bool   `json:"enabled,omitempty"`
		}
		// Base64 grows the source by a third; leave room for the envelope.
		if !ReadJSON(w, r, &input, AppIconSourceLimit*4/3+4096) {
			return
		}
		switch input.Action {
		case "replace":
			normalized, err := NormalizeAppIcon(input.Image)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			pref.PNG = normalized
		case "reset":
			pref.PNG = nil
		case "menu_bar":
			pref.MenuBarIcon = input.Enabled
		default:
			http.Error(w, "请求格式无效", http.StatusBadRequest)
			return
		}
		if err := WritePrivate(filepath.Join(profile, AppIconFile), pref); err != nil {
			http.Error(w, "应用图标未能保存，请重试", http.StatusInternalServerError)
			return
		}
	}
	JSONReply(w, appIconView{Custom: len(pref.PNG) > 0, PNG: pref.PNG, MenuBarIcon: pref.MenuBarIcon, MaxBytes: AppIconSourceLimit})
}

// NormalizeAppIcon decodes a PNG, ICO or ICNS file and returns a square PNG of
// at most appIconStoredSide pixels with the image centered on transparency.
func NormalizeAppIcon(data []byte) ([]byte, error) {
	if len(data) > AppIconSourceLimit {
		return nil, errAppIconLarge
	}
	source, err := decodeAppIcon(data)
	if err != nil {
		return nil, err
	}
	bounds := source.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width < appIconMinSide || height < appIconMinSide {
		return nil, errAppIconSize
	}
	longest := max(width, height)
	side := min(longest, appIconStoredSide)
	fitW, fitH := max(1, width*side/longest), max(1, height*side/longest)
	canvas := image.NewNRGBA(image.Rect(0, 0, side, side))
	target := image.Rect((side-fitW)/2, (side-fitH)/2, (side-fitW)/2+fitW, (side-fitH)/2+fitH)
	draw.CatmullRom.Scale(canvas, target, source, bounds, draw.Src, nil)
	var out bytes.Buffer
	if err := png.Encode(&out, canvas); err != nil {
		return nil, errAppIconDamaged
	}
	return out.Bytes(), nil
}

func decodeAppIcon(data []byte) (image.Image, error) {
	switch {
	case bytes.HasPrefix(data, pngSignature):
		return decodeAppIconPNG(data)
	case len(data) >= 6 && binary.LittleEndian.Uint16(data) == 0 && binary.LittleEndian.Uint16(data[2:]) == 1:
		return decodeICO(data)
	case bytes.HasPrefix(data, []byte("icns")):
		return decodeICNS(data)
	}
	return nil, errAppIconFormat
}

// decodeAppIconPNG reads the header first so an oversized image is refused
// before its pixels are allocated.
func decodeAppIconPNG(data []byte) (image.Image, error) {
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, errAppIconDamaged
	}
	if config.Width > appIconMaxSide || config.Height > appIconMaxSide {
		return nil, errAppIconSize
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, errAppIconDamaged
	}
	return img, nil
}

// decodeICO uses the largest entry that is PNG-compressed or a 32-bit bitmap.
func decodeICO(data []byte) (image.Image, error) {
	count := int(binary.LittleEndian.Uint16(data[4:]))
	if count == 0 || 6+16*count > len(data) {
		return nil, errAppIconDamaged
	}
	type entry struct {
		side    int
		payload []byte
	}
	var entries []entry
	for i := range count {
		header := data[6+16*i:]
		side := min(int(header[0]), int(header[1]))
		if header[0] == 0 || header[1] == 0 {
			side = 256
		}
		size, offset := uint64(binary.LittleEndian.Uint32(header[8:])), uint64(binary.LittleEndian.Uint32(header[12:]))
		if size == 0 || offset+size > uint64(len(data)) {
			continue
		}
		entries = append(entries, entry{side, data[offset : offset+size]})
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].side > entries[j].side })
	for _, e := range entries {
		if bytes.HasPrefix(e.payload, pngSignature) {
			if img, err := decodeAppIconPNG(e.payload); err == nil {
				return img, nil
			}
		} else if img := decodeICOBitmap(e.payload); img != nil {
			return img, nil
		}
	}
	return nil, errAppIconEmpty
}

// decodeICOBitmap reads an uncompressed 32-bit BGRA DIB, stored bottom-up
// with a doubled height that also covers the AND mask.
func decodeICOBitmap(b []byte) image.Image {
	if len(b) < 40 {
		return nil
	}
	headerSize := uint64(binary.LittleEndian.Uint32(b))
	width := int(int32(binary.LittleEndian.Uint32(b[4:])))
	height := int(int32(binary.LittleEndian.Uint32(b[8:]))) / 2
	if headerSize < 40 || headerSize > uint64(len(b)) || binary.LittleEndian.Uint16(b[14:]) != 32 || binary.LittleEndian.Uint32(b[16:]) != 0 ||
		width <= 0 || height <= 0 || width > 256 || height > 256 {
		return nil
	}
	pixels := b[headerSize:]
	if len(pixels) < width*height*4 {
		return nil
	}
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	hasAlpha := false
	for y := range height {
		row := pixels[(height-1-y)*width*4:]
		for x := range width {
			p, q := row[x*4:x*4+4], img.Pix[y*img.Stride+x*4:]
			q[0], q[1], q[2], q[3] = p[2], p[1], p[0], p[3]
			hasAlpha = hasAlpha || p[3] != 0
		}
	}
	// Older 32-bit entries leave alpha at zero and rely on the mask; show them opaque.
	if !hasAlpha {
		for i := 3; i < len(img.Pix); i += 4 {
			img.Pix[i] = 0xff
		}
	}
	return img
}

// decodeICNS uses the largest PNG member. Legacy RLE and JPEG 2000 members
// are skipped; modern icon sets always carry PNG members.
func decodeICNS(data []byte) (image.Image, error) {
	if len(data) < 8 {
		return nil, errAppIconDamaged
	}
	total := int(binary.BigEndian.Uint32(data[4:]))
	if total < 8 || total > len(data) {
		return nil, errAppIconDamaged
	}
	var best []byte
	bestSide := 0
	for offset := 8; offset+8 <= total; {
		length := int(binary.BigEndian.Uint32(data[offset+4:]))
		if length < 8 || length > total-offset {
			return nil, errAppIconDamaged
		}
		payload := data[offset+8 : offset+length]
		if bytes.HasPrefix(payload, pngSignature) {
			config, err := png.DecodeConfig(bytes.NewReader(payload))
			if err == nil && config.Width <= appIconMaxSide && config.Height <= appIconMaxSide && min(config.Width, config.Height) > bestSide {
				best, bestSide = payload, min(config.Width, config.Height)
			}
		}
		offset += length
	}
	if best == nil {
		return nil, errAppIconEmpty
	}
	return decodeAppIconPNG(best)
}
