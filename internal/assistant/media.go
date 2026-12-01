package assistant

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif" // register GIF decoder for image.Decode
	"image/jpeg"
	_ "image/png" // register PNG decoder for image.Decode
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	maxVisionImageBytes       = 4 * 1024 * 1024
	maxVisionImageDim         = 1568
	maxVisionImagesPerMessage = 4
	maxVisionImagesPerBatch   = 6
	maxVisionPDFPages         = 4
	maxVisionVideoFrames      = 4
)

var reVideoTimestamp = regexp.MustCompile(`^(?:\d{1,2}:)?(?:\d{1,2}:)?\d{1,3}(?:\.\d{1,3})?$`)

func normalizeMIMEType(raw string) string {
	return strings.ToLower(strings.TrimSpace(strings.Split(raw, ";")[0]))
}

func encodeImageFileDataURI(absPath, mimeHint string, maxFileBytes int64) (dataURI, outMIME string, sizeBytes int64, err error) {
	f, err := os.Open(absPath)
	if err != nil {
		return "", "", 0, err
	}
	defer func() { _ = f.Close() }()
	return encodeImageFromReader(f, absPath, mimeHint, maxFileBytes)
}

func encodeImageFromReader(r io.Reader, nameHint, mimeHint string, maxFileBytes int64) (dataURI, outMIME string, sizeBytes int64, err error) {
	if maxFileBytes <= 0 {
		maxFileBytes = DefaultSandboxMaxFileMB * 1024 * 1024
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxFileBytes+1))
	if err != nil {
		return "", "", 0, err
	}
	if int64(len(raw)) > maxFileBytes {
		return "", "", 0, newErr(fmt.Sprintf("image exceeds %d MB read limit", maxFileBytes/(1024*1024)), http.StatusRequestEntityTooLarge)
	}
	dataURI, outMIME, err = encodeImageBytesDataURI(raw, cmpMIMEType(mimeHint, nameHint, raw))
	if err != nil {
		return "", "", int64(len(raw)), err
	}
	return dataURI, outMIME, int64(len(raw)), nil
}

func cmpMIMEType(mimeHint, name string, sample []byte) string {
	hint := normalizeMIMEType(mimeHint)
	if isSafeInlineImageMIME(hint) {
		return hint
	}
	return normalizeMIMEType(detectFileMIME(name, mimeHint, sample))
}

func encodeImageBytesDataURI(raw []byte, mimeHint string) (dataURI, outMIME string, err error) {
	if len(raw) == 0 {
		return "", "", newErr("image file is empty", http.StatusBadRequest)
	}
	mimeType := normalizeMIMEType(mimeHint)
	if !isSafeInlineImageMIME(mimeType) {
		mimeType = normalizeMIMEType(http.DetectContentType(raw))
	}
	if !isSafeInlineImageMIME(mimeType) {
		return "", "", newErr(fmt.Sprintf("unsupported image MIME type %q", mimeType), http.StatusBadRequest)
	}

	outBytes := raw
	outMIME = mimeType

	cfg, _, cfgErr := image.DecodeConfig(bytes.NewReader(raw))
	needsScale := cfgErr == nil && (cfg.Width > maxVisionImageDim || cfg.Height > maxVisionImageDim)
	if len(outBytes) > maxVisionImageBytes || needsScale {
		if mimeType == "image/webp" {
			return "", "", newErr("webp image exceeds vision size/dimension limit and cannot be downscaled", http.StatusRequestEntityTooLarge)
		}
		img, _, decErr := image.Decode(bytes.NewReader(raw))
		if decErr != nil {
			if len(outBytes) > maxVisionImageBytes {
				return "", "", fmt.Errorf("image exceeds %d MB limit and failed to decode for resize: %w", maxVisionImageBytes/(1024*1024), decErr)
			}
		} else {
			resized := downscaleImageNearest(img, maxVisionImageDim)
			var buf bytes.Buffer
			if encErr := jpeg.Encode(&buf, resized, &jpeg.Options{Quality: 85}); encErr != nil {
				return "", "", fmt.Errorf("re-encode resized image: %w", encErr)
			}
			if buf.Len() > maxVisionImageBytes {
				buf.Reset()
				if encErr := jpeg.Encode(&buf, downscaleImageNearest(resized, 1024), &jpeg.Options{Quality: 75}); encErr != nil {
					return "", "", fmt.Errorf("re-encode compressed image: %w", encErr)
				}
			}
			outBytes = buf.Bytes()
			outMIME = "image/jpeg"
		}
	}
	if len(outBytes) > maxVisionImageBytes {
		return "", "", newErr(fmt.Sprintf("encoded image exceeds %d MB limit", maxVisionImageBytes/(1024*1024)), http.StatusRequestEntityTooLarge)
	}
	return "data:" + outMIME + ";base64," + base64.StdEncoding.EncodeToString(outBytes), outMIME, nil
}

func downscaleImageNearest(src image.Image, maxDim int) image.Image {
	b := src.Bounds()
	w := b.Dx()
	h := b.Dy()
	if w <= 0 || h <= 0 {
		return src
	}
	if w <= maxDim && h <= maxDim {
		return src
	}
	var dstW, dstH int
	if w >= h {
		dstW = maxDim
		dstH = max(1, (h*maxDim)/w)
	} else {
		dstH = maxDim
		dstW = max(1, (w*maxDim)/h)
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	for y := range dstH {
		sy := b.Min.Y + (y*h)/dstH
		for x := range dstW {
			sx := b.Min.X + (x*w)/dstW
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}

func parsePageRanges(spec string, maxPages int) ([]int, error) {
	if maxPages <= 0 {
		maxPages = maxVisionPDFPages
	}
	clean := strings.TrimSpace(spec)
	if clean == "" {
		return []int{1, 2}, nil
	}
	seen := make(map[int]struct{})
	var pages []int
	for part := range strings.SplitSeq(clean, ",") {
		tok := strings.TrimSpace(part)
		if tok == "" {
			return nil, newErr(fmt.Sprintf("invalid empty page selector in %q", spec), http.StatusBadRequest)
		}
		if startStr, endStr, isRange := strings.Cut(tok, "-"); isRange {
			start, err1 := strconv.Atoi(strings.TrimSpace(startStr))
			end, err2 := strconv.Atoi(strings.TrimSpace(endStr))
			if err1 != nil || err2 != nil || start <= 0 || end < start || end > 10000 {
				return nil, newErr(fmt.Sprintf("invalid page range %q", tok), http.StatusBadRequest)
			}
			for p := start; p <= end; p++ {
				if _, ok := seen[p]; ok {
					continue
				}
				seen[p] = struct{}{}
				pages = append(pages, p)
				if len(pages) >= maxPages {
					slices.Sort(pages)
					return pages, nil
				}
			}
			continue
		}
		p, err := strconv.Atoi(tok)
		if err != nil || p <= 0 || p > 10000 {
			return nil, newErr(fmt.Sprintf("invalid page number %q", tok), http.StatusBadRequest)
		}
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			pages = append(pages, p)
			if len(pages) >= maxPages {
				slices.Sort(pages)
				return pages, nil
			}
		}
	}
	if len(pages) == 0 {
		return nil, newErr("no pages selected", http.StatusBadRequest)
	}
	slices.Sort(pages)
	return pages, nil
}

func validateVideoTimestamps(ts []string, maxFrames int) ([]string, error) {
	if maxFrames <= 0 {
		maxFrames = maxVisionVideoFrames
	}
	if len(ts) == 0 {
		return []string{"00:00:01"}, nil
	}
	var out []string
	for _, raw := range ts {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			continue
		}
		if !reVideoTimestamp.MatchString(clean) {
			return nil, newErr(fmt.Sprintf("invalid video timestamp %q (expected SS, MM:SS, or HH:MM:SS)", raw), http.StatusBadRequest)
		}
		out = append(out, clean)
		if len(out) >= maxFrames {
			break
		}
	}
	if len(out) == 0 {
		return []string{"00:00:01"}, nil
	}
	return out, nil
}

func countVisionImageParts(parts []ContentPart) int {
	n := 0
	for _, p := range parts {
		if p.Type == "image_url" || p.ImageURL != nil {
			n++
		}
	}
	return n
}

func appendVisionMediaParts(dst *[]ContentPart, src []ContentPart) {
	if dst == nil || len(src) == 0 {
		return
	}
	cur := countVisionImageParts(*dst)
	for i := 0; i < len(src) && cur < maxVisionImagesPerBatch; i++ {
		p := src[i]
		if p.Type == "image_url" || p.ImageURL != nil {
			*dst = append(*dst, p)
			cur++
			continue
		}
		// Keep text caption only if an image follows it in src.
		if i+1 < len(src) && (src[i+1].Type == "image_url" || src[i+1].ImageURL != nil) {
			*dst = append(*dst, p)
		}
	}
}
