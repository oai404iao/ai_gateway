package billing

import (
	"errors"
	"math/big"
	"strings"
)

type Usage struct {
	Input      int64 `json:"input_tokens"`
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_tokens"`
	Output     int64 `json:"output_tokens"`
	Reasoning  int64 `json:"reasoning_tokens"`
}

type Price struct {
	Input      string `json:"input_unit_price"`
	Cached     string `json:"cached_input_unit_price"`
	CacheWrite string `json:"cache_write_unit_price"`
	Output     string `json:"output_unit_price"`
	Unit       int64  `json:"price_unit_tokens"`
}

func (u Usage) Validate() error {
	if u.Input < 0 || u.Output < 0 || u.Cached < 0 || u.Cached > u.Input || u.CacheWrite < 0 || u.CacheWrite > u.Input || u.Reasoning < 0 || u.Reasoning > u.Output {
		return errors.New("invalid canonical usage")
	}
	return nil
}

var errDecimal = errors.New("invalid nonnegative billing decimal")
var errOverflow = errors.New("billing precision exceeded")

// Match rust_decimal's 96-bit coefficient and maximum scale of 28 at each arithmetic boundary.
type decimal struct {
	n     *big.Int
	scale int
}

func parse(s string) (decimal, error) {
	if len(s) > 64 {
		return decimal{}, errDecimal
	}
	whole, fraction, dot := strings.Cut(s, ".")
	if whole == "" || dot && fraction == "" || len(fraction) > 28 {
		return decimal{}, errDecimal
	}
	digits := whole + fraction
	for i := range len(digits) {
		if digits[i] < '0' || digits[i] > '9' {
			return decimal{}, errDecimal
		}
	}
	n, _ := new(big.Int).SetString(digits, 10)
	if n.BitLen() > 96 {
		return decimal{}, errOverflow
	}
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

func (x decimal) fit() (decimal, error) {
	for s := min(28, x.scale); s >= 0; s-- {
		if n := x.rescale(s); n.BitLen() <= 96 {
			return decimal{n, s}, nil
		}
	}
	return decimal{}, errOverflow
}

func (x decimal) mul(y decimal) (decimal, error) {
	return decimal{new(big.Int).Mul(x.n, y.n), x.scale + y.scale}.fit()
}

func (x decimal) add(y decimal) (decimal, error) {
	s := max(x.scale, y.scale)
	return decimal{new(big.Int).Add(x.rescale(s), y.rescale(s)), s}.fit()
}

func (x decimal) div(unit int64) (decimal, error) {
	for s := 28; s >= 0; s-- {
		n := halfEven(new(big.Int).Mul(x.n, pow10(s)), new(big.Int).Mul(big.NewInt(unit), pow10(x.scale)))
		if n.BitLen() <= 96 {
			return decimal{n, s}, nil
		}
	}
	return decimal{}, errOverflow
}

func (x decimal) fixed(scale, precision int) (string, error) {
	digits := x.rescale(scale).String()
	if len(digits) > precision {
		return "", errOverflow
	}
	if len(digits) <= scale {
		digits = strings.Repeat("0", scale+1-len(digits)) + digits
	}
	split := len(digits) - scale
	return digits[:split] + "." + digits[split:], nil
}

func product(multipliers []string) (decimal, error) {
	total := decimal{big.NewInt(1), 0}
	for _, s := range multipliers {
		m, err := parse(s)
		if err != nil {
			return decimal{}, err
		}
		total, err = total.mul(m)
		if err != nil {
			return decimal{}, err
		}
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
	if p.Unit <= 0 {
		return Price{}, errors.New("price unit must be positive")
	}
	for _, field := range []*string{&p.Input, &p.Cached, &p.CacheWrite, &p.Output} {
		value, err := parse(*field)
		if err != nil {
			return Price{}, err
		}
		value, err = value.mul(factor)
		if err != nil {
			return Price{}, err
		}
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
	total := decimal{big.NewInt(0), 0}
	for _, line := range [...]struct {
		count int64
		price string
	}{{u.Input - u.Cached, p.Input}, {u.Cached, p.Cached}, {u.CacheWrite, p.CacheWrite}, {u.Output, p.Output}} {
		price, _ := parse(line.price)
		part, err := price.mul(decimal{big.NewInt(line.count), 0})
		if err != nil {
			return "", err
		}
		total, err = total.add(part)
		if err != nil {
			return "", err
		}
	}
	amount, err := total.div(p.Unit)
	if err != nil {
		return "", err
	}
	return amount.fixed(8, 24)
}

// Charge leaves successful and rejected requests without usage unpriced.
func Charge(p Price, u *Usage, outcome string, multipliers ...string) (*string, error) {
	switch outcome {
	case "failed", "cancelled":
		zero := "0.00000000"
		return &zero, nil
	case "succeeded", "rejected":
		if u == nil {
			return nil, nil
		}
	default:
		return nil, errors.New("unknown request outcome")
	}
	amount, err := Calculate(p, *u, multipliers...)
	if err != nil {
		return nil, err
	}
	return &amount, nil
}

func OutputRate(output, totalMS, ttftMS int64) (string, error) {
	if output <= 0 || totalMS < 0 || ttftMS < 0 {
		return "", errors.New("invalid token rate inputs")
	}
	rate, err := decimal{new(big.Int).Mul(big.NewInt(output), big.NewInt(1000)), 0}.div(max(totalMS-ttftMS, 1))
	if err != nil {
		return "", err
	}
	return rate.fixed(4, 14)
}
