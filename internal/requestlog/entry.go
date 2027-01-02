package requestlog

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/ledger"
)

type Client struct {
	Kind, SessionSource, SessionID string
}

type LogEntry struct {
	columns string
	args    []any
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func rate(e ledger.Event) any {
	if e.Usage == nil || e.Usage.OutputTokens <= 0 || e.TTFTMS == nil {
		return nil
	}
	rate, err := billing.OutputRate(e.Usage.OutputTokens, int64(e.TotalDurationMS), int64(*e.TTFTMS))
	if err != nil {
		return nil
	}
	return strings.TrimRight(strings.TrimRight(rate, "0"), ".")
}

func NewEntry(e ledger.Event, client Client) LogEntry {
	var r LogEntry
	r.columns, r.args = e.FactColumns()
	r.columns += ",target_operation,dispatch,client_kind,session_source,session_id"
	r.args = append(r.args, nullable(e.TargetOperation), nullable(e.Dispatch), nullable(client.Kind), nullable(client.SessionSource), nullable(client.SessionID))
	r.columns += ",bridge_reason,bridge_finish_reason"
	r.args = append(r.args, nullable(e.BridgeReason), nullable(e.BridgeFinishReason))

	r.columns += ",provider_kind,allow_extra_credits,expected_funding_source,actual_funding_source,credits_cost,credits_unit"
	r.args = append(r.args, nullable(e.ProviderKind), e.AllowExtraCredits, nullable(e.ExpectedFundingSource), nullable(e.ActualFundingSource), nullable(e.CreditsCost), nullable(e.CreditsUnit))
	var status any
	if e.StatusCode != 0 {
		status = e.StatusCode
	}
	r.columns += ",response_status_code,ttft_ms,total_duration_ms,output_tokens_per_second,error_code,error_summary,reasoning_effort,requested_service_tier,service_tier,response_model"
	r.args = append(r.args, status, e.TTFTMS, e.TotalDurationMS, rate(e), nullable(e.ErrorCode), nullable(e.ErrorSummary), nullable(e.ReasoningEffort), nullable(e.RequestedServiceTier), nullable(e.ServiceTier), nullable(e.ResponseModel))
	for i, v := range r.args {
		switch x := v.(type) {
		case *bool:
			r.args[i] = nil
			if x != nil {
				r.args[i] = *x
			}
		case *int:
			r.args[i] = nil
			if x != nil {
				r.args[i] = *x
			}
		case string:
			r.args[i] = strings.Clone(x)
		}
	}
	return r
}

func (r LogEntry) write(ctx context.Context, db *sql.DB, sqlite bool, id string) error {
	table := "public._gateway_database_identity"
	if sqlite {
		table = "_gateway_sqlite_identity"
	}
	params := make([]string, len(r.args))
	for i := range params {
		params[i] = fmt.Sprintf("$%d", i+1)
	}
	query := "INSERT INTO request_logs (" + r.columns + ") SELECT " + strings.Join(params, ",") + " FROM " + table + fmt.Sprintf(" WHERE CAST(database_id AS TEXT)=$%d", len(params)+1)
	result, err := db.ExecContext(ctx, query, append(r.args, id)...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return sql.ErrNoRows
	}
	return err
}
