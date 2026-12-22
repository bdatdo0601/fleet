// Package qr renders scannable QR codes using Unicode half-blocks for terminal output.
package qr

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	qrcode "github.com/skip2/go-qrcode"
)

const quietZone = 2

// RenderPNGDataURI encodes content as a PNG QR code and returns a data URI string.
func RenderPNGDataURI(content string, size int) (string, error) {
	if strings.TrimSpace(content) == "" {
		return "", errors.New("qr content must not be empty")
	}
	if size <= 0 {
		size = 256
	}
	level := qrcode.Medium
	if len(content) > 1000 {
		level = qrcode.Low
	}
	pngBytes, err := qrcode.Encode(content, level, size)
	if err != nil {
		return "", fmt.Errorf("encode qr png: %w", err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes), nil
}

// RenderTerminal encodes content as a QR code using Unicode half-block characters.
// When useANSI is true, each line is wrapped in black-on-white ANSI colors for dark or light terminals.
func RenderTerminal(content string, useANSI bool) (string, error) {
	if strings.TrimSpace(content) == "" {
		return "", errors.New("qr content must not be empty")
	}
	level := qrcode.Medium
	if len(content) > 1000 {
		level = qrcode.Low
	}
	q, err := qrcode.New(content, level)
	if err != nil {
		return "", fmt.Errorf("encode qr: %w", err)
	}
	q.DisableBorder = true
	bm := q.Bitmap()
	if len(bm) == 0 || len(bm[0]) == 0 {
		return "", errors.New("encoded qr bitmap is empty")
	}

	rows := len(bm)
	cols := len(bm[0])
	height := rows + 2*quietZone
	width := cols + 2*quietZone
	isDark := func(x, y int) bool {
		by := y - quietZone
		bx := x - quietZone
		if by < 0 || by >= rows || bx < 0 || bx >= cols {
			return false
		}
		return bm[by][bx]
	}

	var b strings.Builder
	for y := 0; y < height; y += 2 {
		if useANSI {
			b.WriteString("\x1b[30;47m")
		}
		for x := range width {
			top := isDark(x, y)
			bot := y+1 < height && isDark(x, y+1)
			switch {
			case top && bot:
				b.WriteRune('█')
			case top:
				b.WriteRune('▀')
			case bot:
				b.WriteRune('▄')
			default:
				b.WriteRune(' ')
			}
		}
		if useANSI {
			b.WriteString("\x1b[0m")
		}
		b.WriteByte('\n')
	}
	return b.String(), nil
}
