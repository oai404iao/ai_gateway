package billing

import (
	"errors"
	"math/big"
	"strconv"
	"strings"
)

const (
	ModeToken      = "token"
	ModePerImage   = "per_image"
	ModePerSecond  = "per_second"
	ModePerRequest = "per_request"
)

func ValidMode(mode string) bool {
	switch mode {
	case ModeToken, ModePerImage, ModePerSecond, ModePerRequest:
		return true
	}
	return false
}

func NormalizeMode(mode string) string {
	if mode == "" {
		return ModeToken
	}
	return mode
}

type Usage struct {
	Input         int64  `json:"input_tokens"`
	Cached        int64  `json:"cached_input_tokens"`
	CacheWrite    int64  `json:"cache_write_tokens"`
	Output        int64  `json:"output_tokens"`
	Reasoning     int64  `json:"reasoning_tokens"`
	BillableUnits string `json:"billable_units,omitempty"`
}

type Price struct {
	Input         string `json:"input_unit_price"`
	Cached        string `json:"cached_input_unit_price"`
	CacheWrite    string `json:"cache_write_unit_price"`
	Output        string `json:"output_unit_price"`
	Unit          int64  `json:"price_unit_tokens"`
	Mode          string `json:"billing_mode"`
	FlatUnitPrice string `json:"flat_unit_price"`
}

func (u Usage) Validate() error {
	if u.Input < 0 || u.Output < 0 || u.Cached < 0 || u.Cached > u.Input || u.CacheWrite < 0 || u.CacheWrite > u.Input-u.Cached || u.Reasoning < 0 || u.Reasoning > u.Output {
		return errors.New("invalid canonical usage")
	}
	if u.BillableUnits != "" {
		if _, err := parse(u.BillableUnits); err != nil {
			return errors.New("invalid billable units")
		}
	}
	return nil
}

var errDecimal = errors.New("invalid nonnegative billing decimal")
var ErrOverflow = errors.New("billing precision exceeded")

type decimal struct {
	n     *big.Int
	scale int
}

func parse(s string) (decimal, error) {
	if len(s) > 64 {
		return decimal{}, errDecimal
	}
	whole, fraction, dot := strings.Cut(s, ".")
	if whole == "" || dot && fraction == "" {
		return decimal{}, errDecimal
	}
	digits := whole + fraction
	for i := range len(digits) {
		if digits[i] < '0' || digits[i] > '9' {
			return decimal{}, errDecimal
		}
	}
	n, _ := new(big.Int).SetString(digits, 10)
	return decimal{n, len(fraction)}, nil
}

func pow10(n int) *big.Int { return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil) }

func halfEven(n, d *big.Int) *big.Int {
	q, r := new(big.Int).QuoRem(n, d, new(big.Int))
	if cmp := r.Lsh(r, 1).Cmp(d); cmp > 0 || cmp == 0 && q.Bit(0) != 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}

func (x decimal) rescale(scale int) *big.Int {
	if scale < x.scale {
		return halfEven(x.n, pow10(x.scale-scale))
	}
	if scale == x.scale {
		return x.n
	}
	return new(big.Int).Mul(x.n, pow10(scale-x.scale))
}

func (x decimal) mul(y decimal) decimal {
	return decimal{new(big.Int).Mul(x.n, y.n), x.scale + y.scale}
}

func (x decimal) fixed(scale, precision int) (string, error) {
	digits := x.rescale(scale).String()
	if len(digits) > precision {
		return "", ErrOverflow
	}
	if len(digits) <= scale {
		digits = strings.Repeat("0", scale+1-len(digits)) + digits
	}
	split := len(digits) - scale
	return digits[:split] + "." + digits[split:], nil
}

// NormalizeSeconds rounds a provider's JSON number once, before pricing, so
// the quantity on the receipt can reproduce the charge at NUMERIC(24,6).
func NormalizeSeconds(s string) (string, error) {
	if len(s) > 64 {
		return "", errDecimal
	}
	var exponent int64
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		var err error
		exponent, err = strconv.ParseInt(s[i+1:], 10, 8)
		if err != nil {
			return "", errDecimal
		}
		s = s[:i]
	}
	v, err := parse(s)
	if err != nil {
		return "", err
	}
	v.scale -= int(exponent)
	return v.fixed(6, 24)
}

func product(multipliers []string) (decimal, error) {
	total := decimal{big.NewInt(1), 0}
	for _, s := range multipliers {
		m, err := parse(s)
		if err != nil {
			return decimal{}, err
		}
		total = total.mul(m)
	}
	return total, nil
}

func EffectivePrice(p Price, multipliers ...string) (Price, error) {
	factor, err := product(multipliers)
	if err != nil {
		return Price{}, err
	}
	return p.scaled(factor)
}

func (p Price) scaled(factor decimal) (Price, error) {
	p.Mode = NormalizeMode(p.Mode)
	if !ValidMode(p.Mode) {
		return Price{}, errors.New("invalid billing mode")
	}
	if p.Unit <= 0 {
		return Price{}, errors.New("price unit must be positive")
	}
	if p.FlatUnitPrice == "" {
		p.FlatUnitPrice = "0"
	}
	for _, field := range []*string{&p.FlatUnitPrice, &p.Input, &p.Cached, &p.CacheWrite, &p.Output} {
		value, err := parse(*field)
		if err != nil {
			return Price{}, err
		}
		value = value.mul(factor)
		*field, err = value.fixed(12, 24)
		if err != nil {
			return Price{}, err
		}
	}
	return p, nil
}

func Calculate(p Price, u Usage, multipliers ...string) (string, error) {
	if err := u.Validate(); err != nil {
		return "", err
	}
	p, err := EffectivePrice(p, multipliers...)
	if err != nil {
		return "", err
	}
	if p.Mode != ModeToken {
		unitPrice, err := parse(p.FlatUnitPrice)
		if err != nil {
			return "", err
		}
		rawUnits := u.BillableUnits
		if p.Mode == ModePerRequest && rawUnits == "" {
			rawUnits = "1"
		}
		if rawUnits == "" {
			return "", errors.New("missing billable units")
		}
		units, err := parse(rawUnits)
		if err != nil {
			return "", err
		}
		return unitPrice.mul(units).fixed(8, 24)
	}
	total := new(big.Int)
	for _, line := range [...]struct {
		count int64
		price string
	}{{u.Input - u.Cached - u.CacheWrite, p.Input}, {u.Cached, p.Cached}, {u.CacheWrite, p.CacheWrite}, {u.Output, p.Output}} {
		price, _ := parse(line.price)
		total.Add(total, new(big.Int).Mul(price.n, big.NewInt(line.count)))
	}
	// Snapshot prices have 12 decimal places, amounts have 8.
	divisor := new(big.Int).Mul(big.NewInt(p.Unit), big.NewInt(10000))
	return decimal{halfEven(total, divisor), 8}.fixed(8, 24)
}

func OutputRate(output, totalMS, ttftMS int64) (string, error) {
	if output <= 0 || totalMS < 0 || ttftMS < 0 {
		return "", errors.New("invalid token rate inputs")
	}
	n := new(big.Int).Mul(big.NewInt(output), big.NewInt(1000*10000))
	return decimal{halfEven(n, big.NewInt(max(totalMS-ttftMS, 1))), 4}.fixed(4, 14)
}
