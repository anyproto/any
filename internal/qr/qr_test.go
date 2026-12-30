package qr

import (
	"encoding/base32"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	rscqr "rsc.io/qr"
	"rsc.io/qr/coding"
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

func TestRenderTerminal_RelayLengthsUseAlphanumericModeAndFinders(t *testing.T) {
	makeToken := func(relayLen int) string {
		bin := make([]byte, 51+relayLen)
		for i := range bin {
			bin[i] = byte(i*37 + 11)
		}
		return "ANYPAIR1" + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(bin)
	}
	fitVersion := func(enc coding.Encoding) int {
		for v := coding.Version(coding.MinVersion); v <= coding.MaxVersion; v++ {
			if enc.Bits(v) <= v.DataBytes(coding.L)*8 {
				return int(v)
			}
		}
		return -1
	}

	for _, relayLen := range []int{22, 29, 31, 32, 60, 100, 255} {
		tok := makeToken(relayLen)
		require.NoError(t, coding.Alpha(tok).Check())
		code, err := rscqr.Encode(tok, rscqr.L)
		require.NoError(t, err)
		gotVer := (code.Size - 17) / 4
		assert.Equal(t, fitVersion(coding.Alpha(tok)), gotVer, "relayLen=%d", relayLen)

		art, err := RenderTerminal(tok)
		require.NoError(t, err)
		lines := strings.Split(strings.TrimSuffix(art, "\n"), "\n")
		assert.Equal(t, (code.Size+2*quietZoneModules+1)/2, len(lines), "relayLen=%d", relayLen)
		assert.Equal(t, code.Size+2*quietZoneModules, utf8.RuneCountInString(lines[0]), "relayLen=%d", relayLen)
	}

	// Verify finder patterns and 2-module quiet zone for a 29-byte relay URL (Version 5 = 37x37).
	art, err := RenderTerminal(makeToken(29))
	require.NoError(t, err)
	var grid [][]bool
	for _, line := range strings.Split(strings.TrimSuffix(art, "\n"), "\n") {
		var top, bot []bool
		for _, r := range line {
			top = append(top, r == ' ' || r == '▄')
			bot = append(bot, r == ' ' || r == '▀')
		}
		grid = append(grid, top, bot)
	}
	const size = 37
	for _, corner := range [][2]int{{2, 2}, {2 + size - 7, 2}, {2, 2 + size - 7}} {
		for y := range 7 {
			for x := range 7 {
				ring := max(max(3-x, x-3), max(3-y, y-3))
				assert.Equal(t, ring != 2, grid[corner[1]+y][corner[0]+x])
			}
		}
	}
	for i := range size + 2*quietZoneModules {
		for _, q := range []int{0, 1, size + quietZoneModules, size + quietZoneModules + 1} {
			assert.False(t, grid[q][i])
			assert.False(t, grid[i][q])
		}
	}

	_, err = RenderTerminal(strings.Repeat("A", 5000))
	require.Error(t, err)
}
