package consolehttp

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/protocol"
)

const Micros = "2006-01-02T15:04:05.000000Z"

var bridgeReason = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

func ValidLogEnums(q url.Values) bool {
	return (!q.Has("api_format") || protocol.Format(q.Get("api_format")).Valid()) &&
		(!q.Has("api_operation") || protocol.ForOperation(q.Get("api_operation")) != "") &&
		(!q.Has("dispatch") || slices.Contains([]string{"http_full", "ws_full", "ws_delta", "websocket"}, q.Get("dispatch"))) &&
		(!q.Has("bridge_reason") || bridgeReason.MatchString(q.Get("bridge_reason"))) &&
		(!q.Has("bridge_finish_reason") || bridgeReason.MatchString(q.Get("bridge_finish_reason"))) &&
		(!q.Has("outcome") || slices.Contains([]string{"succeeded", "failed", "rejected", "cancelled"}, q.Get("outcome")))
}

func ValidID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u.String() == id
}

func IfMatch(r *http.Request) (time.Time, bool) {
	tags := r.Header.Values("If-Match")
	if len(tags) != 1 || !strings.HasPrefix(tags[0], `"`) || !strings.HasSuffix(tags[0], `Z"`) {
		return time.Time{}, false
	}
	stamp := tags[0][1 : len(tags[0])-1]
	// time.Parse also accepts a one-digit hour and a decimal comma.
	if strings.IndexByte(stamp, ':') != len("2006-01-02T15") || strings.Contains(stamp, ",") {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, stamp)
	return t, err == nil
}

func Write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if status != http.StatusNoContent {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func Error(w http.ResponseWriter, status int, message string) {
	Write(w, status, map[string]string{"error": message})
}
