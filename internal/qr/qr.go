// Package qr renders compact UTF-8 half-block QR codes for terminal output.
package qr

import (
	"errors"
	"strconv"
	"strings"

	rscqr "rsc.io/qr"
)

const quietZoneModules = 2

// DetectLightTerminal reports whether a COLORFGBG value (such as "0;15" or
// "0;default;15") indicates a light terminal background (ANSI colors 7 or 15).
func DetectLightTerminal(colorfgbg string) bool {
	parts := strings.Split(colorfgbg, ";")
	if len(parts) < 2 {
		return false
	}
	bg, err := strconv.Atoi(strings.TrimSpace(parts[len(parts)-1]))
	if err != nil {
		return false
	}
	return bg == 7 || bg == 15
}

// RenderTerminal encodes text in uppercase QR Alphanumeric-compatible form
// (error-correction level L) with a 2-module quiet zone and packs two rows per
// terminal line using UTF-8 half-block glyphs. Light modules and the quiet zone
// use the terminal foreground color so dark terminals remain scannable.
func RenderTerminal(text string) (string, error) {
	return RenderTerminalForTheme(text, false)
}

// RenderTerminalForTheme renders a compact half-block QR code. When invert is
// false (dark terminal), foreground glyphs paint light modules and the quiet
// zone; when invert is true (light terminal), foreground glyphs paint dark
// modules and spaces leave the light background as the quiet zone.
func RenderTerminalForTheme(text string, invert bool) (string, error) {
	if text == "" {
		return "", errors.New("qr: text is required")
	}
	code, err := rscqr.Encode(strings.ToUpper(text), rscqr.L)
	if err != nil {
		return "", err
	}
	total := code.Size + 2*quietZoneModules
	fgPixel := func(x, y int) bool {
		mx, my := x-quietZoneModules, y-quietZoneModules
		isDark := mx >= 0 && my >= 0 && mx < code.Size && my < code.Size && code.Black(mx, my)
		if invert {
			return isDark
		}
		return !isDark
	}

	var b strings.Builder
	rows := (total + 1) / 2
	b.Grow(rows * (total*3 + 1))
	for y := 0; y < total; y += 2 {
		for x := range total {
			top := fgPixel(x, y)
			bot := !invert
			if y+1 < total {
				bot = fgPixel(x, y+1)
			}
			switch {
			case top && bot:
				b.WriteRune('█')
			case top && !bot:
				b.WriteRune('▀')
			case !top && bot:
				b.WriteRune('▄')
			default:
				b.WriteByte(' ')
			}
		}
		b.WriteByte('\n')
	}
	return b.String(), nil
}
