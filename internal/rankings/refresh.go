package rankings

import (
	"context"
	"database/sql"
	"log/slog"
	"sync"
	"time"
)

const refreshLock int64 = 0x5350454E445F4C42

var running sync.Map

func Run(ctx context.Context, db *sql.DB, sqlite bool) {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := Refresh(ctx, db, sqlite, time.Now()); err != nil && ctx.Err() == nil {
			slog.Error("spend leaderboard refresh failed", "error_type", errorKind(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func errorKind(err error) string {
	if e, ok := err.(interface{ SQLState() string }); ok {
		return e.SQLState()
	}
	return "database"
}

func Refresh(ctx context.Context, db *sql.DB, sqlite bool, now time.Time) error {
	if _, exists := running.LoadOrStore(db, struct{}{}); exists {
		return nil
	}
	defer running.Delete(db)
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if sqlite {
		if err = installSum(conn); err != nil {
			return err
		}
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	group, periods, order := postgresGroup, postgresPeriods, "cost_amount"
	if sqlite {
		group, periods, order = sqliteGroup, sqlitePeriods, "cost_amount COLLATE ag_decimal"
		if _, err = tx.ExecContext(ctx, `SELECT ag_set_time($1)`, now.UnixMicro()); err != nil {
			return err
		}
	} else {
		var acquired bool
		if err = tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock($1)`, refreshLock).Scan(&acquired); err != nil || !acquired {
			return err
		}
	}
	instant := now.UTC().Format("2006-01-02T15:04:05.000000Z")
	local := now.UTC().Add(8 * time.Hour)
	week := local.AddDate(0, 0, -(int(local.Weekday())+6)%7)
	month := local.AddDate(0, 0, 1-local.Day())
	for _, p := range []struct {
		name       string
		start, end time.Time
	}{{"day", local, local.AddDate(0, 0, 1)}, {"week", week, week.AddDate(0, 0, 7)}, {"month", month, month.AddDate(0, 1, 0)}} {
		_, err = tx.ExecContext(ctx, `INSERT INTO spend_leaderboard_periods(period,period_start,period_end,refreshed_at,total_cost_amount)
 VALUES ($1,$2,$3,$4,'0') ON CONFLICT(period,period_start) DO UPDATE SET refreshed_at=excluded.refreshed_at`, p.name, p.start.Format(time.DateOnly), p.end.Format(time.DateOnly), instant)
		if err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, group); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, periods+periodConflict, instant); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, rankStart+order+rankEnd); err != nil {
		return err
	}
	if sqlite {
		if _, err = tx.ExecContext(ctx, `DROP TABLE temp.spend_rows`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const postgresGroup = `CREATE TEMP TABLE spend_rows ON COMMIT DROP AS
 SELECT period, date_trunc(period,started_at AT TIME ZONE 'Asia/Shanghai')::date AS period_start,
        user_id,count(*) AS request_count,count(cost_amount) AS priced_request_count,
        least(9223372036854775807,coalesce(sum(coalesce(input_tokens,0)::numeric+coalesce(output_tokens,0)) FILTER (WHERE usage_state='final'),0))::bigint AS total_tokens,sum(cost_amount) AS cost_amount
 FROM request_metering_facts CROSS JOIN (VALUES ('day'),('week'),('month')) AS windows(period)
 WHERE request_source='client' GROUP BY period,period_start,user_id HAVING count(cost_amount)>0`

const sqliteGroup = `CREATE TEMP TABLE spend_rows AS
 WITH clients AS (SELECT date(substr(started_at,1,19)||'Z','+8 hours') AS day,user_id,cost_amount,usage_state,input_tokens,output_tokens
                 FROM request_metering_facts WHERE request_source='client'),
      windows(period) AS (VALUES ('day'),('week'),('month'))
 SELECT period, CASE period WHEN 'day' THEN day
               WHEN 'week' THEN date(day,'-'||((CAST(strftime('%w',day) AS INTEGER)+6)%7)||' days')
               ELSE date(day,'start of month') END AS period_start,
        user_id,count(*) AS request_count,count(cost_amount) AS priced_request_count,
        coalesce(ag_token_sum(input_tokens,output_tokens) FILTER (WHERE usage_state='final'),0) AS total_tokens,ag_spend_sum(cost_amount) AS cost_amount
 FROM clients CROSS JOIN windows GROUP BY period,period_start,user_id HAVING count(cost_amount)>0`

const postgresPeriods = `INSERT INTO spend_leaderboard_periods(period,period_start,period_end,refreshed_at,total_cost_amount)
 SELECT period,period_start,CASE period WHEN 'day' THEN period_start+1 WHEN 'week' THEN period_start+7
                            ELSE (period_start+interval '1 month')::date END, $1, sum(cost_amount)
 FROM spend_rows GROUP BY period,period_start`

const sqlitePeriods = `INSERT INTO spend_leaderboard_periods(period,period_start,period_end,refreshed_at,total_cost_amount)
 SELECT period,period_start,date(period_start,CASE period WHEN 'day' THEN '+1 day' WHEN 'week' THEN '+7 days' ELSE '+1 month' END),
        $1,ag_spend_sum(cost_amount)
 FROM spend_rows GROUP BY period,period_start`

const periodConflict = `
 ON CONFLICT(period,period_start) DO UPDATE SET period_end=excluded.period_end,
 refreshed_at=excluded.refreshed_at,total_cost_amount=excluded.total_cost_amount`

const rankStart = `INSERT INTO spend_leaderboard_entries(period,period_start,user_id,rank,request_count,priced_request_count,total_tokens,cost_amount)
 SELECT period,period_start,user_id,row_number() OVER(PARTITION BY period,period_start ORDER BY `
const rankEnd = ` DESC,request_count DESC,user_id),request_count,priced_request_count,total_tokens,cost_amount
 FROM spend_rows WHERE TRUE
 ON CONFLICT(period,period_start,user_id) DO UPDATE SET rank=excluded.rank,request_count=excluded.request_count,
   priced_request_count=excluded.priced_request_count,total_tokens=excluded.total_tokens,cost_amount=excluded.cost_amount
 WHERE (spend_leaderboard_entries.rank,spend_leaderboard_entries.request_count,spend_leaderboard_entries.priced_request_count,
        spend_leaderboard_entries.total_tokens,spend_leaderboard_entries.cost_amount)
   IS DISTINCT FROM (excluded.rank,excluded.request_count,excluded.priced_request_count,excluded.total_tokens,excluded.cost_amount)`
