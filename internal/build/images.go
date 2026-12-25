package build

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"

	"golang.org/x/image/draw"
)

const maxPixels = 60_000_000

var widths = []int{480, 960, 1600, 2200}

type Variant struct {
	Path  string
	Width int
}

type Picture struct {
	Variants      []Variant
	Width, Height int
}

// processImage dreht ein Foto richtig, verkleinert es und kodiert es neu.
// Durch die Neukodierung entfallen alle Metadaten, auch GPS-Koordinaten.
func processImage(src, outDir string) (*Picture, error) {
	raw, err := os.ReadFile(src)
	if err != nil {
		return nil, err
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(src), err)
	}
	if cfg.Width*cfg.Height > maxPixels {
		return nil, fmt.Errorf("%s: Bild ist zu groß (%d × %d)", filepath.Base(src), cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(src), err)
	}
	orientation := exifOrientation(raw)
	sum := sha256.Sum256(raw)
	stem := hex.EncodeToString(sum[:6])

	fullW, fullH := img.Bounds().Dx(), img.Bounds().Dy()
	if orientation >= 5 {
		fullW, fullH = fullH, fullW
	}
	pic := &Picture{}
	for _, w := range widths {
		last := w >= fullW
		if last {
			w = fullW
		}
		h := max(1, (fullH*w+fullW/2)/fullW)
		sw, sh := w, h
		if orientation >= 5 {
			sw, sh = h, w
		}
		dst := image.NewRGBA(image.Rect(0, 0, sw, sh))
		draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, img.Bounds(), draw.Over, nil)
		name := fmt.Sprintf("%s-%d.jpg", stem, w)
		f, err := os.Create(filepath.Join(outDir, name))
		if err != nil {
			return nil, err
		}
		err = jpeg.Encode(f, orient(dst, orientation), &jpeg.Options{Quality: 80})
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, err
		}
		pic.Variants = append(pic.Variants, Variant{"/assets/img/" + name, w})
		pic.Width, pic.Height = w, h
		if last {
			break
		}
	}
	return pic, nil
}

func orient(src *image.RGBA, o int) *image.RGBA {
	if o < 2 || o > 8 {
		return src
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch o {
			case 2:
				dx, dy = w-1-x, y
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dx, dy = x, h-1-y
			case 5:
				dx, dy = y, x
			case 6:
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8:
				dx, dy = y, w-1-x
			}
			dst.SetRGBA(dx, dy, src.RGBAAt(x, y))
		}
	}
	return dst
}

// exifOrientation liest nur das Orientierungsfeld; im Zweifel 1 (unverändert).
func exifOrientation(b []byte) int {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return 1
	}
	for i := 2; i+4 <= len(b) && b[i] == 0xFF; {
		marker, size := b[i+1], int(binary.BigEndian.Uint16(b[i+2:]))
		if marker == 0xDA || size < 2 || i+2+size > len(b) {
			return 1
		}
		seg := b[i+4 : i+2+size]
		if marker == 0xE1 && len(seg) > 14 && string(seg[:6]) == "Exif\x00\x00" {
			t := seg[6:]
			var bo binary.ByteOrder = binary.LittleEndian
			if string(t[:2]) == "MM" {
				bo = binary.BigEndian
			}
			off := uint64(bo.Uint32(t[4:]))
			if off+2 > uint64(len(t)) {
				return 1
			}
			n := uint64(bo.Uint16(t[off:]))
			for k := uint64(0); k < n; k++ {
				e := off + 2 + k*12
				if e+12 > uint64(len(t)) {
					return 1
				}
				if bo.Uint16(t[e:]) == 0x0112 {
					return int(bo.Uint16(t[e+8:]))
				}
			}
			return 1
		}
		i += 2 + size
	}
	return 1
}
