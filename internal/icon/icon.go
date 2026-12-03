// Package icon checks a catalogue entry's icon (spec 0036): a small square PNG and nothing else.
// The checks refuse rather than rewrite, so the bytes kept are exactly the bytes that passed: a
// strict chunk allow-list, nothing after IEND, the image data one zlib stream ending exactly at the
// last IDAT's last byte, the header's size checked before anything is decoded, and a full decode
// whose size must be the header's.
package icon

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image/png"
	"io"
)

const (
	// ContentType is the one type an icon is declared and served as.
	ContentType = "image/png"
	// decodesAtOnce bounds the full decodes running at once on a replica: a decode holds about 4 MiB
	// at its peak for a 512-pixel side (an interlaced 16-bit RGBA image: its passes and the image),
	// and four times that for each doubling of the largest side.
	decodesAtOnce = 4
)

// Limits bound an icon (spec 0050: metadata.icon_max_size, icon_min_side, icon_max_side).
type Limits struct {
	// MaxBytes is the largest icon, in bytes.
	MaxBytes int64
	// MinSide and MaxSide bound a side, in pixels.
	MinSide, MaxSide int
}

// maxRaw bounds the image data inflated by the end check: twice a 16-bit RGBA image of the largest
// side (8 bytes a pixel), which covers its filter bytes and interlacing's.
func (l Limits) maxRaw() int64 { return 16 * int64(l.MaxSide) * int64(l.MaxSide) }

// sizeText words a size for a refusal.
func sizeText(n int64) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<10 && n%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

// Info is what a checked icon is.
type Info struct{ Width, Height int }

// ErrInvalid is an icon refused; its message names the bound.
var ErrInvalid = errors.New("icon: refused")

func refuse(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

var signature = []byte("\x89PNG\r\n\x1a\n")

// decodes holds a slot per running decode.
var decodes = make(chan struct{}, decodesAtOnce)

// Check checks an icon's bytes against the limits, in order: the size, the PNG signature and its
// chunks, the header's dimensions (before anything is decoded, so a decompression bomb allocates
// nothing), the image data's end, and a full decode. A refusal wraps ErrInvalid.
func Check(ctx context.Context, b []byte, l Limits) (Info, error) {
	if int64(len(b)) > l.MaxBytes {
		return Info{}, refuse("the icon is at most %s", sizeText(l.MaxBytes))
	}
	idat, err := chunks(b)
	if err != nil {
		return Info{}, err
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return Info{}, refuse("the PNG header is not valid")
	}
	if cfg.Width != cfg.Height || cfg.Width < l.MinSide || cfg.Width > l.MaxSide {
		return Info{}, refuse("the icon is square, %d to %d pixels a side (this one is %dx%d)", l.MinSide, l.MaxSide, cfg.Width, cfg.Height)
	}
	if err := zlibEnd(idat, l.maxRaw()); err != nil {
		return Info{}, err
	}
	select {
	case decodes <- struct{}{}:
		defer func() { <-decodes }()
	case <-ctx.Done():
		return Info{}, ctx.Err()
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return Info{}, refuse("the PNG image could not be decoded")
	}
	// defence only: Go's decoder sizes the image by the header, which was checked above
	if bd := img.Bounds(); bd.Min.X != 0 || bd.Min.Y != 0 || bd.Dx() != cfg.Width || bd.Dy() != cfg.Height {
		return Info{}, refuse("the PNG image is not the size its header says")
	}
	return Info{Width: cfg.Width, Height: cfg.Height}, nil
}

// fixed are the small colour and physical chunks allowed, with their exact lengths (bKGD's by the
// colour type, below), and whether each must come before PLTE.
var fixed = map[string]struct {
	length     int
	beforePLTE bool
}{
	"sRGB": {1, true}, "gAMA": {4, true}, "cHRM": {32, true}, "pHYs": {9, false},
}

// refused are chunks named in a refusal: the ones an exporter commonly writes.
var refused = map[string]string{
	"iCCP": "a colour profile (iCCP)", "tEXt": "text (tEXt)", "zTXt": "text (zTXt)", "iTXt": "text (iTXt)", "eXIf": "Exif data (eXIf)",
	"acTL": "animation (acTL)", "fcTL": "animation (fcTL)", "fdAT": "animation (fdAT)", "sPLT": "a suggested palette (sPLT)",
}

// chunks checks the signature and the chunks, and returns the IDAT chunks' data concatenated.
func chunks(b []byte) ([]byte, error) {
	if !bytes.HasPrefix(b, signature) {
		return nil, refuse("the icon is not a PNG file")
	}
	seen := map[string]bool{}
	var colourType byte
	var idat []byte
	ended := false
	// before refuses a chunk of the image's header after the image data: every chunk allowed but IDAT
	// and IEND comes before the first IDAT. So the IDAT chunks are consecutive too: whatever came
	// between two of them is refused here, or is IEND, after which nothing may come.
	before := func(what string) error {
		if seen["IDAT"] {
			return refuse("the chunk %s comes after the image data (IDAT); it must come before", what)
		}
		return nil
	}
	for pos := len(signature); pos < len(b); {
		if ended {
			return nil, refuse("the PNG has bytes after IEND")
		}
		if len(b)-pos < 12 {
			return nil, refuse("the PNG is truncated")
		}
		n := binary.BigEndian.Uint32(b[pos:])
		if n > uint32(len(b)-pos-12) {
			return nil, refuse("the PNG is truncated")
		}
		typ := string(b[pos+4 : pos+8])
		data := b[pos+8 : pos+8+int(n)]
		if crc32.ChecksumIEEE(b[pos+4:pos+8+int(n)]) != binary.BigEndian.Uint32(b[pos+8+int(n):]) {
			return nil, refuse("a PNG chunk's checksum does not match: the file is corrupt")
		}
		first := pos == len(signature)
		pos += 12 + int(n)
		if first && typ != "IHDR" {
			return nil, refuse("the PNG does not start with its header (IHDR)")
		}
		if typ != "IDAT" && seen[typ] {
			return nil, refuse("the PNG has the chunk %s more than once", typ)
		}
		switch typ {
		case "IHDR":
			if len(data) != 13 {
				return nil, refuse("the PNG header (IHDR) has the wrong length")
			}
			colourType = data[9]
		case "PLTE":
			if err := before(typ); err != nil {
				return nil, err
			}
			if seen["tRNS"] || seen["bKGD"] {
				return nil, refuse("the palette (PLTE) comes after tRNS or bKGD; it must come before them")
			}
		case "tRNS", "bKGD":
			if err := before(typ); err != nil {
				return nil, err
			}
			if colourType == 3 && !seen["PLTE"] {
				return nil, refuse("the chunk %s comes before the palette (PLTE); it must come after it", typ)
			}
			if typ == "bKGD" {
				want := map[byte]int{0: 2, 4: 2, 2: 6, 6: 6, 3: 1}[colourType]
				if len(data) != want {
					return nil, refuse("the chunk bKGD has the wrong length for the colour type")
				}
			}
		case "sRGB", "gAMA", "cHRM", "pHYs":
			if err := before(typ); err != nil {
				return nil, err
			}
			f := fixed[typ]
			if len(data) != f.length {
				return nil, refuse("the chunk %s has the wrong length (%d bytes, not %d)", typ, len(data), f.length)
			}
			if f.beforePLTE && seen["PLTE"] {
				return nil, refuse("the chunk %s comes after the palette (PLTE); it must come before it", typ)
			}
		case "IDAT":
			idat = append(idat, data...)
		case "IEND":
			if len(data) != 0 {
				return nil, refuse("the PNG's end (IEND) is not empty")
			}
			if !seen["IDAT"] {
				return nil, refuse("the PNG has no image data (IDAT)")
			}
			ended = true
		default:
			if what, ok := refused[typ]; ok {
				return nil, refuse("the PNG carries %s, which an icon may not; strip it (oxipng --strip all, pngcrush -rem allb)", what)
			}
			// an unknown chunk is not named: its type is four bytes the sender chose, and a refusal is
			// written into answers and logs
			return nil, refuse("the PNG carries a chunk an icon may not; strip it (oxipng --strip all, pngcrush -rem allb)")
		}
		seen[typ] = true
	}
	if !ended {
		return nil, refuse("the PNG has no end (IEND): the file is truncated")
	}
	return idat, nil
}

// zlibEnd checks the image data is one zlib stream that ends exactly at the last IDAT's last byte:
// Go's decoder ignores what follows the stream. The data read is bounded (maxRaw), and the header's
// size was checked before.
func zlibEnd(idat []byte, maxRaw int64) error {
	br := bytes.NewReader(idat) // an io.ByteReader: zlib reads no byte past its stream
	zr, err := zlib.NewReader(br)
	if err != nil {
		return refuse("the PNG's image data is not a zlib stream")
	}
	n, err := io.Copy(io.Discard, io.LimitReader(zr, maxRaw+1))
	if err != nil {
		return refuse("the PNG's image data is corrupt")
	}
	if n > maxRaw {
		return refuse("the PNG's image data is larger than its size allows")
	}
	if br.Len() != 0 {
		return refuse("the PNG's image data (IDAT) goes on past its zlib stream's end")
	}
	return nil
}
