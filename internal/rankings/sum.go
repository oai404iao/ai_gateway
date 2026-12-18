package rankings

import (
	"database/sql"
	"errors"
	"iter"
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
