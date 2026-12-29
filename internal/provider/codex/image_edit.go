package codex

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/oai404iao/ai_gateway/internal/body"
)

var errInvalidMultipart = errors.New("invalid_multipart")

func imageEdit(ctx context.Context, contentType string, upload io.ReadCloser, create func() (body.EditFile, error)) (io.ReadCloser, int64, error) {
	if upload == nil {
		return nil, 0, errInvalidMultipart
	}
	defer upload.Close()
	typ, p, err := mime.ParseMediaType(contentType)
	boundary := p["boundary"]
	if err != nil || typ != "multipart/form-data" || len(boundary) == 0 || len(boundary) > 70 {
		return nil, 0, errInvalidMultipart
	}
	if create == nil {
		return nil, 0, body.ErrStorage
	}
	f, err := create()
	if err != nil {
		return nil, 0, err
	}
	w := bufio.NewWriterSize(f, 32<<10)
	input := &body.EditReader{Reader: upload}
	err = writeImageEdit(ctx, w, multipart.NewReader(input, boundary))
	if err == nil {
		if _, e := io.Copy(io.Discard, input); e != nil {
			err = errInvalidMultipart
		}
	}
	if input.StorageErr != nil {
		err = input.StorageErr
	}
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	length, err := f.Rewind()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, length, nil
}

func writeImageEdit(ctx context.Context, w *bufio.Writer, r *multipart.Reader) error {
	if _, err := w.WriteString(`{"images":[`); err != nil {
		return err
	}
	fields := map[string]string{}
	count, textCount, remaining := 0, 0, 256<<10
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		p, err := r.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil || p.FormName() == "" {
			return errInvalidMultipart
		}
		name := p.FormName()
		if name == "image" || name == "image[]" {
			if count >= 5 {
				return errInvalidMultipart
			}
			if count > 0 {
				if err := w.WriteByte(','); err != nil {
					return err
				}
			}
			if err := writeImagePart(ctx, w, p); err != nil {
				return err
			}
			count++
			continue
		}
		textCount++
		if textCount > 128 || p.FileName() != "" {
			return errInvalidMultipart
		}
		data, err := io.ReadAll(io.LimitReader(p, int64(remaining)+1))
		if err != nil || len(data) > remaining || !utf8.Valid(data) {
			return errInvalidMultipart
		}
		remaining -= len(data)
		switch name {
		case "mask", "input_fidelity", "output_compression":
			return errInvalidMultipart
		case "prompt", "model", "background", "quality", "size", "n", "output_format", "frame_count", "frame_duration_ms", "stream":
			if _, ok := fields[name]; ok {
				return errInvalidMultipart
			}
			fields[name] = string(data)
		}
	}
	if count == 0 {
		return errInvalidMultipart
	}
	suffix, err := imageEditFields(fields)
	if err != nil {
		return err
	}
	if _, err := w.WriteString(`],`); err != nil {
		return err
	}
	if _, err := w.Write(suffix[1:]); err != nil {
		return err
	}
	return w.Flush()
}

func writeImagePart(ctx context.Context, w *bufio.Writer, p *multipart.Part) error {
	typ, _, err := mime.ParseMediaType(p.Header.Get("Content-Type"))
	if err != nil {
		typ = map[string]string{".png": "image/png", ".jpeg": "image/jpeg", ".jpg": "image/jpeg", ".webp": "image/webp", ".gif": "image/gif"}[strings.ToLower(filepath.Ext(p.FileName()))]
	}
	if !strings.HasPrefix(typ, "image/") || len(typ) > 128 {
		return errInvalidMultipart
	}
	if _, err := w.WriteString(`{"image_url":"data:` + typ + `;base64,`); err != nil {
		return err
	}
	enc := base64.NewEncoder(base64.StdEncoding, w)
	var buf [32 << 10]byte
	seen := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := p.Read(buf[:])
		if n > 0 {
			seen = true
			if _, e := enc.Write(buf[:n]); e != nil {
				return e
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return errInvalidMultipart
		}
	}
	if !seen {
		return errInvalidMultipart
	}
	if err := enc.Close(); err != nil {
		return err
	}
	_, err = w.WriteString(`"}`)
	return err
}

func imageEditFields(fields map[string]string) ([]byte, error) {
	out := map[string]any{}
	for _, name := range []string{"model", "prompt"} {
		if _, ok := fields[name]; !ok {
			return nil, errInvalidMultipart
		}
	}
	for name, value := range fields {
		switch name {
		case "background":
			if value != "transparent" && value != "opaque" && value != "auto" {
				return nil, errInvalidMultipart
			}
		case "quality":
			if value != "low" && value != "medium" && value != "high" && value != "auto" {
				return nil, errInvalidMultipart
			}
		case "stream":
			if v := strings.TrimSpace(value); v != "0" && !strings.EqualFold(v, "false") {
				return nil, errInvalidMultipart
			}
			continue
		case "output_format":
			if value != "gif" {
				continue
			}
		case "n", "frame_count", "frame_duration_ms":
			if name == "n" {
				value = strings.TrimSpace(value)
			}
			n, err := strconv.ParseUint(strings.TrimPrefix(value, "+"), 10, 64)
			if err != nil || name != "n" && (fields["output_format"] != "gif" || !validFrame(name, n)) {
				return nil, errInvalidMultipart
			}
			out[name] = n
			continue
		}
		out[name] = value
	}
	return json.Marshal(out)
}
