package consolehttp

import (
	"bytes"
	json "encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
)

const (
	ConsoleLimitOnly = 0
	BodyLimit        = 256 << 10
)

var (
	errMedia = errors.New("unsupported media type")
	errLarge = errors.New("body too large")
	errJSON  = errors.New("invalid JSON object")
)

func Body(r *http.Request, limit int64) ([]byte, error) {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || len(r.Header.Values("Content-Type")) != 1 || len(r.Header.Values("Content-Encoding")) != 0 {
		return nil, errMedia
	}
	body := r.Body
	if limit != ConsoleLimitOnly {
		body = http.MaxBytesReader(nil, body, limit)
	}
	b, err := io.ReadAll(body)
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			return nil, errLarge
		}
		return nil, errJSON
	}
	return b, nil
}

func Decode(b []byte, dst any) bool {
	b = bytes.TrimLeft(b, " \n\r\t")
	return len(b) > 0 && b[0] == '{' && json.Unmarshal(b, dst, json.RejectUnknownMembers(true)) == nil
}

func Bind(r *http.Request, limit int64, dst any) error {
	b, err := Body(r, limit)
	if err != nil {
		return err
	}
	if !Decode(b, dst) {
		return errJSON
	}
	return nil
}

func RequestError(w http.ResponseWriter, err error) bool {
	switch err {
	case errMedia:
		Error(w, 415, "request rejected")
	case errLarge:
		Error(w, 413, "request rejected")
	case errJSON:
		Error(w, 422, "request rejected")
	default:
		return false
	}
	return true
}

func Read(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	return !RequestError(w, Bind(r, limit, dst))
}
