// SPDX-License-Identifier: AGPL-3.0-or-later

// Package drawings makes simple pictures that a net can tell apart, so that
// tests need no photo of anything or anybody.
package drawings

import (
	"image"
	"image/color"
	"math"
)

// Paint colors a picture by asking for the color at each point, both from 0
// to 1. Four points a pixel keep edges smooth.
func Paint(width, height int, at func(x, y float64) color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for py := range height {
		for px := range width {
			var sum [3]int
			for i := range 4 {
				c := at((float64(px)+0.25+0.5*float64(i%2))/float64(width), (float64(py)+0.25+0.5*float64(i/2))/float64(height))
				sum[0], sum[1], sum[2] = sum[0]+int(c.R), sum[1]+int(c.G), sum[2]+int(c.B)
			}
			img.SetRGBA(px, py, color.RGBA{uint8(sum[0] / 4), uint8(sum[1] / 4), uint8(sum[2] / 4), 255})
		}
	}
	return img
}

func shade(c color.RGBA, k float64) color.RGBA {
	f := func(v uint8) uint8 { return uint8(math.Max(0, math.Min(255, float64(v)*k))) }
	return color.RGBA{f(c.R), f(c.G), f(c.B), 255}
}

func inside(x, y, cx, cy, rx, ry float64) float64 {
	return math.Hypot((x-cx)/rx, (y-cy)/ry)
}

var white = color.RGBA{250, 250, 250, 255}

// Circle is a circle of one color on white.
func Circle(c color.RGBA, size int) *image.RGBA {
	return Paint(size, size, func(x, y float64) color.RGBA {
		if inside(x, y, 0.5, 0.5, 0.3, 0.3) < 1 {
			return c
		}
		return white
	})
}

// Square is a square of one color on white.
func Square(c color.RGBA, size int) *image.RGBA {
	return Paint(size, size, func(x, y float64) color.RGBA {
		if math.Abs(x-0.5) < 0.28 && math.Abs(y-0.5) < 0.28 {
			return c
		}
		return white
	})
}

// Sunset is a low sun over the sea.
func Sunset(width, height int) *image.RGBA {
	return Paint(width, height, func(x, y float64) color.RGBA {
		wide := float64(width) / float64(height)
		if inside(x*wide, y, 0.5*wide, 0.5, 0.09, 0.09) < 1 && y < 0.55 {
			return color.RGBA{255, 240, 170, 255}
		}
		if y < 0.55 {
			return color.RGBA{uint8(90 + 290*y), uint8(40 + 200*y), uint8(110 - 90*y), 255}
		}
		wave := 0.8 + 0.25*math.Sin(220*y+9*math.Sin(14*x))
		glow := math.Exp(-60 * (x - 0.5) * (x - 0.5))
		return shade(color.RGBA{uint8(50 + 170*glow), uint8(40 + 90*glow), 70, 255}, wave)
	})
}

// Face is a drawn face, size pixels tall, in the middle of a plain picture.
// It is nobody's.
func Face(width, height int, size float64) *image.RGBA {
	return Faces(width, height, size, [2]float64{0.5, 0.5})
}

// Faces draws the same face at several places.
func Faces(width, height int, size float64, places ...[2]float64) *image.RGBA {
	return Paint(width, height, func(x, y float64) color.RGBA {
		for _, p := range places {
			// Go to a frame where the face is 1 tall and in the middle.
			if c, ok := facePoint((x-p[0])*float64(width)/size, (y-p[1])*float64(height)/size); ok {
				return c
			}
		}
		return shade(color.RGBA{120, 150, 165, 255}, 0.9+0.2*y)
	})
}

func facePoint(x, y float64) (color.RGBA, bool) {
	skin, hair := color.RGBA{214, 160, 128, 255}, color.RGBA{58, 38, 28, 255}
	side := math.Abs(x)
	switch {
	case inside(x, y, 0, 0, 0.37, 0.5) < 1 && y > -0.33+0.35*x*x:
		return faceFeature(x, y, skin, hair), true
	case inside(x, y, 0, -0.1, 0.43, 0.5) < 1 && y < 0.12:
		return shade(hair, 0.9+0.12*math.Sin(60*x)), true
	case side < 0.17 && y > 0.3 && y < 0.75:
		return shade(skin, 0.72), true
	case inside(x, y, 0, 1.0, 0.75, 0.42) < 1:
		return color.RGBA{60, 80, 120, 255}, true
	}
	return color.RGBA{}, false
}

func faceFeature(x, y float64, skin, hair color.RGBA) color.RGBA {
	side := math.Abs(x)
	light := 1.08 - 0.55*x*x - 0.25*(x+0.1) - 0.2*math.Max(0, y)
	for _, part := range []struct {
		covers bool
		color  color.RGBA
	}{
		{inside(side, y, 0.155, -0.06, 0.028, 0.03) < 1, color.RGBA{38, 24, 20, 255}},
		{inside(side, y, 0.155, -0.06, 0.075, 0.034) < 1, color.RGBA{238, 232, 226, 255}},
		{inside(side, y, 0.155, -0.065, 0.088, 0.047) < 1, shade(skin, 0.6)},
		{math.Abs(y+0.15+0.05*(side-0.155)) < 0.018 && side > 0.06 && side < 0.255, hair},
		{inside(x, y, 0, 0.245, 0.125, 0.012) < 1, color.RGBA{96, 34, 34, 255}},
		{inside(x, y, 0, 0.245, 0.135, 0.045) < 1, shade(color.RGBA{190, 92, 86, 255}, light)},
		{inside(side, y, 0.04, 0.115, 0.022, 0.012) < 1, shade(skin, 0.45)},
		{x > 0.02 && x < 0.055 && y > -0.05 && y < 0.1, shade(skin, light*0.86)},
		{inside(x, y, 0, 0.1, 0.07, 0.035) < 1, shade(skin, light*1.08)},
	} {
		if part.covers {
			return part.color
		}
	}
	return shade(skin, light)
}
