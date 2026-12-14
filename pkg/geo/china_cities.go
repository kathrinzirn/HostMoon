package geo

import (
	_ "embed"
	"encoding/json"
	"strings"
)

// Both the map and the server use the same IATA codes and coordinates.
// Additional airport locations: https://ourairports.com/data/ (public domain).
//
//go:embed china_cities.json
var chinaCitiesJSON []byte

type ChinaProbeCity struct {
	IATA     string  `json:"iata"`
	Name     string  `json:"name"`
	City     string  `json:"city"`
	Province string  `json:"province"`
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
}

var ChinaProbeCities []ChinaProbeCity
var chinaByCode = map[string]ChinaProbeCity{}

func init() {
	if err := json.Unmarshal(chinaCitiesJSON, &ChinaProbeCities); err != nil {
		panic(err)
	}
	for _, c := range ChinaProbeCities {
		if _, exists := chinaByCode[c.IATA]; exists {
			panic("duplicate city: " + c.IATA)
		}
		chinaByCode[c.IATA] = c
		Catalog[c.IATA] = Location{IATA: c.IATA, City: c.City, CountryCode: "CN", Flag: "🇨🇳", Region: RegionCN, Lat: c.Lat, Lon: c.Lon}
	}
}

func ChinaProbeCityByIATA(iata string) (ChinaProbeCity, bool) {
	c, ok := chinaByCode[strings.ToUpper(strings.TrimSpace(iata))]
	return c, ok
}
