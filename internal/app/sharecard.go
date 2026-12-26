package app

// The share card (WhatsApp, Telegram, Facebook preview) of a topic that has its own photo:
// the photo fills the card and Biti's panel lies over it — logo, status, "מה דעתך?" and the
// בעד / נגד buttons — so every share invites the reader in. The panels are ready-made
// transparent PNGs per status (web/assets/share/card-<color>.png); only the photo changes.

import (
	"bytes"
	"context"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const cardW, cardH = 1200, 630

var (
	cardMu      sync.Mutex
	cardCache   = map[string][]byte{}
	cardOverlay = map[string]*image.RGBA{}
)

var cardName = regexp.MustCompile(`^(\d+)-(green|orange|red|gray)-([0-9a-f]+)\.jpg$`)

// shareCardURL: the card address for a topic photo; changes whenever the photo or the status changes
func shareCardURL(id int64, color, photo string) string {
	h := fnv.New32a()
	h.Write([]byte(photo))
	return fmt.Sprintf("/t/card/%d-%s-%08x.jpg", id, color, h.Sum32())
}

func (a *App) serveShareCard(w http.ResponseWriter, r *http.Request) {
	m := cardName.FindStringSubmatch(r.PathValue("file"))
	if m == nil {
		http.NotFound(w, r)
		return
	}
	color := m[2]
	key := r.PathValue("file")
	cardMu.Lock()
	b, ok := cardCache[key]
	cardMu.Unlock()
	if !ok {
		id, _ := strconv.ParseInt(m[1], 10, 64)
		var err error
		b, err = a.buildShareCard(r.Context(), id, color)
		if err != nil {
			http.Redirect(w, r, "/assets/share-"+color+".jpg", http.StatusFound)
			return
		}
		cardMu.Lock()
		if len(cardCache) > 300 {
			cardCache = map[string][]byte{}
		}
		cardCache[key] = b
		cardMu.Unlock()
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=604800")
	_, _ = w.Write(b)
}

func (a *App) buildShareCard(ctx context.Context, id int64, color string) ([]byte, error) {
	var photo string
	if err := a.DB.QueryRowContext(ctx, "select coalesce(image_url,'') from civic_items where id=$1 and published", id).Scan(&photo); err != nil || photo == "" {
		return nil, fmt.Errorf("no photo")
	}
	raw, err := a.photoBytes(ctx, photo)
	if err != nil {
		return nil, err
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	ov, err := a.overlay(color)
	if err != nil {
		return nil, err
	}
	dst := coverScale(src, cardW, cardH)
	draw.Draw(dst, dst.Bounds(), ov, image.Point{}, draw.Over)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 84}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

var tPhoto = regexp.MustCompile(`^/assets/t/(\d+)-(\d+)\.jpg$`)
var mPhoto = regexp.MustCompile(`^/assets/m/(\d+)\.jpg$`)

// the bytes of a topic photo wherever it lives: studio photos and uploads in the database,
// bundled photos in the site files, or a public https address
func (a *App) photoBytes(ctx context.Context, photo string) ([]byte, error) {
	var b []byte
	switch {
	case tPhoto.MatchString(photo):
		m := tPhoto.FindStringSubmatch(photo)
		err := a.DB.QueryRowContext(ctx, "select photo from topic_images where item_id=$1 and version=$2", m[1], m[2]).Scan(&b)
		return b, err
	case mPhoto.MatchString(photo):
		m := mPhoto.FindStringSubmatch(photo)
		err := a.DB.QueryRowContext(ctx, "select body from topic_media where id=$1", m[1]).Scan(&b)
		return b, err
	case strings.HasPrefix(photo, "/"):
		return fs.ReadFile(a.Web, strings.TrimPrefix(strings.SplitN(photo, "?", 2)[0], "/"))
	case strings.HasPrefix(photo, "https://"):
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, photo, nil)
		res, err := publicHTTP().Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return nil, fmt.Errorf("photo status %d", res.StatusCode)
		}
		return io.ReadAll(io.LimitReader(res.Body, 8<<20))
	}
	return nil, fmt.Errorf("unknown photo address")
}

func (a *App) overlay(color string) (*image.RGBA, error) {
	cardMu.Lock()
	defer cardMu.Unlock()
	if o := cardOverlay[color]; o != nil {
		return o, nil
	}
	b, err := fs.ReadFile(a.Web, "assets/share/card-"+color+".png")
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	o := image.NewRGBA(image.Rect(0, 0, cardW, cardH))
	draw.Draw(o, o.Bounds(), img, img.Bounds().Min, draw.Src)
	cardOverlay[color] = o
	return o, nil
}

// coverScale fills w×h with the picture (cropping the overflow, centred), with bilinear sampling
func coverScale(src image.Image, w, h int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := float64(sb.Dx()), float64(sb.Dy())
	s := sw / float64(w)
	if sh/float64(h) < s {
		s = sh / float64(h)
	}
	ox := (sw - float64(w)*s) / 2
	oy := (sh - float64(h)*s) / 2
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	rgba := image.NewRGBA(sb)
	draw.Draw(rgba, sb, src, sb.Min, draw.Src)
	at := func(x, y int) (float64, float64, float64) {
		if x < 0 {
			x = 0
		}
		if y < 0 {
			y = 0
		}
		if x >= sb.Dx() {
			x = sb.Dx() - 1
		}
		if y >= sb.Dy() {
			y = sb.Dy() - 1
		}
		i := rgba.PixOffset(sb.Min.X+x, sb.Min.Y+y)
		p := rgba.Pix[i : i+3 : i+3]
		return float64(p[0]), float64(p[1]), float64(p[2])
	}
	// when shrinking a lot, average a small box first so the result stays smooth
	step := int(s)
	for y := 0; y < h; y++ {
		fy := oy + (float64(y)+0.5)*s - 0.5
		y0 := int(fy)
		ty := fy - float64(y0)
		for x := 0; x < w; x++ {
			fx := ox + (float64(x)+0.5)*s - 0.5
			x0 := int(fx)
			tx := fx - float64(x0)
			var r, g, b float64
			if step >= 2 {
				n := 0.0
				for dy := 0; dy < step; dy++ {
					for dx := 0; dx < step; dx++ {
						pr, pg, pb := at(x0+dx-step/2, y0+dy-step/2)
						r, g, b, n = r+pr, g+pg, b+pb, n+1
					}
				}
				r, g, b = r/n, g/n, b/n
			} else {
				r00, g00, b00 := at(x0, y0)
				r10, g10, b10 := at(x0+1, y0)
				r01, g01, b01 := at(x0, y0+1)
				r11, g11, b11 := at(x0+1, y0+1)
				l := func(a, b, c, d float64) float64 { return (a*(1-tx)+b*tx)*(1-ty) + (c*(1-tx)+d*tx)*ty }
				r, g, b = l(r00, r10, r01, r11), l(g00, g10, g01, g11), l(b00, b10, b01, b11)
			}
			dst.SetRGBA(x, y, color.RGBA{uint8(r + .5), uint8(g + .5), uint8(b + .5), 255})
		}
	}
	return dst
}
