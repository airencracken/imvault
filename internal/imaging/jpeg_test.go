// SPDX-License-Identifier: AGPL-3.0-or-later

package imaging

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/disintegration/imaging"
)

// heldJPEG is a photo with four different corners and an EXIF orientation.
func heldJPEG(t testing.TB, width, height int, held uint16, order binary.AppendByteOrder) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	corners := []color.RGBA{{220, 20, 20, 255}, {20, 200, 20, 255}, {20, 20, 220, 255}, {230, 230, 20, 255}}
	for y := range height {
		for x := range width {
			img.SetRGBA(x, y, corners[2*(2*y/height)+2*x/width])
		}
	}
	var plain bytes.Buffer
	if err := jpeg.Encode(&plain, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	tiff := []byte("II*\x00")
	if order.String() == "BigEndian" {
		tiff = []byte("MM\x00*")
	}
	tiff = order.AppendUint32(tiff, 8)
	tiff = order.AppendUint16(tiff, 2)
	for _, tag := range [][2]uint16{{0x0100, 7}, {0x0112, held}} {
		tiff = order.AppendUint16(tiff, tag[0])
		tiff = order.AppendUint16(tiff, 3)
		tiff = order.AppendUint32(tiff, 1)
		tiff = order.AppendUint16(tiff, tag[1])
		tiff = order.AppendUint16(tiff, 0)
	}
	segment := append([]byte("Exif\x00\x00"), tiff...)
	out := binary.BigEndian.AppendUint16([]byte{0xff, 0xd8, 0xff, 0xe1}, uint16(len(segment)+2))
	return append(append(out, segment...), plain.Bytes()[2:]...)
}

func near(a, b color.Color) bool {
	r1, g1, b1, _ := a.RGBA()
	r2, g2, b2, _ := b.RGBA()
	for _, pair := range [][2]uint32{{r1, r2}, {g1, g2}, {b1, b2}} {
		if max(pair[0], pair[1])-min(pair[0], pair[1]) > 30<<8 {
			return false
		}
	}
	return true
}

func sameCorners(t *testing.T, got, want image.Image) {
	t.Helper()
	if got.Bounds().Size() != want.Bounds().Size() {
		t.Fatalf("size %v, want %v", got.Bounds(), want.Bounds())
	}
	w, h := got.Bounds().Dx(), got.Bounds().Dy()
	for _, at := range [][2]int{{w / 8, h / 8}, {w - w/8, h / 8}, {w / 8, h - h/8}, {w - w/8, h - h/8}} {
		if !near(got.At(at[0], at[1]), want.At(at[0], at[1])) {
			t.Errorf("at %v: %v, want %v", at, got.At(at[0], at[1]), want.At(at[0], at[1]))
		}
	}
}

// Every way of holding a camera ends as the same picture the imaging library
// makes by turning the whole photo first.
func TestEveryOrientationEndsUpright(t *testing.T) {
	for _, order := range []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian} {
		for held := range uint16(10) {
			data := heldJPEG(t, 96, 64, held, order)
			whole, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
			if err != nil {
				t.Fatal(err)
			}
			result, err := Process(bytes.NewReader(data), Options{ThumbMax: 48, PreviewMax: 80, JPEGQuality: 95})
			if err != nil {
				t.Fatal(err)
			}
			if result.Width != whole.Bounds().Dx() || result.Height != whole.Bounds().Dy() {
				t.Errorf("orientation %d: %dx%d", held, result.Width, result.Height)
			}
			for limit, rendition := range map[int]Rendition{48: result.Thumb, 80: result.Preview} {
				got, _, err := image.Decode(bytes.NewReader(rendition.Data))
				if err != nil {
					t.Fatal(err)
				}
				sameCorners(t, got, imaging.Fit(whole, limit, limit, imaging.Lanczos))
			}
			turn := whole
			for degrees := 0; degrees < 360; degrees += 90 {
				rotated, err := Rotate(bytes.NewReader(data), degrees, 95, true)
				if err != nil {
					t.Fatal(err)
				}
				got, err := png.Decode(bytes.NewReader(rotated.Data))
				if err != nil {
					t.Fatal(err)
				}
				sameCorners(t, got, turn)
				turn = imaging.Rotate270(turn)
			}
		}
	}
}

// resized rewrites the size in a JPEG or PNG header, so a limit can be tested
// without making the pixels.
func resized(data []byte, width, height int) []byte {
	data = slices.Clone(data)
	if bytes.HasPrefix(data, []byte("\x89PNG")) {
		binary.BigEndian.PutUint32(data[16:], uint32(width))
		binary.BigEndian.PutUint32(data[20:], uint32(height))
		return data
	}
	at := bytes.Index(data, []byte{0xff, 0xc0, 0, 17, 8})
	binary.BigEndian.PutUint16(data[at+5:], uint16(height))
	binary.BigEndian.PutUint16(data[at+7:], uint16(width))
	return data
}

func TestPhoneSizedPhotosFitTheLimit(t *testing.T) {
	photo := heldJPEG(t, 32, 32, 6, binary.BigEndian)
	progressive := bytes.Replace(resized(photo, 5713, 4400), []byte{0xff, 0xc0, 0, 17}, []byte{0xff, 0xc2, 0, 17}, 1)
	hidden := slices.Concat([]byte{0xff, 0xd8, 0xff, 0xe0, 0, 2, 0}, resized(photo, 7000, 7000)[2:])
	for _, test := range []struct {
		name string
		data []byte
		ok   bool
	}{
		{"24 megapixel phone", resized(photo, 5712, 4284), true},
		{"48 megapixel phone", resized(photo, 8064, 6048), true},
		{"50 megapixel phone", resized(photo, 8160, 6144), true},
		{"past the photo limit", resized(photo, 8160, 6300), false},
		{"one long side", resized(photo, 65535, 800), false},
		{"progressive past the general limit", progressive, false},
		{"a header that cannot be followed", hidden, false},
	} {
		_, _, err := checkPhoto(bytes.NewReader(test.data))
		if (err == nil) != test.ok {
			t.Errorf("%s: %v", test.name, err)
		}
	}
	if err := CheckDimensions(5712, 4284); err != nil {
		t.Error(err)
	}
	if err := CheckDimensions(5712, 4400); err == nil || !strings.Contains(err.Error(), "25 megapixels") {
		t.Errorf("the refusal does not name the limit: %v", err)
	}
}

func FuzzJPEGHeader(f *testing.F) {
	f.Add(heldJPEG(f, 16, 8, 6, binary.LittleEndian))
	f.Add([]byte{0xff, 0xd8, 0xff, 0xe1, 0, 2})
	f.Add([]byte("\xff\xd8\xff\xe1\x00\x16Exif\x00\x00MM\x00*\xff\xff\xff\xff\x00\x01"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if held := readJPEGHeader(bytes.NewReader(data)).orientation; held < 0 || held > 8 {
			t.Fatalf("orientation %d", held)
		}
	})
}

// A sideways 50 megapixel photo must not cost a second copy of its pixels.
func TestLargePhotoMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("decodes 50 megapixels")
	}
	var data bytes.Buffer
	if err := jpeg.Encode(&data, image.NewYCbCr(image.Rect(0, 0, 8160, 6144), image.YCbCrSubsampleRatio420), nil); err != nil {
		t.Fatal(err)
	}
	exif := heldJPEG(t, 16, 16, 6, binary.BigEndian)
	photo := slices.Concat(exif[:bytes.Index(exif, []byte{0xff, 0xdb})], data.Bytes()[2:])
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	result, err := Process(bytes.NewReader(photo), Options{ThumbMax: 480, PreviewMax: 1600, JPEGQuality: 85})
	runtime.ReadMemStats(&after)
	if err != nil || result.Width != 6144 || result.Height != 8160 {
		t.Fatalf("%+v %v", result, err)
	}
	if used := (after.TotalAlloc - before.TotalAlloc) >> 20; used > 200 {
		t.Errorf("processing allocated %d MiB in all", used)
	} else {
		t.Logf("processing allocated %d MiB in all", used)
	}
}
