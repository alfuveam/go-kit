package captcha

import (
	"bytes"
	_ "embed"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// A imagem é um cartão de pergaminho com o código em serifa negrito itálico,
// cada letra levemente girada e deslocada, uma rachadura atravessando o papel e
// um fio de tinta cortando as letras (para atrapalhar leitura automática).

const (
	imgWidth  = 320
	imgHeight = 76
	glyphPx   = 50.0
)

// Só as letras e números do código (ver `chars`), recortados da Noto Serif
// Bold Italic; licença em fonts/LICENSE.txt.
//
//go:embed fonts/NotoSerif-BoldItalic-subset.ttf
var fontData []byte

var (
	faceOnce sync.Once
	face     font.Face
	faceErr  error
)

func glyphFace() (font.Face, error) {
	faceOnce.Do(func() {
		parsed, err := opentype.Parse(fontData)
		if err != nil {
			faceErr = err
			return
		}
		face, faceErr = opentype.NewFace(parsed, &opentype.FaceOptions{
			Size:    glyphPx,
			DPI:     72,
			Hinting: font.HintingNone,
		})
	})
	return face, faceErr
}

var (
	ink       = [3]float64{38, 44, 46}
	parchment = [3]float64{222, 209, 178}
	rim       = [3]float64{70, 80, 84}
)

// generateImage desenha o código no cartão e devolve o PNG.
func generateImage(code string) ([]byte, error) {
	fc, err := glyphFace()
	if err != nil {
		return nil, err
	}
	img := image.NewRGBA(image.Rect(0, 0, imgWidth, imgHeight))
	seed := randFloat() * 1000

	paintParchment(img, seed)
	paintCrack(img)
	paintCode(img, fc, code)
	paintInkThread(img)
	paintRim(img)

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ── Papel ────────────────────────────────────────────────────────────────────

// paintParchment: cor de pergaminho com fibras (ruído em camadas), manchas
// suaves e bordas mais escuras, como papel velho.
func paintParchment(img *image.RGBA, seed float64) {
	for y := 0; y < imgHeight; y++ {
		for x := 0; x < imgWidth; x++ {
			fx, fy := float64(x), float64(y)
			grain := fbm(fx*0.09+seed, fy*0.09-seed, 4)       // textura fina
			stain := fbm(fx*0.018-seed*0.7, fy*0.035+seed, 3) // manchas largas
			fibre := fbm(fx*0.012+seed, fy*0.38+seed*0.3, 2)  // fibras horizontais
			shade := 1.0 + (grain-0.5)*0.16 + (stain-0.5)*0.22 + (fibre-0.5)*0.08
			// Vinheta: escurece rumo às bordas.
			dx := (fx/float64(imgWidth-1))*2 - 1
			dy := (fy/float64(imgHeight-1))*2 - 1
			edge := math.Max(math.Abs(dx)*0.9, math.Abs(dy))
			shade *= 1.0 - 0.28*smooth(0.55, 1.0, edge)
			img.SetRGBA(x, y, rgb(parchment[0]*shade, parchment[1]*shade*0.99, parchment[2]*shade*0.95))
		}
	}
}

// paintCrack: uma rachadura irregular de cima a baixo (ou na diagonal), com
// ramos curtos; escura no meio e com um filete claro ao lado.
func paintCrack(img *image.RGBA) {
	x := float64(imgWidth)*0.55 + (randFloat()-0.5)*float64(imgWidth)*0.5
	y := -2.0
	angle := math.Pi/2 + (randFloat()-0.5)*0.9
	for y < imgHeight+2 && x > -2 && x < imgWidth+2 {
		step := 2.0 + randFloat()*3
		angle += (randFloat() - 0.5) * 0.9
		angle = clamp(angle, math.Pi*0.22, math.Pi*0.78)
		nx, ny := x+math.Cos(angle)*step, y+math.Sin(angle)*step
		strokeLine(img, x+0.8, y, nx+0.8, ny, 1.0, [3]float64{246, 238, 216}, 0.45)
		strokeLine(img, x, y, nx, ny, 0.9, [3]float64{92, 82, 64}, 0.75)
		if randFloat() < 0.12 {
			branch(img, nx, ny, angle+(randFloat()-0.5)*1.8)
		}
		x, y = nx, ny
	}
}

func branch(img *image.RGBA, x, y, angle float64) {
	length := 3 + randInt(5)
	for i := 0; i < length; i++ {
		angle += (randFloat() - 0.5) * 0.8
		nx, ny := x+math.Cos(angle)*2.5, y+math.Sin(angle)*2.5
		strokeLine(img, x, y, nx, ny, 0.6, [3]float64{100, 90, 72}, 0.55*(1-float64(i)/float64(length)))
		x, y = nx, ny
	}
}

// ── Letras ───────────────────────────────────────────────────────────────────

// paintCode: cada letra é rasterizada sozinha e colada girada (±10°), com um
// leve relevo claro embaixo e a tinta um pouco irregular.
func paintCode(img *image.RGBA, fc font.Face, code string) {
	glyphs := make([]*image.Alpha, len(code))
	widths := make([]float64, len(code))
	total := 0.0
	for i, r := range code {
		glyphs[i], widths[i] = rasterGlyph(fc, r)
		total += widths[i]
	}
	gap := 11.0
	total += gap * float64(len(code)-1)
	x := (float64(imgWidth) - total) / 2
	for i := range glyphs {
		cx := x + widths[i]/2 + (randFloat()-0.5)*3
		cy := float64(imgHeight)/2 + 1 + (randFloat()-0.5)*8
		rot := (randFloat() - 0.5) * 0.35
		scale := 0.94 + randFloat()*0.12
		// Relevo: a mesma letra, clara, um pixel abaixo.
		stamp(img, glyphs[i], cx+0.6, cy+1.4, rot, scale, [3]float64{248, 240, 220}, 0.55)
		stamp(img, glyphs[i], cx, cy, rot, scale, ink, 0.94)
		x += widths[i] + gap
	}
}

// rasterGlyph devolve a máscara da letra (centralizada) e a largura de avanço.
func rasterGlyph(fc font.Face, r rune) (*image.Alpha, float64) {
	adv, _ := fc.GlyphAdvance(r)
	side := int(glyphPx * 1.6)
	mask := image.NewAlpha(image.Rect(0, 0, side, side))
	metrics := fc.Metrics()
	ascent := float64(metrics.Ascent) / 64
	descent := float64(metrics.Descent) / 64
	width := float64(adv) / 64
	d := &font.Drawer{
		Dst:  mask,
		Src:  image.Opaque,
		Face: fc,
		Dot: fixed.Point26_6{
			X: fixed.Int26_6((float64(side)/2 - width/2) * 64),
			Y: fixed.Int26_6((float64(side)/2 + (ascent-descent)/2 - 4) * 64),
		},
	}
	d.DrawString(string(r))
	return mask, width
}

// stamp cola a máscara `mask` centrada em (cx, cy), girada `rot` radianos, na
// cor `c` com opacidade `alpha` (amostragem bilinear).
func stamp(img *image.RGBA, mask *image.Alpha, cx, cy, rot, scale float64, c [3]float64, alpha float64) {
	side := float64(mask.Bounds().Dx())
	half := side / 2
	cos, sin := math.Cos(-rot)/scale, math.Sin(-rot)/scale
	reach := int(half*scale*1.5) + 2
	for y := int(cy) - reach; y <= int(cy)+reach; y++ {
		if y < 0 || y >= imgHeight {
			continue
		}
		for x := int(cx) - reach; x <= int(cx)+reach; x++ {
			if x < 0 || x >= imgWidth {
				continue
			}
			dx, dy := float64(x)+0.5-cx, float64(y)+0.5-cy
			sx := dx*cos - dy*sin + half
			sy := dx*sin + dy*cos + half
			a := sampleAlpha(mask, sx-0.5, sy-0.5)
			if a <= 0 {
				continue
			}
			// Tinta irregular: um pouco mais fraca em alguns pontos.
			wear := 0.86 + 0.14*fbm(float64(x)*0.35, float64(y)*0.35, 2)
			blend(img, x, y, c, a*alpha*wear)
		}
	}
}

func sampleAlpha(mask *image.Alpha, x, y float64) float64 {
	x0, y0 := int(math.Floor(x)), int(math.Floor(y))
	tx, ty := x-float64(x0), y-float64(y0)
	at := func(px, py int) float64 {
		if !(image.Point{px, py}.In(mask.Bounds())) {
			return 0
		}
		return float64(mask.AlphaAt(px, py).A) / 255
	}
	top := at(x0, y0)*(1-tx) + at(x0+1, y0)*tx
	bottom := at(x0, y0+1)*(1-tx) + at(x0+1, y0+1)*tx
	return top*(1-ty) + bottom*ty
}

// paintInkThread: um fio de tinta fino e ondulado cortando as letras.
func paintInkThread(img *image.RGBA) {
	y0 := float64(imgHeight)*0.35 + randFloat()*float64(imgHeight)*0.3
	slope := (randFloat() - 0.5) * 0.12
	phase := randFloat() * math.Pi * 2
	freq := 0.025 + randFloat()*0.02
	prevX, prevY := 18.0, y0
	for x := 18.0; x <= float64(imgWidth)-18; x += 2 {
		y := y0 + (x-18)*slope + math.Sin(x*freq+phase)*5
		strokeLine(img, prevX, prevY, x, y, 0.7, ink, 0.5)
		prevX, prevY = x, y
	}
}

// ── Borda ────────────────────────────────────────────────────────────────────

// paintRim: borda escura de 2 px com cantos arredondados e transparência fora
// deles, como um cartão.
func paintRim(img *image.RGBA) {
	const radius = 6.0
	for y := 0; y < imgHeight; y++ {
		for x := 0; x < imgWidth; x++ {
			fx, fy := float64(x)+0.5, float64(y)+0.5
			// Distância até a borda do retângulo arredondado (negativa dentro).
			qx := math.Abs(fx-imgWidth/2.0) - (imgWidth/2.0 - radius)
			qy := math.Abs(fy-imgHeight/2.0) - (imgHeight/2.0 - radius)
			outside := math.Hypot(math.Max(qx, 0), math.Max(qy, 0)) + math.Min(math.Max(qx, qy), 0) - radius
			if outside > 0.5 {
				img.SetRGBA(x, y, color.RGBA{})
				continue
			}
			if outside > -2.5 {
				strength := clamp(1-math.Abs(outside+1)/1.5, 0, 1)
				blend(img, x, y, rim, 0.9*strength+0.1)
			}
			if outside > -0.5 {
				// Antisserrilhado do canto.
				c := img.RGBAAt(x, y)
				k := clamp(0.5-outside, 0, 1)
				img.SetRGBA(x, y, color.RGBA{uint8(float64(c.R) * k), uint8(float64(c.G) * k), uint8(float64(c.B) * k), uint8(255 * k)})
			}
		}
	}
}

// ── Utilidades ───────────────────────────────────────────────────────────────

func strokeLine(img *image.RGBA, x0, y0, x1, y1, width float64, c [3]float64, alpha float64) {
	minX := int(math.Floor(math.Min(x0, x1) - width - 1))
	maxX := int(math.Ceil(math.Max(x0, x1) + width + 1))
	minY := int(math.Floor(math.Min(y0, y1) - width - 1))
	maxY := int(math.Ceil(math.Max(y0, y1) + width + 1))
	dx, dy := x1-x0, y1-y0
	length2 := dx*dx + dy*dy
	for y := minY; y <= maxY; y++ {
		if y < 0 || y >= imgHeight {
			continue
		}
		for x := minX; x <= maxX; x++ {
			if x < 0 || x >= imgWidth {
				continue
			}
			px, py := float64(x)+0.5, float64(y)+0.5
			t := 0.0
			if length2 > 0 {
				t = clamp(((px-x0)*dx+(py-y0)*dy)/length2, 0, 1)
			}
			d := math.Hypot(px-(x0+dx*t), py-(y0+dy*t))
			cover := clamp(width-d+0.5, 0, 1)
			if cover > 0 {
				blend(img, x, y, c, cover*alpha)
			}
		}
	}
}

func blend(img *image.RGBA, x, y int, c [3]float64, a float64) {
	if a <= 0 {
		return
	}
	a = math.Min(a, 1)
	old := img.RGBAAt(x, y)
	img.SetRGBA(x, y, rgb(
		float64(old.R)*(1-a)+c[0]*a,
		float64(old.G)*(1-a)+c[1]*a,
		float64(old.B)*(1-a)+c[2]*a,
	))
}

func rgb(r, g, b float64) color.RGBA {
	return color.RGBA{uint8(clamp(r, 0, 255)), uint8(clamp(g, 0, 255)), uint8(clamp(b, 0, 255)), 255}
}

func clamp(v, lo, hi float64) float64 {
	return math.Max(lo, math.Min(hi, v))
}

func smooth(edge0, edge1, x float64) float64 {
	t := clamp((x-edge0)/(edge1-edge0), 0, 1)
	return t * t * (3 - 2*t)
}

// fbm: ruído de valor em camadas, entre 0 e 1.
func fbm(x, y float64, octaves int) float64 {
	sum, amp, norm := 0.0, 0.5, 0.0
	for i := 0; i < octaves; i++ {
		sum += amp * valueNoise(x, y)
		norm += amp
		x, y = x*2.03, y*2.03
		amp *= 0.5
	}
	return sum / norm
}

func valueNoise(x, y float64) float64 {
	x0, y0 := math.Floor(x), math.Floor(y)
	tx, ty := x-x0, y-y0
	tx, ty = tx*tx*(3-2*tx), ty*ty*(3-2*ty)
	h := func(ix, iy float64) float64 {
		v := math.Sin(ix*127.1+iy*311.7) * 43758.5453
		return v - math.Floor(v)
	}
	a, b := h(x0, y0), h(x0+1, y0)
	c, d := h(x0, y0+1), h(x0+1, y0+1)
	return (a*(1-tx)+b*tx)*(1-ty) + (c*(1-tx)+d*tx)*ty
}

// randFloat: número em [0, 1) do gerador criptográfico (como randInt).
func randFloat() float64 {
	return float64(randInt(1<<30)) / float64(1<<30)
}
