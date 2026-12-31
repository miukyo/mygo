package text

import (
	"testing"

	"github.com/egoist/mygo/internal/scene"
)

// countingPaint is Android's engine drawing glyphs without the host, and
// counting them.
type countingPaint struct {
	*paintEngine
	drawn int
}

func (e *countingPaint) glyph(*Font, uint32, float32, float32, Shade, bool) bitmap {
	e.drawn++
	return bitmap{w: 8, h: 8, pix: make([]byte, 64)}
}

// Text moving sideways within a pixel, as a page pushed in moves, draws a
// glyph the host drew once, at a whole pixel as a TextView draws it.
func TestPaintGlyphsAtWholePixels(t *testing.T) {
	s := newSystem()
	e := &countingPaint{paintEngine: newEngine().(*paintEngine)}
	s.eng = e
	f := &Font{Size: 16}
	for _, x := range []float32{10, 10.25, 10.5, 10.75} {
		s.Glyph(f, 1, 3, x, 0, false, true)
	}
	if e.drawn != 1 {
		t.Errorf("the host drew a glyph %d times within a pixel", e.drawn)
	}
}

type batchingPaint struct {
	*paintEngine
	pensCalls  int
	wordCount  int
	batchCalls int
	glyphCount int
	singleDraw int
}

func (e *batchingPaint) pensBatch(_ *Font, words [][]rune, bounds [][]int, _ bool) [][]float32 {
	e.pensCalls++
	e.wordCount += len(words)
	out := make([][]float32, len(words))
	for i, w := range words {
		p := make([]float32, len(bounds[i]))
		for k := 1; k < len(bounds[i]); k++ {
			p[k] = float32(bounds[i][k]) * 8
		}
		if len(w) == 0 {
			p = nil
		}
		out[i] = p
	}
	return out
}

func (e *batchingPaint) glyph(*Font, uint32, float32, float32, Shade, bool) bitmap {
	e.singleDraw++
	return bitmap{w: 4, h: 4, pix: make([]byte, 16)}
}

func (e *batchingPaint) glyphBatch(reqs []glyphBatchReq) []bitmap {
	e.batchCalls++
	e.glyphCount += len(reqs)
	out := make([]bitmap, len(reqs))
	for i := range reqs {
		out[i] = bitmap{w: 4, h: 4, pix: make([]byte, 16)}
	}
	return out
}

func TestClusterAndAppendGlyphBatching(t *testing.T) {
	s := newSystem()
	e := &batchingPaint{paintEngine: newEngine().(*paintEngine)}
	s.eng = e
	f := &Font{Size: 16}
	e.fonts[paintSpec{size: 16, weight: 400}] = f

	e.shape([]rune("hello world hello"), Style{Size: 16, Weight: 400}, nil, 0, false, false)
	if e.pensCalls != 1 || e.wordCount != 3 {
		t.Fatalf("expected 1 batched pens call for 3 unique words (hello, space, world), got calls=%d words=%d", e.pensCalls, e.wordCount)
	}

	l := &Layout{
		Lines: []Line{{
			Y:        0,
			Height:   20,
			Baseline: 16,
			Glyphs: []Glyph{
				{Font: f, ID: 1, X: 0},
				{Font: f, ID: 2, X: 8},
				{Font: f, ID: 1, X: 16},
				{Font: f, ID: 3, X: 24},
			},
		}},
	}
	dst, _ := s.AppendGlyphs(nil, l, 0, 0, 1, 0, 0, 0, 100, 0, false, true, scene.Color{}, 0)
	if len(dst) != 4 {
		t.Fatalf("expected 4 appended glyphs, got %d", len(dst))
	}
	if e.batchCalls != 1 || e.glyphCount != 3 || e.singleDraw != 0 {
		t.Fatalf("expected 1 glyphBatch call for 3 unique glyphs and 0 single draws, got batch=%d glyphs=%d single=%d", e.batchCalls, e.glyphCount, e.singleDraw)
	}
}
