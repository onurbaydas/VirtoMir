// Package billing meters what customers' machines use and turns it into invoices: hourly
// metering, price lists with dates, discounts, tax, credit notes and budgets. Money is counted
// in whole minor units (cents) and prices in millionths; nothing here is a floating-point
// number. VirtoMir takes no payments, and its invoices are documents for people: whether they
// are valid as electronic invoices somewhere is not claimed.
package billing

import (
	"bytes"
	"encoding/json"
	"maps"
	"math"
	"math/big"
	"slices"
	"strings"

	"github.com/onurbaydas/virtomir/internal/sharedstore"
)

var invalidf = sharedstore.Invalidf

// Dec is an exact decimal with six digits behind the point: a price or a percentage. In JSON it
// is a string.
type Dec int64

const decDigits = 6

// ParseDec reads "0.0125". More than six digits behind the point are refused, not rounded.
func ParseDec(s string) (Dec, error) {
	s = strings.TrimSpace(s)
	n, neg := strings.CutPrefix(s, "-")
	whole, frac, point := strings.Cut(n, ".")
	if whole == "" || point && frac == "" || len(whole) > 12 || strings.Trim(whole+frac, "0123456789") != "" {
		return 0, invalidf("%q is not a number like 0.0125", s)
	}
	if len(frac) > decDigits {
		return 0, invalidf("%s has more than %d digits behind the point", s, decDigits)
	}
	var v int64
	for _, c := range whole + frac + strings.Repeat("0", decDigits-len(frac)) {
		v = v*10 + int64(c-'0')
	}
	if neg {
		v = -v
	}
	return Dec(v), nil
}

func (d Dec) String() string {
	s := strings.TrimRight(point(int64(d), decDigits), "0")
	return strings.TrimSuffix(s, ".")
}

func (d Dec) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }

// UnmarshalJSON takes "0.0125" and also 0.0125, read digit by digit.
func (d *Dec) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	var s string
	if len(b) > 0 && b[0] == '"' {
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
	} else {
		s = string(b)
	}
	v, err := ParseDec(s)
	*d = v
	return err
}

// Minor is an amount in the smallest unit of its currency.
type Minor int64

// point writes v with a decimal point before its last digits.
func point(v int64, digits int) string {
	s, sign := new(big.Int).Abs(big.NewInt(v)).String(), ""
	if v < 0 {
		sign = "-"
	}
	if digits == 0 {
		return sign + s
	}
	if len(s) <= digits {
		s = strings.Repeat("0", digits+1-len(s)) + s
	}
	return sign + s[:len(s)-digits] + "." + s[len(s)-digits:]
}

// currencies that can be billed in, with the digits of their minor unit.
var currencies = map[string]int{
	"EUR": 2, "USD": 2, "GBP": 2, "CHF": 2, "TRY": 2, "PLN": 2, "CZK": 2, "HUF": 2, "RON": 2, "SEK": 2, "NOK": 2, "DKK": 2, "ISK": 0,
	"RSD": 2, "UAH": 2, "GEL": 2, "AZN": 2, "KZT": 2, "CAD": 2, "AUD": 2, "NZD": 2, "SGD": 2, "HKD": 2, "JPY": 0, "KRW": 0, "CNY": 2,
	"TWD": 2, "INR": 2, "IDR": 2, "MYR": 2, "THB": 2, "PHP": 2, "VND": 0, "BRL": 2, "MXN": 2, "CLP": 0, "COP": 2, "ARS": 2, "PEN": 2,
	"ZAR": 2, "EGP": 2, "MAD": 2, "NGN": 2, "KES": 2, "ILS": 2, "AED": 2, "SAR": 2, "QAR": 2, "KWD": 3, "BHD": 3, "OMR": 3, "JOD": 3, "TND": 3,
}

// Digits of a currency's minor unit; ok is false for one that is not known.
func Digits(currency string) (int, bool) {
	d, ok := currencies[currency]
	return d, ok
}

// Format writes an amount with its currency: "1234.50 EUR".
func (m Minor) Format(currency string) string {
	return point(int64(m), currencies[currency]) + " " + currency
}

var (
	million = big.NewInt(1_000_000)
)

func pow10(n int) *big.Int { return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil) }

// divRound is a/b, halves away from zero (b > 0).
func divRound(a, b *big.Int) (int64, error) {
	neg := a.Sign() < 0
	n := new(big.Int).Abs(a)
	n.Add(n.Lsh(n, 1), b)
	n.Quo(n, new(big.Int).Lsh(b, 1))
	if !n.IsInt64() || n.Int64() == math.MaxInt64 {
		return 0, invalidf("an amount is too large to be billed")
	}
	if neg {
		return -n.Int64(), nil
	}
	return n.Int64(), nil
}

// cost is price for quantity/unit of something, rounded once.
func cost(price Dec, quantity, unit int64, currency string) (Minor, error) {
	a := new(big.Int).Mul(big.NewInt(int64(price)), big.NewInt(quantity))
	a.Mul(a, pow10(currencies[currency]))
	v, err := divRound(a, new(big.Int).Mul(million, big.NewInt(unit)))
	return Minor(v), err
}

// percent is p percent of m, rounded.
func percent(m Minor, p Dec) (Minor, error) {
	v, err := divRound(new(big.Int).Mul(big.NewInt(int64(m)), big.NewInt(int64(p))), big.NewInt(100_000_000))
	return Minor(v), err
}

// add sums without wrapping around.
func add(a, b Minor) (Minor, error) {
	s := new(big.Int).Add(big.NewInt(int64(a)), big.NewInt(int64(b)))
	if !s.IsInt64() {
		return 0, invalidf("an amount is too large to be billed")
	}
	return Minor(s.Int64()), nil
}

// amount writes quantity/unit with four digits, for people; the invoice is calculated from the
// exact numbers.
func amount(quantity, unit int64) string {
	v, err := divRound(new(big.Int).Mul(big.NewInt(quantity), pow10(4)), big.NewInt(unit))
	if err != nil {
		return "?"
	}
	return point(v, 4)
}

// Currencies that can be billed in, by code.
func Currencies() []string { return slices.Sorted(maps.Keys(currencies)) }
