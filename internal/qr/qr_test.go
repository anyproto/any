package qr

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	rscqr "rsc.io/qr"
)

func TestRenderTerminal_DimensionsAndModuleRoundTrip(t *testing.T) {
	// Typical 136-character ANYPAIR1 pairing token (QR Alphanumeric Version 5-L = 37x37).
	token := "ANYPAIR1" + strings.Repeat("ABCDEFGH23456789", 8)
	require.Len(t, token, 136)

	out, err := RenderTerminal(token)
	require.NoError(t, err)

	// Case-insensitive input produces identical uppercase QR rendering.
	outLower, err := RenderTerminal(strings.ToLower(token))
	require.NoError(t, err)
	assert.Equal(t, out, outLower)

	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	require.LessOrEqual(t, len(lines), 24, "QR must fit in 80x24 terminal height")
	assert.Equal(t, 21, len(lines))
	for _, line := range lines {
		w := utf8.RuneCountInString(line)
		require.LessOrEqual(t, w, 80, "QR must fit in 80x24 terminal width")
		assert.Equal(t, 41, w)
	}

	// Unpack half-blocks back into the raw module grid and verify exact equality
	// with rsc.io/qr's encoded matrix plus 2-module light quiet zone.
	want, err := rscqr.Encode(strings.ToUpper(token), rscqr.L)
	require.NoError(t, err)
	total := want.Size + 2*quietZoneModules
	require.Equal(t, 37, want.Size)

	decodedDark := make([][]bool, total)
	for y := range total {
		decodedDark[y] = make([]bool, total)
	}
	for rowIdx, line := range lines {
		runes := []rune(line)
		require.Len(t, runes, total)
		yTop := rowIdx * 2
		yBot := yTop + 1
		for x, r := range runes {
			var topLight, botLight bool
			switch r {
			case '█':
				topLight, botLight = true, true
			case '▀':
				topLight, botLight = true, false
			case '▄':
				topLight, botLight = false, true
			case ' ':
				topLight, botLight = false, false
			default:
				require.Failf(t, "unexpected glyph", "%q", r)
			}
			decodedDark[yTop][x] = !topLight
			if yBot < total {
				decodedDark[yBot][x] = !botLight
			}
		}
	}

	for y := range total {
		for x := range total {
			mx, my := x-quietZoneModules, y-quietZoneModules
			wantDark := mx >= 0 && my >= 0 && mx < want.Size && my < want.Size && want.Black(mx, my)
			assert.Equal(t, wantDark, decodedDark[y][x], "module (%d,%d)", x, y)
		}
	}

	_, err = RenderTerminal("")
	require.Error(t, err)
}
