package sessionmap

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

type Type string

const (
	TypeSession       Type = "session"
	TypeTurn          Type = "turn"
	TypeContextWindow Type = "context_window"
)

type Key struct {
	Type     Type
	ClientID string
}

var ErrUnavailable = errors.New("session identity mapping unavailable")

const (
	maxIdentityLen = 512
	queryChunkSize = 400
	dbTimeout      = 5 * time.Second
)

type Store struct {
	db *sql.DB
}

func NewStore(db *sql.DB) *Store {
	if db == nil {
		return nil
	}
	return &Store{db: db}
}

func NormalizeID(raw string) (string, bool) {
	v := strings.TrimSpace(raw)
	if v == "" || len(v) > maxIdentityLen || strings.ContainsRune(v, 0) {
		return "", false
	}
	if len(v) == 36 && uuid.Validate(v) == nil {
		v = strings.ToLower(v)
	}
	return v, true
}

func newGatewayID() string {
	if id, err := uuid.NewV7(); err == nil {
		return id.String()
	}
	return uuid.NewString()
}

func (s *Store) Resolve(ctx context.Context, credentialID string, keys []Key) (map[Key]string, error) {
	if len(keys) == 0 {
		return map[Key]string{}, nil
	}
	if s == nil || s.db == nil || credentialID == "" {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()

	byType := make(map[Type][]string, 3)
	seen := make(map[Key]bool, len(keys))
	for _, k := range keys {
		norm, ok := NormalizeID(k.ClientID)
		if !ok {
			continue
		}
		nk := Key{Type: k.Type, ClientID: norm}
		if seen[nk] {
			continue
		}
		seen[nk] = true
		byType[nk.Type] = append(byType[nk.Type], nk.ClientID)
	}
	if len(seen) == 0 {
		return map[Key]string{}, nil
	}

	for attempt := 1; ; attempt++ {
		ids, err := s.resolve(ctx, credentialID, byType, seen)
		if err == nil {
			return ids, nil
		}
		var pg *pgconn.PgError
		if attempt >= 4 || ctx.Err() != nil || !errors.As(err, &pg) || pg.Code != "40001" && pg.Code != "40P01" {
			return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
	}
}

func (s *Store) resolve(ctx context.Context, credentialID string, byType map[Type][]string, seen map[Key]bool) (map[Key]string, error) {
	resolved := make(map[Key]string, len(seen))
	if err := s.selectExisting(ctx, s.db, credentialID, byType, resolved); err != nil {
		return nil, err
	}

	var missing []Key
	for k := range seen {
		if _, ok := resolved[k]; !ok {
			missing = append(missing, k)
		}
	}
	if len(missing) == 0 {
		return resolved, nil
	}
	// Every writer must acquire overlapping unique-index entries in the same order.
	slices.SortFunc(missing, func(a, b Key) int {
		return cmp.Or(cmp.Compare(a.Type, b.Type), strings.Compare(a.ClientID, b.ClientID))
	})

	// Match the serializable soft-delete transaction even when its snapshot predates this insert.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	live := `SELECT 1 FROM upstream_credentials WHERE id=$1 AND deleted_at IS NULL`
	if _, pg := s.db.Driver().(*stdlib.Driver); pg {
		live += ` FOR SHARE`
	}
	var one int
	if err := tx.QueryRowContext(ctx, live, credentialID).Scan(&one); err != nil {
		return nil, err
	}

	conflicts := make(map[Type][]string)
	for _, k := range missing {
		gid := newGatewayID()
		res, err := tx.ExecContext(
			ctx,
			`INSERT INTO credential_identity_mappings (credential_id, identity_type, client_identity, gateway_identity)
			 VALUES ($1, $2, $3, $4)
			 ON CONFLICT (credential_id, identity_type, client_identity) DO NOTHING`,
			credentialID, string(k.Type), k.ClientID, gid,
		)
		if err != nil {
			return nil, err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			conflicts[k.Type] = append(conflicts[k.Type], k.ClientID)
		} else {
			resolved[k] = gid
		}
	}
	if len(conflicts) > 0 {
		if err := s.selectExisting(ctx, tx, credentialID, conflicts, resolved); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for k := range seen {
		if resolved[k] == "" {
			return nil, sql.ErrNoRows
		}
	}
	return resolved, nil
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Store) selectExisting(ctx context.Context, q queryer, credentialID string, byType map[Type][]string, out map[Key]string) error {
	for typ, ids := range byType {
		for start := 0; start < len(ids); start += queryChunkSize {
			end := min(start+queryChunkSize, len(ids))
			chunk := ids[start:end]
			placeholders := make([]string, len(chunk))
			args := make([]any, 0, len(chunk)+2)
			args = append(args, credentialID, string(typ))
			for i, id := range chunk {
				placeholders[i] = fmt.Sprintf("$%d", i+3)
				args = append(args, id)
			}
			query := fmt.Sprintf(
				`SELECT client_identity, gateway_identity FROM credential_identity_mappings WHERE credential_id=$1 AND identity_type=$2 AND client_identity IN (%s)`,
				strings.Join(placeholders, ","),
			)
			rows, err := q.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var clientID, gatewayID string
				if err := rows.Scan(&clientID, &gatewayID); err != nil {
					rows.Close()
					return err
				}
				out[Key{Type: typ, ClientID: clientID}] = gatewayID
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}
	}
	return nil
}

func (s *Store) Reverse(ctx context.Context, credentialID string, typ Type, gatewayIDs []string) (map[string]string, error) {
	if len(gatewayIDs) == 0 || s == nil || s.db == nil || credentialID == "" {
		return map[string]string{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()

	out := make(map[string]string, len(gatewayIDs))
	for start := 0; start < len(gatewayIDs); start += queryChunkSize {
		end := min(start+queryChunkSize, len(gatewayIDs))
		chunk := gatewayIDs[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)+2)
		args = append(args, credentialID, string(typ))
		for i, id := range chunk {
			placeholders[i] = fmt.Sprintf("$%d", i+3)
			args = append(args, id)
		}
		query := fmt.Sprintf(
			`SELECT gateway_identity, client_identity FROM credential_identity_mappings WHERE credential_id=$1 AND identity_type=$2 AND gateway_identity IN (%s)`,
			strings.Join(placeholders, ","),
		)
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		for rows.Next() {
			var gatewayID, clientID string
			if err := rows.Scan(&gatewayID, &clientID); err != nil {
				rows.Close()
				return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
			}
			out[gatewayID] = clientID
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		rows.Close()
	}
	return out, nil
}
