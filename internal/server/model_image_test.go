package server

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevelittlefish/lemon-chat/internal/config"
	"github.com/stevelittlefish/lemon-chat/internal/store"
)

// noisyImage makes an image that compresses badly, so its file is large.
func noisyImage(w, h int, transparent bool) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewSource(1))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			a := uint8(255)
			if transparent && x < w/2 {
				a = 0
			}
			img.SetNRGBA(x, y, color.NRGBA{uint8(r.Intn(256)), uint8(r.Intn(256)), uint8(r.Intn(256)), a})
		}
	}
	return img
}

// writeAttachment stores data as attachments/<dir>/<name> and returns the
// server and attachment that point at it.
func writeAttachment(t *testing.T, dir, name, mime string, data []byte) (*Server, *store.Attachment, string) {
	t.Helper()
	dataDir := t.TempDir()
	abs := filepath.Join(dataDir, "attachments", dir)
	if err := os.MkdirAll(abs, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(abs, name), data, 0644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Server.DataDir = dataDir
	att := &store.Attachment{ID: 1, MimeType: mime, DiskPath: filepath.Join("attachments", dir, name)}
	return &Server{cfg: cfg}, att, abs
}

func decodeDataURL(t *testing.T, url string) (string, []byte, image.Image) {
	t.Helper()
	mime, b64, ok := strings.Cut(strings.TrimPrefix(url, "data:"), ";base64,")
	if !ok {
		t.Fatalf("not a base64 data URL: %.60s", url)
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatal(err)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return mime, raw, img
}

// A 1024×1024 transparent PNG (the logo case) is within the size limit but
// over the byte limit: it is sent as a same-size JPEG flattened onto white,
// and the JPEG is cached beside the original.
func TestImageDataURLReencodesLargePNG(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, noisyImage(1024, 1024, true)); err != nil {
		t.Fatal(err)
	}
	if buf.Len() <= modelImageMaxBytes {
		t.Fatalf("test image is only %d bytes", buf.Len())
	}
	s, att, dir := writeAttachment(t, "a", "upload.png", "image/png", buf.Bytes())

	url, err := s.imageDataURL(att)
	if err != nil {
		t.Fatal(err)
	}
	mime, raw, img := decodeDataURL(t, url)
	if mime != "image/jpeg" || img.Bounds().Dx() != 1024 || img.Bounds().Dy() != 1024 {
		t.Fatalf("got %s %v", mime, img.Bounds())
	}
	if len(raw) >= buf.Len() {
		t.Fatalf("re-encoded image (%d bytes) is not smaller than the original (%d)", len(raw), buf.Len())
	}
	// The transparent half is flattened onto white, not black.
	if r, g, b, _ := img.At(10, 10).RGBA(); r>>8 < 200 || g>>8 < 200 || b>>8 < 200 {
		t.Fatalf("transparent area = %d,%d,%d, want near white", r>>8, g>>8, b>>8)
	}
	if _, err := os.Stat(filepath.Join(dir, "model-1600.jpg")); err != nil {
		t.Fatalf("cache not written: %v", err)
	}
	again, err := s.imageDataURL(att)
	if err != nil || again != url {
		t.Fatalf("second call did not reuse the cache (err=%v)", err)
	}
}

func TestImageDataURLDownscalesOversizedImage(t *testing.T) {
	// Flat colour keeps the file small, so only the dimensions trigger it.
	img := image.NewRGBA(image.Rect(0, 0, 4000, 2000))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	s, att, _ := writeAttachment(t, "b", "upload.jpg", "image/jpeg", buf.Bytes())
	url, err := s.imageDataURL(att)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, got := decodeDataURL(t, url); got.Bounds().Dx() != 1600 || got.Bounds().Dy() != 800 {
		t.Fatalf("got %v, want 1600×800", got.Bounds())
	}
}

func TestImageDataURLLeavesSmallImageAlone(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, noisyImage(64, 64, true)); err != nil {
		t.Fatal(err)
	}
	s, att, dir := writeAttachment(t, "c", "upload.png", "image/png", buf.Bytes())
	url, err := s.imageDataURL(att)
	if err != nil {
		t.Fatal(err)
	}
	if want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()); url != want {
		t.Fatal("small image was changed")
	}
	if _, err := os.Stat(filepath.Join(dir, "model-1600.jpg")); err == nil {
		t.Fatal("small image should not be cached")
	}
}

// An image that can't be shrunk (here: dimensions over the decode guard) is
// sent as it is rather than dropped.
func TestImageDataURLFallsBackToOriginal(t *testing.T) {
	// A PNG header claiming 10000×10000 with junk after it: over the pixel
	// guard, and over the byte limit so a resize is attempted.
	var buf bytes.Buffer
	png.Encode(&buf, image.NewGray(image.Rect(0, 0, 1, 1))) //nolint:errcheck
	data := buf.Bytes()
	// IHDR width/height are bytes 16–23.
	copy(data[16:24], []byte{0, 0, 0x27, 0x10, 0, 0, 0x27, 0x10})
	data = append(data, make([]byte, modelImageMaxBytes)...)
	s, att, _ := writeAttachment(t, "d", "upload.png", "image/png", data)
	url, err := s.imageDataURL(att)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(url, "data:image/png;base64,") {
		t.Fatalf("want the original PNG, got %.40s", url)
	}
}
