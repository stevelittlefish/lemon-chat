package server

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"log"
	"os"
	"path/filepath"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/stevelittlefish/lemon-chat/internal/store"
)

// Images are sent to the model inline as base64 data URLs, and every image in
// a conversation is resent on every turn. Full-size uploads quickly push the
// request body past what model servers accept (Gufo answers 413), and vision
// encoders work at far lower resolution anyway. So an image that is larger
// than these limits is sent as a smaller JPEG; the original stays on disk and
// is what the chat shows.
const (
	// modelImageMaxSide caps the longest side sent to the model.
	modelImageMaxSide = 1600
	// modelImageMaxBytes: an image file above this is re-encoded even when its
	// dimensions are fine. It is generous so that most screenshots stay
	// lossless PNG (JPEG blurs small text); only genuinely heavy files shrink.
	modelImageMaxBytes = 3 << 20
	// modelImageMaxPixels guards decoding: a small file can declare enormous
	// dimensions and make image.Decode allocate gigabytes.
	modelImageMaxPixels = 64_000_000
	modelImageQuality   = 85
)

// imageDataURL returns a base64 data URL for an image attachment, suitable for
// a chat-completions image_url content part. Images within the limits above are
// sent as they are; larger ones are sent as a downscaled JPEG, cached beside the
// original (attachments/<id>/model-<side>.jpg) so later turns reuse it. The
// cache lives in the attachment's own directory, which is removed with it.
func (s *Server) imageDataURL(att *store.Attachment) (string, error) {
	path := filepath.Join(s.cfg.Server.DataDir, att.DiskPath)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	mimeType := att.MimeType
	if needsModelResize(data) {
		if small, err := cachedModelImage(path, data); err == nil {
			data, mimeType = small, "image/jpeg"
		} else {
			// Send the original: many servers still accept it, and a request
			// that is too large fails visibly, whereas dropping the image
			// would silently hide it from the model.
			log.Printf("imageDataURL: attachment id=%d: could not shrink for the model, sending original: %v", att.ID, err)
		}
	}
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

// needsModelResize reports whether an image is over the byte or size limit.
// Files whose header can't be read are left alone.
func needsModelResize(data []byte) bool {
	if len(data) > modelImageMaxBytes {
		return true
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return false
	}
	return max(cfg.Width, cfg.Height) > modelImageMaxSide
}

// cachedModelImage returns the model-sized JPEG for the original at path,
// creating it on first use. The side length is in the file name, so changing
// modelImageMaxSide makes fresh copies rather than reusing stale ones.
func cachedModelImage(path string, data []byte) ([]byte, error) {
	cache := filepath.Join(filepath.Dir(path), fmt.Sprintf("model-%d.jpg", modelImageMaxSide))
	if b, err := os.ReadFile(cache); err == nil && len(b) > 0 {
		return b, nil
	}
	small, err := shrinkImageForModel(data)
	if err != nil {
		return nil, err
	}
	// Write to a temp file and rename, so a concurrent request never reads a
	// half-written cache. A failed cache write only costs a re-encode next time.
	if tmp, err := os.CreateTemp(filepath.Dir(path), ".model-*.tmp"); err == nil {
		_, werr := tmp.Write(small)
		cerr := tmp.Close()
		if werr != nil || cerr != nil || os.Rename(tmp.Name(), cache) != nil {
			os.Remove(tmp.Name())
		}
	}
	return small, nil
}

// shrinkImageForModel decodes an image, scales it so the longest side is at
// most modelImageMaxSide (never upscaling), flattens any transparency onto
// white, and encodes it as JPEG. Animated GIFs become their first frame.
func shrinkImageForModel(data []byte) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > modelImageMaxPixels {
		return nil, fmt.Errorf("image dimensions %d×%d are too large", cfg.Width, cfg.Height)
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}

	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if longest := max(w, h); longest > modelImageMaxSide {
		w = max(1, w*modelImageMaxSide/longest)
		h = max(1, h*modelImageMaxSide/longest)
	}

	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: modelImageQuality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
