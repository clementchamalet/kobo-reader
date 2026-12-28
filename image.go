package main

import (
	"image"
	"image/color"
	"math"
)

// toGray converts common formats quickly, without going through the generic interface pixel by pixel.
func toGray(src image.Image) *image.Gray {
	r := src.Bounds()
	w, h := r.Dx(), r.Dy()
	d := image.NewGray(image.Rect(0, 0, w, h))
	lum := func(r, g, b, a uint32) uint8 { // on a white background
		v := (299*r + 587*g + 114*b) / 1000
		return uint8(v + 255 - a)
	}
	switch s := src.(type) {
	case *image.Gray:
		for y := 0; y < h; y++ {
			copy(d.Pix[y*w:][:w], s.Pix[s.PixOffset(r.Min.X, r.Min.Y+y):])
		}
	case *image.YCbCr:
		for y := 0; y < h; y++ {
			copy(d.Pix[y*w:][:w], s.Y[s.YOffset(r.Min.X, r.Min.Y+y):])
		}
	case *image.Paletted:
		var t [256]uint8
		for i, c := range s.Palette {
			q := color.RGBAModel.Convert(c).(color.RGBA)
			t[i] = lum(uint32(q.R), uint32(q.G), uint32(q.B), uint32(q.A))
		}
		for y := 0; y < h; y++ {
			l := s.Pix[s.PixOffset(r.Min.X, r.Min.Y+y):][:w]
			o := d.Pix[y*w:][:w]
			for x, v := range l {
				o[x] = t[v]
			}
		}
	case *image.RGBA:
		for y := 0; y < h; y++ {
			l := s.Pix[s.PixOffset(r.Min.X, r.Min.Y+y):][:4*w]
			o := d.Pix[y*w:][:w]
			for x := range o {
				q := l[4*x : 4*x+4]
				o[x] = lum(uint32(q[0]), uint32(q[1]), uint32(q[2]), uint32(q[3]))
			}
		}
	default:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				q := color.RGBAModel.Convert(src.At(r.Min.X+x, r.Min.Y+y)).(color.RGBA)
				d.Pix[y*w+x] = lum(uint32(q.R), uint32(q.G), uint32(q.B), uint32(q.A))
			}
		}
	}
	return d
}

type weight struct {
	start int
	c     []int32 // out of 1024
}

// kernel: triangular interpolation, widened when shrinking so that no line is lost.
func kernel(n, m int) []weight {
	r := make([]weight, m)
	e := float64(n) / float64(m)
	radius := math.Max(e, 1)
	for i := range r {
		c := (float64(i)+0.5)*e - 0.5
		a, z := int(math.Ceil(c-radius)), int(math.Floor(c+radius))
		a, z = max(a, 0), min(z, n-1)
		p := weight{start: a, c: make([]int32, z-a+1)}
		t := 0.0
		for k := a; k <= z; k++ {
			t += 1 - math.Abs(float64(k)-c)/radius
		}
		remaining := int32(1024)
		for k := a; k <= z; k++ {
			v := int32((1 - math.Abs(float64(k)-c)/radius) / t * 1024)
			p.c[k-a] = v
			remaining -= v
		}
		p.c[len(p.c)/2] += remaining
		r[i] = p
	}
	return r
}

func resize(s *image.Gray, w, h int) *image.Gray {
	n, m := s.Rect.Dx(), s.Rect.Dy()
	if n == w && m == h {
		return s
	}
	inter := make([]uint8, w*m)
	nx := kernel(n, w)
	for y := 0; y < m; y++ {
		l := s.Pix[y*s.Stride:][:n]
		o := inter[y*w:][:w]
		for x := range nx {
			p := &nx[x]
			var t int32
			q := l[p.start:][:len(p.c)]
			for i, c := range p.c {
				t += c * int32(q[i])
			}
			o[x] = uint8(t >> 10)
		}
	}
	d := image.NewGray(image.Rect(0, 0, w, h))
	acc := make([]int32, w)
	for y, p := range kernel(m, h) {
		clear(acc)
		for i, c := range p.c {
			l := inter[(p.start+i)*w:][:w]
			for x, v := range l {
				acc[x] += c * int32(v)
			}
		}
		o := d.Pix[y*w:][:w]
		for x, v := range acc {
			o[x] = uint8(v >> 10)
		}
	}
	return d
}

func fillFrame(s *image.Gray, w, h int) *image.Gray {
	n, m := s.Rect.Dx(), s.Rect.Dy()
	e := math.Max(float64(w)/float64(n), float64(h)/float64(m))
	a, b := min(n, int(float64(w)/e+0.5)), min(m, int(float64(h)/e+0.5))
	c := s.SubImage(image.Rect((n-a)/2, (m-b)/2, (n-a)/2+a, (m-b)/2+b)).(*image.Gray)
	c = &image.Gray{Pix: c.Pix, Stride: c.Stride, Rect: image.Rect(0, 0, a, b)}
	return resize(c, w, h)
}

// stretchContrast stretches the grays, ignoring 1% at both ends.
func stretchContrast(g *image.Gray) {
	var h [256]int
	for _, v := range g.Pix {
		h[v]++
	}
	threshold := len(g.Pix) / 100
	a, z := 0, 255
	for t := 0; a < 255; a++ {
		if t += h[a]; t > threshold {
			break
		}
	}
	for t := 0; z > 0; z-- {
		if t += h[z]; t > threshold {
			break
		}
	}
	if z-a < 40 {
		return
	}
	for i, v := range g.Pix {
		g.Pix[i] = uint8(clamp((int(v)-a)*255/(z-a), 0, 255))
	}
}

// brighten raises the midtones to a given mean: a screen without light looks much darker than a photo.
func brighten(g *image.Gray, mean float64) {
	var h [256]int
	for _, v := range g.Pix {
		h[v]++
	}
	var t [256]uint8
	bottom, top := 0.25, 1.0
	for range 12 {
		m, s := (bottom+top)/2, 0.0
		for i := range t {
			v := 255 * math.Pow(float64(i)/255, m)
			t[i] = uint8(v + 0.5)
			s += v * float64(h[i])
		}
		if s/float64(len(g.Pix)) < mean {
			top = m
		} else {
			bottom = m
		}
	}
	for i, v := range g.Pix {
		g.Pix[i] = t[v]
	}
}

// dither reduces the image to the 16 grays of the panel (Floyd-Steinberg).
func dither(g *image.Gray) {
	w, h := g.Rect.Dx(), g.Rect.Dy()
	cur, nextOne := make([]int32, w+2), make([]int32, w+2)
	for y := 0; y < h; y++ {
		l := g.Pix[y*g.Stride:][:w]
		clear(nextOne)
		for x, p := range l {
			v := int32(p) + cur[x+1]>>4
			q := min(max((v+8)/17, 0), 15) * 17
			e := v - q
			l[x] = uint8(q)
			cur[x+2] += 7 * e
			nextOne[x] += 3 * e
			nextOne[x+1] += 5 * e
			nextOne[x+2] += e
		}
		cur, nextOne = nextOne, cur
	}
}

// expandGray goes from 8-bit gray to the 32-bit format of the panel.
func expandGray(d []uint32, s []uint8) {
	d = d[:len(s)]
	for i, v := range s {
		d[i] = uint32(v)*0x010101 | 0xff000000
	}
}
