package selfservice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/oai404iao/ai_gateway/internal/auth"
)

type options struct {
	ID       *string   `json:"policy_id"`
	Name     *string   `json:"policy_name"`
	Enabled  bool      `json:"policy_enabled"`
	Groups   []group   `json:"groups"`
	Channels []channel `json:"channels"`
}
type group struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Enabled bool     `json:"enabled"`
	Formats []string `json:"api_formats"`
}
type channel struct {
	group
	GroupID      string `json:"channel_group_id"`
	GroupName    string `json:"channel_group_name"`
	GroupEnabled bool   `json:"channel_group_enabled"`
	AutoDisabled bool   `json:"auto_disabled"`
}

func (s *service) options(r *http.Request, p auth.Principal) (any, error) {
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	opts, err := s.scope(ctx, tx, p.UserID)
	if err != nil {
		return nil, err
	}
	return opts, tx.Commit()
}

func (s *service) array(column string) string {
	if s.sqlite {
		return column
	}
	return `array_to_json(` + column + `)::text`
}
func addFormat(formats []string, format string) []string {
	if !slices.Contains(formats, format) {
		formats = append(formats, format)
		slices.Sort(formats)
	}
	return formats
}
func (s *service) scope(ctx context.Context, tx *sql.Tx, owner string) (options, error) {
	o := options{Groups: []group{}, Channels: []channel{}}
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT p.id,p.name,p.enabled,`+s.array("p.allowed_group_ids")+` FROM users u JOIN user_groups g ON g.id=u.user_group_id AND g.deleted_at IS NULL JOIN api_key_policies p ON p.id=COALESCE(u.default_api_key_policy_id,g.default_api_key_policy_id) WHERE u.id=$1 AND u.status='active' AND u.deleted_at IS NULL AND NOT u.is_system`, owner).Scan(&o.ID, &o.Name, &o.Enabled, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return o, nil
	}
	if err != nil || !o.Enabled {
		return o, err
	}
	var allowed []string
	if err = json.Unmarshal([]byte(raw), &allowed); err != nil {
		return o, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT g.id,g.name,g.enabled,c.id,c.name,c.enabled,d.channel_id IS NOT NULL,cap.operation,cap.auto_disabled
 FROM routing_groups g LEFT JOIN upstream_channels c ON c.group_id=g.id AND c.deleted_at IS NULL
 LEFT JOIN api_key_policy_channel_grants d ON d.channel_id=c.id AND d.policy_id=$1
 LEFT JOIN channel_capabilities cap ON cap.channel_id=c.id AND cap.deleted_at IS NULL
 WHERE g.deleted_at IS NULL ORDER BY g.name,g.id,c.name,c.id`, *o.ID)
	if err != nil {
		return o, err
	}
	defer rows.Close()
	for rows.Next() {
		var g group
		var id, name, op *string
		var enabled, auto *bool
		var direct bool
		if err = rows.Scan(&g.ID, &g.Name, &g.Enabled, &id, &name, &enabled, &direct, &op, &auto); err != nil {
			return o, err
		}
		selected := slices.Contains(allowed, g.ID)
		if selected && (len(o.Groups) == 0 || o.Groups[len(o.Groups)-1].ID != g.ID) {
			g.Formats = []string{}
			o.Groups = append(o.Groups, g)
		}
		if id == nil || (!selected && !direct) {
			continue
		}
		if len(o.Channels) == 0 || o.Channels[len(o.Channels)-1].ID != *id {
			o.Channels = append(o.Channels, channel{group: group{*id, *name, *enabled, []string{}}, GroupID: g.ID, GroupName: g.Name, GroupEnabled: g.Enabled, AutoDisabled: op != nil})
		}
		if op == nil {
			continue
		}
		ch := &o.Channels[len(o.Channels)-1]
		ch.AutoDisabled = ch.AutoDisabled && *auto
		format := "open_ai_responses"
		switch *op {
		case "chat_completion":
			format = "open_ai_chat_completions"
		case "images_generation", "images_edit":
			format = "open_ai_images"
		case "anthropic_messages":
			format = "anthropic_messages"
		case "gemini_generate_content":
			format = "gemini_generate_content"
		}
		ch.Formats = addFormat(ch.Formats, format)
		if selected {
			target := &o.Groups[len(o.Groups)-1]
			target.Formats = addFormat(target.Formats, format)
		}
	}
	return o, rows.Err()
}

func (o options) allows(groups, channels []string) error {
	if o.ID == nil {
		return problem{422, "default_api_key_policy_required"}
	}
	if !o.Enabled {
		return problem{422, "default_api_key_policy_disabled"}
	}
	denied := problem{422, "api_key_target_not_allowed"}
	for _, id := range groups {
		if !slices.ContainsFunc(o.Groups, func(g group) bool { return g.ID == id }) {
			return denied
		}
	}
	for _, id := range channels {
		if !slices.ContainsFunc(o.Channels, func(c channel) bool { return c.ID == id }) {
			return denied
		}
	}
	return nil
}
