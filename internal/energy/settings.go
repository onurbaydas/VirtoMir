package energy

import (
	_ "embed"
	"encoding/json"
	"math"
	"strings"

	"github.com/onurbaydas/virtomir/internal/resilience/shared"
)

// HostWatts is what an admin knows about a host whose sensors do not cover all of it.
type HostWatts struct {
	Idle float64 `json:"idle"`
	Full float64 `json:"full"`
}

// Settings are the same on every member.
type Settings struct {
	// PricePerKWh in Currency; 0: no costs are shown.
	PricePerKWh float64 `json:"pricePerKWh"`
	Currency    string  `json:"currency"`
	// Country picks the grams of CO2 per kWh of its electricity; GramsPerKWh beats it.
	Country     string  `json:"country,omitempty"`
	GramsPerKWh float64 `json:"gramsPerKWh"`
	// Overhead is what cooling and power supplies of the room add: 1.5 is half as much again
	// (known as PUE). 1: nothing.
	Overhead float64 `json:"overhead"`
	// Hosts are entered values by member ID.
	Hosts map[string]HostWatts `json:"hosts"`
}

// Country is the electricity of a country: grams of CO2 equivalents per kWh over its life
// cycle. Data: Ember, processed by Our World in Data, CC BY 4.0
// (https://ourworldindata.org/grapher/carbon-intensity-electricity).
type Country struct {
	Code  string  `json:"code"`
	Name  string  `json:"name"`
	Year  int     `json:"year"`
	Grams float64 `json:"grams"`
}

//go:embed carbon.json
var carbonJSON []byte

// Countries lists what is known, by name.
var Countries = func() []Country {
	var out []Country
	if err := json.Unmarshal(carbonJSON, &out); err != nil {
		panic(err)
	}
	return out
}()

// Grams of CO2 per kWh; 0 when nobody said.
func (s Settings) Grams() float64 {
	if s.GramsPerKWh > 0 {
		return s.GramsPerKWh
	}
	for _, c := range Countries {
		if c.Code == s.Country {
			return c.Grams
		}
	}
	return 0
}

// Check fills defaults in and refuses bad values.
func Check(s *Settings) error {
	s.Currency = strings.ToUpper(strings.TrimSpace(s.Currency))
	if s.Currency == "" {
		s.Currency = "EUR"
	}
	if len(s.Currency) != 3 || strings.Trim(s.Currency, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
		return shared.Invalidf("a currency is three letters, like EUR")
	}
	if s.Overhead == 0 {
		s.Overhead = 1
	}
	bad := func(v, low, high float64) bool { return math.IsNaN(v) || v < low || v > high }
	switch {
	case bad(s.PricePerKWh, 0, 1e6):
		return shared.Invalidf("the price of a kWh cannot be %g", s.PricePerKWh)
	case bad(s.GramsPerKWh, 0, 5000):
		return shared.Invalidf("a kWh causes between 0 and 5000 g of CO2, not %g", s.GramsPerKWh)
	case bad(s.Overhead, 1, 5):
		return shared.Invalidf("the room's overhead is a factor from 1 to 5, not %g", s.Overhead)
	}
	if s.Country != "" {
		known := false
		for _, c := range Countries {
			known = known || c.Code == s.Country
		}
		if !known {
			return shared.Invalidf("no data for the country %q", s.Country)
		}
	}
	if s.Hosts == nil {
		s.Hosts = map[string]HostWatts{}
	}
	for id, h := range s.Hosts {
		switch {
		case h == HostWatts{}:
			delete(s.Hosts, id)
		case bad(h.Idle, 1, 1e5) || bad(h.Full, 1, 1e5) || h.Full < h.Idle:
			return shared.Invalidf("a host draws some watts with nothing to do, and at least as many under full load")
		}
	}
	return nil
}
