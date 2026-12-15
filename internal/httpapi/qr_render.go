package httpapi

import (
	"bytes"
	"github.com/fogleman/gg"
	"github.com/skip2/go-qrcode"
	"image/png"
	"math"
)

// Keep the encoder's four-module quiet zone and reserve the centre at generation time.
func brandedQR(payload string) ([]byte, error) {
	code, err := qrcode.NewWithForcedVersion(payload, 10, qrcode.Highest)
	if err != nil {
		return nil, err
	}
	modules := code.Bitmap()
	size := len(modules)
	const scale = 8
	canvas := gg.NewContext((size+4)*scale, (size+4)*scale)
	canvas.SetRGB(1, 1, 1)
	canvas.Clear()
	canvas.Scale(scale, scale)
	canvas.Translate(2, 2)

	mid := float64(size) / 2
	const badge = 6.0
	canvas.SetRGB(0, 0, 0)
	for row, line := range modules {
		for col, dark := range line {
			if !dark || (row < 11 && (col < 11 || col >= size-11)) || (row >= size-11 && col < 11) {
				continue
			}
			x, y := float64(col)+0.5, float64(row)+0.5
			if math.Hypot(x-mid, y-mid) < badge+0.45 {
				continue
			}
			canvas.DrawCircle(x, y, 0.60)
			canvas.Fill()
		}
	}
	last := float64(size - 11)
	for _, p := range [][2]float64{{4, 4}, {4, last}, {last, 4}} {
		for i, r := range []float64{1.25, 0.8, 0.55} {
			offset := float64(i)
			width := 7 - 2*offset
			shade := float64(i % 2)
			canvas.SetRGB(shade, shade, shade)
			canvas.DrawRoundedRectangle(p[0]+offset, p[1]+offset, width, width, r)
			canvas.Fill()
		}
	}
	// Same 64-unit mascot path as the web sign-in card.
	canvas.Translate(mid-4.5, mid-4.5)
	canvas.Scale(9.0/64, 9.0/64)
	canvas.SetHexColor("#D38AFF")
	canvas.MoveTo(4, 28)
	canvas.CubicTo(4, 14, 14, 5, 28, 4)
	canvas.CubicTo(42, 3, 54, 14, 54, 29)
	canvas.CubicTo(54, 35, 55, 38, 58, 42)
	canvas.CubicTo(62, 46, 62, 51, 56, 53)
	canvas.CubicTo(53, 54, 50, 53, 47, 56)
	canvas.CubicTo(42, 61, 36, 64, 29, 64)
	canvas.CubicTo(14, 64, 4, 56, 4, 42)
	canvas.ClosePath()
	canvas.Fill()
	canvas.SetRGB(1, 1, 1)
	for _, x := range []float64{24, 40} {
		canvas.DrawEllipse(x, 25, 3.7, 5.4)
		canvas.Fill()
	}
	var out bytes.Buffer
	err = png.Encode(&out, canvas.Image())
	return out.Bytes(), err
}
