package main

import (
	"image"
	"image/color"
	"math"
)

// enGris convertit vite les formats courants, sans passer par l'interface générique pixel par pixel.
func enGris(src image.Image) *image.Gray {
	r := src.Bounds()
	w, h := r.Dx(), r.Dy()
	d := image.NewGray(image.Rect(0, 0, w, h))
	lum := func(r, g, b, a uint32) uint8 { // sur fond blanc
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

type poids struct {
	debut int
	c     []int32 // sur 1024
}

// noyau : interpolation triangulaire, élargie à la réduction pour ne perdre aucun trait.
func noyau(n, m int) []poids {
	r := make([]poids, m)
	e := float64(n) / float64(m)
	rayon := math.Max(e, 1)
	for i := range r {
		c := (float64(i)+0.5)*e - 0.5
		a, z := int(math.Ceil(c-rayon)), int(math.Floor(c+rayon))
		a, z = max(a, 0), min(z, n-1)
		p := poids{debut: a, c: make([]int32, z-a+1)}
		t := 0.0
		for k := a; k <= z; k++ {
			t += 1 - math.Abs(float64(k)-c)/rayon
		}
		reste := int32(1024)
		for k := a; k <= z; k++ {
			v := int32((1 - math.Abs(float64(k)-c)/rayon) / t * 1024)
			p.c[k-a] = v
			reste -= v
		}
		p.c[len(p.c)/2] += reste
		r[i] = p
	}
	return r
}

func redimensionner(s *image.Gray, w, h int) *image.Gray {
	n, m := s.Rect.Dx(), s.Rect.Dy()
	if n == w && m == h {
		return s
	}
	inter := make([]uint8, w*m)
	nx := noyau(n, w)
	for y := 0; y < m; y++ {
		l := s.Pix[y*s.Stride:][:n]
		o := inter[y*w:][:w]
		for x := range nx {
			p := &nx[x]
			var t int32
			q := l[p.debut:][:len(p.c)]
			for i, c := range p.c {
				t += c * int32(q[i])
			}
			o[x] = uint8(t >> 10)
		}
	}
	d := image.NewGray(image.Rect(0, 0, w, h))
	acc := make([]int32, w)
	for y, p := range noyau(m, h) {
		clear(acc)
		for i, c := range p.c {
			l := inter[(p.debut+i)*w:][:w]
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

func remplirCadre(s *image.Gray, w, h int) *image.Gray {
	n, m := s.Rect.Dx(), s.Rect.Dy()
	e := math.Max(float64(w)/float64(n), float64(h)/float64(m))
	a, b := min(n, int(float64(w)/e+0.5)), min(m, int(float64(h)/e+0.5))
	c := s.SubImage(image.Rect((n-a)/2, (m-b)/2, (n-a)/2+a, (m-b)/2+b)).(*image.Gray)
	c = &image.Gray{Pix: c.Pix, Stride: c.Stride, Rect: image.Rect(0, 0, a, b)}
	return redimensionner(c, w, h)
}

// contraster étire les gris en ignorant 1 % aux deux extrémités.
func contraster(g *image.Gray) {
	var h [256]int
	for _, v := range g.Pix {
		h[v]++
	}
	seuil := len(g.Pix) / 100
	a, z := 0, 255
	for t := 0; a < 255; a++ {
		if t += h[a]; t > seuil {
			break
		}
	}
	for t := 0; z > 0; z-- {
		if t += h[z]; t > seuil {
			break
		}
	}
	if z-a < 40 {
		return
	}
	for i, v := range g.Pix {
		g.Pix[i] = uint8(borne((int(v)-a)*255/(z-a), 0, 255))
	}
}

// eclaircir remonte les demi-teintes jusqu'à une moyenne donnée : un écran sans éclairage paraît bien plus sombre qu'une photo.
func eclaircir(g *image.Gray, moyenne float64) {
	var h [256]int
	for _, v := range g.Pix {
		h[v]++
	}
	var t [256]uint8
	bas, haut := 0.25, 1.0
	for range 12 {
		m, s := (bas+haut)/2, 0.0
		for i := range t {
			v := 255 * math.Pow(float64(i)/255, m)
			t[i] = uint8(v + 0.5)
			s += v * float64(h[i])
		}
		if s/float64(len(g.Pix)) < moyenne {
			haut = m
		} else {
			bas = m
		}
	}
	for i, v := range g.Pix {
		g.Pix[i] = t[v]
	}
}

// tramer ramène l'image aux 16 gris du panneau (Floyd-Steinberg).
func tramer(g *image.Gray) {
	w, h := g.Rect.Dx(), g.Rect.Dy()
	cour, suiv := make([]int32, w+2), make([]int32, w+2)
	for y := 0; y < h; y++ {
		l := g.Pix[y*g.Stride:][:w]
		clear(suiv)
		for x, p := range l {
			v := int32(p) + cour[x+1]>>4
			q := min(max((v+8)/17, 0), 15) * 17
			e := v - q
			l[x] = uint8(q)
			cour[x+2] += 7 * e
			suiv[x] += 3 * e
			suiv[x+1] += 5 * e
			suiv[x+2] += e
		}
		cour, suiv = suiv, cour
	}
}

// etaler passe du gris 8 bits au format 32 bits du panneau.
func etaler(d []uint32, s []uint8) {
	d = d[:len(s)]
	for i, v := range s {
		d[i] = uint32(v)*0x010101 | 0xff000000
	}
}
