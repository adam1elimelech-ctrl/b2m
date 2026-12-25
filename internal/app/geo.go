package app

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"time"
)

// Hood is a Jerusalem neighbourhood with an approximate centre point.
type Hood struct {
	Name string  `json:"name"`
	Lat  float64 `json:"-"`
	Lng  float64 `json:"-"`
}

// Hoods: approximate centres, used only to pick the nearest neighbourhood. Coordinates are never stored.
var Hoods = []Hood{
	{"גילה", 31.7340, 35.1860}, {"תלפיות", 31.7520, 35.2220}, {"תלפיות מזרח", 31.7480, 35.2360},
	{"ארנונה", 31.7420, 35.2250}, {"הר חומה", 31.7230, 35.2260}, {"קטמון", 31.7620, 35.2080},
	{"בקעה", 31.7580, 35.2200}, {"המושבה הגרמנית", 31.7630, 35.2180}, {"רחביה", 31.7730, 35.2120},
	{"נחלאות", 31.7830, 35.2080}, {"בית הכרם", 31.7790, 35.1880}, {"קריית היובל", 31.7650, 35.1750},
	{"קריית מנחם", 31.7610, 35.1600}, {"גבעת שאול", 31.7900, 35.1900}, {"רמות", 31.8150, 35.1950},
	{"הגבעה הצרפתית", 31.8030, 35.2360}, {"פסגת זאב", 31.8250, 35.2430}, {"מרכז העיר", 31.7810, 35.2170},
}

var jerusalemCentre = [2]float64{31.7780, 35.2150}

func haversineKm(lat1, lng1, lat2, lng2 float64) float64 {
	const r = 6371.0
	dLat := (lat2 - lat1) * math.Pi / 180
	dLng := (lng2 - lng1) * math.Pi / 180
	s := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1*math.Pi/180)*math.Cos(lat2*math.Pi/180)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * r * math.Asin(math.Sqrt(s))
}

// nearestHood returns the closest neighbourhood and whether the point is inside the pilot area (14 km of the centre).
func nearestHood(lat, lng float64) (string, bool) {
	best, bestD := "", math.MaxFloat64
	for _, h := range Hoods {
		if d := haversineKm(lat, lng, h.Lat, h.Lng); d < bestD {
			best, bestD = h.Name, d
		}
	}
	return best, haversineKm(lat, lng, jerusalemCentre[0], jerusalemCentre[1]) <= 14
}

func validHood(name string) bool {
	for _, h := range Hoods {
		if h.Name == name {
			return true
		}
	}
	return false
}

// ipCheck asks ipinfo.io (when a token is set) whether the IP is in Israel and not a VPN / hosting address.
// Without a token the check is reported as "not run" rather than passed.
func (a *App) ipCheck(ctx context.Context, ip string) map[string]any {
	out := map[string]any{"ran": false}
	if a.Cfg.IPInfoToken == "" || ip == "" {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://ipinfo.io/"+ip+"?token="+a.Cfg.IPInfoToken, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return out
	}
	defer res.Body.Close()
	var info struct {
		Country string `json:"country"`
		Privacy struct {
			VPN     bool `json:"vpn"`
			Proxy   bool `json:"proxy"`
			Tor     bool `json:"tor"`
			Hosting bool `json:"hosting"`
		} `json:"privacy"`
	}
	if json.NewDecoder(res.Body).Decode(&info) != nil {
		return out
	}
	out["ran"] = true
	out["country_il"] = info.Country == "IL"
	out["vpn_or_proxy"] = info.Privacy.VPN || info.Privacy.Proxy || info.Privacy.Tor || info.Privacy.Hosting
	return out
}

// ---------- nationwide location ----------

// israelTZ: device time zones that are consistent with being in Israel.
var israelTZ = map[string]bool{"Asia/Jerusalem": true, "Asia/Tel_Aviv": true, "Asia/Hebron": true, "Asia/Gaza": true}

// inIsraelBox is a coarse sanity check before asking a geocoder.
func inIsraelBox(lat, lng float64) bool {
	return lat > 29.3 && lat < 33.45 && lng > 34.15 && lng < 35.95
}

// locate turns a GPS point into a city and neighbourhood (reverse geocoding). The point itself is never stored.
func (a *App) locate(ctx context.Context, lat, lng float64) (city, hood string, ok bool, err error) {
	if !inIsraelBox(lat, lng) {
		return "", "", false, nil
	}
	if a.Cfg.GoogleMapsKey != "" {
		city, hood, ok, err = a.googleReverse(ctx, lat, lng)
		if err == nil {
			return
		}
		a.Log.Warn("google reverse failed, falling back to osm", "err", err)
	}
	city, hood, ok, err = osmReverse(ctx, lat, lng)
	if err != nil {
		// last resort: the Jerusalem neighbourhood table
		if h, in := nearestHood(lat, lng); in {
			return "ירושלים", h, true, nil
		}
	}
	return
}
