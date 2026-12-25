package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Address autocomplete for the manual location step. With GOOGLE_MAPS_API_KEY it uses Google Places (New);
// without it, OpenStreetMap (Nominatim). The typed text goes to the provider; coordinates of the chosen
// address are used only to suggest the neighbourhood and are never stored.

type addrSuggestion struct {
	ID        string   `json:"id"`
	Main      string   `json:"main"`
	Secondary string   `json:"secondary"`
	Street    string   `json:"street,omitempty"`
	City      string   `json:"city,omitempty"`
	Lat       *float64 `json:"-"`
	Lng       *float64 `json:"-"`
}

type addrResolved struct {
	Street    string `json:"street"`
	City      string `json:"city"`
	Formatted string `json:"formatted"`
	Hood      string `json:"hood"`
	InArea    bool   `json:"in_area"`
}

var nominatimURL = func() string {
	if v := os.Getenv("NOMINATIM_URL"); v != "" {
		return v
	}
	return "https://nominatim.openstreetmap.org/"
}()

var googleGeocodeURL = func() string {
	if v := os.Getenv("GOOGLE_GEOCODE_URL"); v != "" {
		return v
	}
	return "https://maps.googleapis.com/maps/api/geocode/json"
}()

var googlePlacesURL = func() string {
	if v := os.Getenv("GOOGLE_PLACES_URL"); v != "" {
		return v
	}
	return "https://places.googleapis.com/v1/"
}()

// addrCache keeps recent answers so repeated keystrokes and resolves don't hit the provider again.
type addrCache struct {
	mu   sync.Mutex
	m    map[string]any
	keys []string
	last time.Time // nominatim: at most one request per second per instance
}

var acache = &addrCache{m: map[string]any{}}

func (c *addrCache) get(k string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[k]
	return v, ok
}

func (c *addrCache) put(k string, v any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.m[k]; !ok {
		c.keys = append(c.keys, k)
	}
	c.m[k] = v
	for len(c.keys) > 2000 {
		delete(c.m, c.keys[0])
		c.keys = c.keys[1:]
	}
}

func (a *App) addressRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/address/suggest", a.h(a.apiAddrSuggest))
	m.HandleFunc("GET /api/address/resolve", a.h(a.apiAddrResolve))
}

func (a *App) apiAddrSuggest(w http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := a.mustResident(r); err != nil {
		return nil, err
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if n := utf8.RuneCountInString(q); n < 2 || n > 80 {
		return []addrSuggestion{}, nil
	}
	session := r.URL.Query().Get("s")
	prov := "osm"
	if a.Cfg.GoogleMapsKey != "" {
		prov = "google"
	}
	key := prov + "|s|" + q
	if v, ok := acache.get(key); ok {
		return map[string]any{"provider": prov, "items": v}, nil
	}
	var items []addrSuggestion
	var err error
	if prov == "google" {
		items, err = a.googleSuggest(r.Context(), q, session)
	} else {
		items, err = a.osmSuggest(r.Context(), q)
	}
	if err != nil {
		a.Log.Warn("address suggest", "provider", prov, "err", err)
		return nil, errf(502, "השלמת הכתובת לא זמינה כרגע. אפשר להקליד ידנית")
	}
	if items == nil {
		items = []addrSuggestion{}
	}
	acache.put(key, items)
	return map[string]any{"provider": prov, "items": items}, nil
}

func (a *App) apiAddrResolve(w http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := a.mustResident(r); err != nil {
		return nil, err
	}
	id := r.URL.Query().Get("id")
	if id == "" || len(id) > 300 {
		return nil, errf(400, "כתובת לא תקינה")
	}
	if v, ok := acache.get("r|" + id); ok {
		return v, nil
	}
	var out *addrResolved
	var err error
	switch {
	case strings.HasPrefix(id, "osm:"):
		out, err = osmResolve(id)
	case strings.HasPrefix(id, "g:") && a.Cfg.GoogleMapsKey != "":
		out, err = a.googleResolve(r.Context(), strings.TrimPrefix(id, "g:"), r.URL.Query().Get("s"))
	default:
		return nil, errf(400, "כתובת לא תקינה")
	}
	if err != nil {
		a.Log.Warn("address resolve", "err", err)
		return nil, errf(502, "לא הצלחנו לזהות את הכתובת. אפשר לבחור שכונה ידנית")
	}
	acache.put("r|"+id, out)
	return out, nil
}

func osmReverse(ctx context.Context, lat, lng float64) (city, hood string, ok bool, err error) {
	v := url.Values{}
	v.Set("lat", strconv.FormatFloat(lat, 'f', 6, 64))
	v.Set("lon", strconv.FormatFloat(lng, 'f', 6, 64))
	v.Set("format", "jsonv2")
	v.Set("addressdetails", "1")
	v.Set("accept-language", "he")
	v.Set("zoom", "16")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, nominatimURL+"reverse?"+v.Encode(), nil)
	req.Header.Set("User-Agent", "B2ME civic pilot (adam@adam1.co.il)")
	res, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return "", "", false, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", "", false, fmt.Errorf("nominatim reverse status %d", res.StatusCode)
	}
	var x struct {
		Address map[string]string
	}
	if err := json.NewDecoder(res.Body).Decode(&x); err != nil {
		return "", "", false, err
	}
	ad := x.Address
	cc := strings.ToLower(ad["country_code"])
	city = firstNonEmpty(ad["city"], ad["town"], ad["village"], ad["municipality"], ad["hamlet"])
	hood = firstNonEmpty(ad["suburb"], ad["neighbourhood"], ad["quarter"], ad["city_district"])
	if hood == city {
		hood = ""
	}
	return city, hood, (cc == "il" || cc == "ps") && city != "", nil
}

func (a *App) googleReverse(ctx context.Context, lat, lng float64) (city, hood string, ok bool, err error) {
	v := url.Values{}
	v.Set("latlng", strconv.FormatFloat(lat, 'f', 6, 64)+","+strconv.FormatFloat(lng, 'f', 6, 64))
	v.Set("language", "he")
	v.Set("key", a.Cfg.GoogleMapsKey)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, googleGeocodeURL+"?"+v.Encode(), nil)
	res, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return "", "", false, err
	}
	defer res.Body.Close()
	var out struct {
		Status  string `json:"status"`
		Results []struct {
			AddressComponents []struct {
				LongName  string   `json:"long_name"`
				ShortName string   `json:"short_name"`
				Types     []string `json:"types"`
			} `json:"address_components"`
		} `json:"results"`
		Error string `json:"error_message"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return "", "", false, err
	}
	if out.Status == "ZERO_RESULTS" {
		return "", "", false, nil
	}
	if out.Status != "OK" {
		return "", "", false, fmt.Errorf("google geocode %s: %s", out.Status, out.Error)
	}
	country := ""
	for _, r := range out.Results {
		for _, c := range r.AddressComponents {
			for _, t := range c.Types {
				switch t {
				case "locality":
					if city == "" {
						city = c.LongName
					}
				case "neighborhood", "sublocality_level_1", "sublocality":
					if hood == "" {
						hood = c.LongName
					}
				case "country":
					if country == "" {
						country = c.ShortName
					}
				}
			}
		}
	}
	if hood == city {
		hood = ""
	}
	return city, hood, (country == "IL" || country == "PS") && city != "", nil
}

// ---------- OpenStreetMap ----------

func (a *App) osmSuggest(ctx context.Context, q string) ([]addrSuggestion, error) {
	acache.mu.Lock()
	wait := time.Until(acache.last.Add(time.Second))
	acache.last = time.Now().Add(max(wait, 0))
	acache.mu.Unlock()
	if wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	v := url.Values{}
	v.Set("q", q)
	v.Set("format", "jsonv2")
	v.Set("addressdetails", "1")
	v.Set("countrycodes", "il")
	v.Set("accept-language", "he")
	v.Set("limit", "8")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, nominatimURL+"search?"+v.Encode(), nil)
	req.Header.Set("User-Agent", "B2ME civic pilot (adam@adam1.co.il)")
	res, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("nominatim status %d", res.StatusCode)
	}
	var raw []struct {
		Lat, Lon string
		Display  string `json:"display_name"`
		Address  map[string]string
	}
	if err := json.NewDecoder(res.Body).Decode(&raw); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []addrSuggestion
	for _, x := range raw {
		ad := x.Address
		street := firstNonEmpty(ad["road"], ad["pedestrian"], ad["footway"])
		city := firstNonEmpty(ad["city"], ad["town"], ad["village"], ad["municipality"], ad["hamlet"])
		if city == "" {
			continue
		}
		hood := firstNonEmpty(ad["suburb"], ad["neighbourhood"], ad["quarter"], ad["city_district"])
		if hood == city || hood == street {
			hood = ""
		}
		main, sec := city, ""
		if street != "" {
			main = street
			if hn := ad["house_number"]; hn != "" {
				main += " " + hn
			}
			sec = city
			if hood != "" {
				sec = hood + ", " + city
			}
		} else if hood != "" {
			main, sec = hood, city
		}
		if seen[main+"|"+sec] {
			continue
		}
		seen[main+"|"+sec] = true
		// the id carries everything resolve needs, so no second request to the provider
		id := "osm:" + street + "|" + hood + "|" + city
		out = append(out, addrSuggestion{ID: id, Main: main, Secondary: sec, Street: street, City: city})
	}
	return out, nil
}

func osmResolve(id string) (*addrResolved, error) {
	parts := strings.SplitN(strings.TrimPrefix(id, "osm:"), "|", 3)
	if len(parts) != 3 || strings.TrimSpace(parts[2]) == "" {
		return nil, fmt.Errorf("bad osm id")
	}
	street, hood, city := parts[0], parts[1], parts[2]
	f := []string{}
	for _, p := range []string{street, hood, city} {
		if p != "" {
			f = append(f, p)
		}
	}
	return &addrResolved{Street: street, City: city, Formatted: strings.Join(f, ", "), Hood: hood, InArea: true}, nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// ---------- Google Places (New) ----------

func (a *App) googleDo(ctx context.Context, method, path, fieldMask string, body any, out any) error {
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, _ := http.NewRequestWithContext(ctx, method, googlePlacesURL+path, rd)
	req.Header.Set("X-Goog-Api-Key", a.Cfg.GoogleMapsKey)
	req.Header.Set("Content-Type", "application/json")
	if fieldMask != "" {
		req.Header.Set("X-Goog-FieldMask", fieldMask)
	}
	res, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		var e struct {
			Error struct{ Message string } `json:"error"`
		}
		_ = json.NewDecoder(res.Body).Decode(&e)
		return fmt.Errorf("google status %d: %s", res.StatusCode, e.Error.Message)
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func (a *App) googleSuggest(ctx context.Context, q, session string) ([]addrSuggestion, error) {
	body := map[string]any{
		"input":               q,
		"languageCode":        "he",
		"regionCode":          "il",
		"includedRegionCodes": []string{"il", "ps"},
	}
	if session != "" && len(session) <= 64 {
		body["sessionToken"] = session
	}
	var out struct {
		Suggestions []struct {
			PlacePrediction *struct {
				PlaceID          string `json:"placeId"`
				StructuredFormat struct {
					MainText      struct{ Text string } `json:"mainText"`
					SecondaryText struct{ Text string } `json:"secondaryText"`
				} `json:"structuredFormat"`
				Types []string `json:"types"`
			} `json:"placePrediction"`
		} `json:"suggestions"`
	}
	if err := a.googleDo(ctx, http.MethodPost, "places:autocomplete", "", body, &out); err != nil {
		return nil, err
	}
	var items []addrSuggestion
	for _, s := range out.Suggestions {
		p := s.PlacePrediction
		if p == nil {
			continue
		}
		sec := strings.TrimSuffix(strings.TrimSpace(p.StructuredFormat.SecondaryText.Text), ", ישראל")
		items = append(items, addrSuggestion{ID: "g:" + p.PlaceID, Main: p.StructuredFormat.MainText.Text, Secondary: sec})
	}
	return items, nil
}

func (a *App) googleResolve(ctx context.Context, placeID, session string) (*addrResolved, error) {
	path := "places/" + url.PathEscape(placeID) + "?languageCode=he&regionCode=il"
	if session != "" && len(session) <= 64 {
		path += "&sessionToken=" + url.QueryEscape(session)
	}
	var p struct {
		FormattedAddress string `json:"formattedAddress"`
		Location         struct {
			Latitude  float64 `json:"latitude"`
			Longitude float64 `json:"longitude"`
		} `json:"location"`
		AddressComponents []struct {
			LongText string   `json:"longText"`
			Types    []string `json:"types"`
		} `json:"addressComponents"`
	}
	if err := a.googleDo(ctx, http.MethodGet, path, "formattedAddress,location,addressComponents", nil, &p); err != nil {
		return nil, err
	}
	comp := map[string]string{}
	for _, c := range p.AddressComponents {
		for _, t := range c.Types {
			if _, ok := comp[t]; !ok {
				comp[t] = c.LongText
			}
		}
	}
	street := comp["route"]
	if n := comp["street_number"]; n != "" && street != "" {
		street += " " + n
	}
	city := firstNonEmpty(comp["locality"], comp["administrative_area_level_2"])
	if street == "" {
		street = firstNonEmpty(comp["neighborhood"], comp["sublocality"], comp["premise"])
	}
	hood := firstNonEmpty(comp["neighborhood"], comp["sublocality_level_1"], comp["sublocality"])
	if hood == city || street == hood {
		hood = ""
	}
	if hood == "" && city == "ירושלים" {
		if h, in := nearestHood(p.Location.Latitude, p.Location.Longitude); in {
			hood = h
		}
	}
	formatted := strings.TrimSuffix(p.FormattedAddress, ", ישראל")
	return &addrResolved{Street: street, City: city, Formatted: formatted, Hood: hood, InArea: city != ""}, nil
}
