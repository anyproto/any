// Package qr renders compact UTF-8 half-block QR codes for terminal output.
package qr

import (
	"errors"
	"strings"

	rscqr "rsc.io/qr"
)

const quietZoneModules = 2

// RenderTerminal encodes text in uppercase QR Alphanumeric-compatible form
// (error-correction level L) with a 2-module quiet zone and packs two rows per
// terminal line using UTF-8 half-block glyphs. Light modules and the quiet zone
// use the terminal foreground color so dark terminals remain scannable.
func RenderTerminal(text string) (string, error) {
	if text == "" {
		return "", errors.New("qr: text is required")
	}
	code, err := rscqr.Encode(strings.ToUpper(text), rscqr.L)
	if err != nil {
		return "", err
	}
	total := code.Size + 2*quietZoneModules
	isLight := func(x, y int) bool {
		mx, my := x-quietZoneModules, y-quietZoneModules
		if mx < 0 || my < 0 || mx >= code.Size || my >= code.Size {
			return true
		}
		return !code.Black(mx, my)
	}

	var b strings.Builder
	rows := (total + 1) / 2
	b.Grow(rows * (total*3 + 1))
	for y := 0; y < total; y += 2 {
		for x := range total {
			top := isLight(x, y)
			bot := true
			if y+1 < total {
				bot = isLight(x, y+1)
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
