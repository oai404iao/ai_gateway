package rankings

import (
	"database/sql"
	"errors"
	"iter"
	"math"
	"math/big"
	"strings"

	sqlite "github.com/ncruces/go-sqlite3"
)

func installSum(conn *sql.Conn) error {
	return conn.Raw(func(raw any) error {
		c, ok := raw.(interface{ Raw() *sqlite.Conn })
		if !ok {
			return errors.New("unsupported SQLite connection")
		}
		if err := c.Raw().CreateAggregateFunction("ag_token_sum", 2, sqlite.DETERMINISTIC|sqlite.INNOCUOUS, tokenSum); err != nil {
			return err
		}
		return c.Raw().CreateAggregateFunction("ag_spend_sum", 1, sqlite.DETERMINISTIC|sqlite.INNOCUOUS, sum)
	})
}

func sum(ctx *sqlite.Context, rows iter.Seq[[]sqlite.Value]) {
	var total, value big.Rat
	for args := range rows {
		if args[0].Type() == sqlite.NULL {
			continue
		}
		if _, ok := value.SetString(args[0].Text()); !ok {
			ctx.ResultError(errors.New("invalid spend amount"))
			return
		}
		total.Add(&total, &value)
	}
	ctx.ResultText(strings.TrimRight(strings.TrimRight(total.FloatString(8), "0"), "."))
}

func tokenSum(ctx *sqlite.Context, rows iter.Seq[[]sqlite.Value]) {
	var total int64
	for args := range rows {
		for _, v := range args {
			total += min(v.Int64(), math.MaxInt64-total)
		}
	}
	ctx.ResultInt64(total)
}
