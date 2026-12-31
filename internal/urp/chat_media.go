package urp

import (
	"cmp"
	"net/url"
	"strings"
)

func (n node) result() any {
	if n.blocks != nil {
		return n.blocks
	}
	return n.value
}

func (r *request) resultContent(n *node, v any, path string) error {
	if blocks := list(v); blocks != nil && len(blocks) == 0 {
		return nil
	}
	if s, ok := v.(string); ok {
		n.value = s
		return nil
	}
	parts, err := r.parts(v, path, "tool")
	if err != nil {
		return err
	}
	var text strings.Builder
	for _, part := range parts {
		if part.kind == "media" {
			n.blocks = append(n.blocks, part.media)
			continue
		}
		if r.Target == gemini {
			// functionResponse separates the result object from its media parts.
			if len(n.blocks) != 0 {
				return unsupported(part.path)
			}
			text.WriteString(part.value)
			continue
		}
		n.blocks = append(n.blocks, r.resultText(part.value))
	}
	n.value = text.String()
	return nil
}

func (r *request) resultText(text string) object {
	kind := "text"
	if r.Target == responses {
		kind = "input_text"
	}
	return object{"type": kind, "text": text}
}

func httpImage(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Hostname() != "" && (u.Scheme == "https" || u.Scheme == "http")
}

func imageMIME(mime string) bool {
	return strings.HasPrefix(mime, "image/") && len(mime) > len("image/") && !strings.ContainsAny(mime, ";, \t\n\r")
}

func imageData(s string) (string, string, bool) {
	header, data, ok := strings.Cut(s, ";base64,")
	mime, prefix := strings.CutPrefix(header, "data:")
	return mime, data, ok && prefix && imageMIME(mime) && data != ""
}

func (r *request) mediaPart(a object, path, role string) (object, error) {
	if role != "user" && role != "tool" && !(role == "system" && openAI(r.Source) && openAI(r.Target)) {
		return nil, unsupported(path)
	}
	kind := a["type"]
	switch {
	case r.Source == chat && kind == "file", r.Source == responses && kind == "input_file":
		dropNull(a, "file_id", "file_url")
		if err := checkImageFile(a, path); err != nil {
			return nil, err
		}
		if r.Target == chat {
			a["type"] = "file"
			return a, nil
		}
		if a["filename"] != nil && r.Target != gemini {
			r.lose(path+"/filename", "image block has no filename")
		}
		return r.image(str(a["file_data"]), "", str(a["filename"]), path)
	case r.Source == responses && kind == "input_image":
		dropNull(a, "file_id")
		if err := fields(a, path, "type", "image_url", "detail"); err != nil {
			return nil, err
		}
		if a["detail"] != nil && str(a["detail"]) == "" {
			return nil, unsupported(path + "/detail")
		}
		return r.image(str(a["image_url"]), str(a["detail"]), "", path)
	case r.Source == chat && kind == "image_url":
		if err := fields(a, path, "type", "image_url"); err != nil {
			return nil, err
		}
		u := obj(a["image_url"])
		if err := fields(u, path+"/image_url", "url", "detail"); err != nil {
			return nil, err
		}
		if u["detail"] != nil && str(u["detail"]) == "" {
			return nil, unsupported(path + "/image_url/detail")
		}
		return r.image(str(u["url"]), str(u["detail"]), "", path)
	case r.Source == messages && kind == "image":
		if err := fields(a, path, "type", "source"); err != nil {
			return nil, err
		}
		s := obj(a["source"])
		switch s["type"] {
		case "url":
			if err := fields(s, path+"/source", "type", "url"); err != nil {
				return nil, err
			}
			if src := str(s["url"]); httpImage(src) {
				return r.image(src, "", "", path)
			}
		case "base64":
			if err := fields(s, path+"/source", "type", "media_type", "data"); err != nil {
				return nil, err
			}
			if mime, data := str(s["media_type"]), str(s["data"]); imageMIME(mime) && data != "" {
				return r.image("data:"+mime+";base64,"+data, "", "", path)
			}
		}
	}
	return nil, unsupported(path)
}

func checkImageFile(a object, path string) error {
	if err := fields(a, path, "type", "file_data", "filename"); err != nil {
		return err
	}
	if _, _, ok := imageData(str(a["file_data"])); !ok {
		return unsupported(path + "/file_data")
	}
	if a["filename"] != nil && str(a["filename"]) == "" {
		return unsupported(path + "/filename")
	}
	return nil
}

func (r *request) image(src, detail, filename, path string) (object, error) {
	mime, data, inline := imageData(src)
	if !inline && !httpImage(src) {
		return nil, unsupported(path + "/image_url")
	}
	if !openAI(r.Target) && detail != "" && detail != "auto" {
		if r.Source == chat {
			path += "/image_url"
		}
		return nil, unsupported(path + "/detail")
	}
	switch r.Target {
	case chat:
		if filename != "" {
			return object{"type": "file", "file_data": src, "filename": filename}, nil
		}
		return object{"type": "image_url", "image_url": object{"url": src, "detail": cmp.Or(detail, "auto")}}, nil
	case responses:
		return object{"type": "input_image", "image_url": src, "detail": cmp.Or(detail, "auto")}, nil
	case messages:
		source := object{"type": "url", "url": src}
		if inline {
			source = object{"type": "base64", "media_type": mime, "data": data}
		}
		return object{"type": "image", "source": source}, nil
	case gemini:
		if !inline {
			return object{"fileData": object{"fileUri": src}}, nil
		}
		blob := object{"mimeType": mime, "data": data}
		if filename != "" {
			blob["displayName"] = filename
		}
		return object{"inlineData": blob}, nil
	}
	return nil, unsupported(path)
}

func (r *request) geminiImage(a object, path string) (object, error) {
	key := geminiKey(a, "inlineData", "inline_data")
	if a[key] == nil {
		key = geminiKey(a, "fileData", "file_data")
	}
	if err := fields(a, path, key); err != nil {
		return nil, err
	}
	v := obj(a[key])
	mime := geminiKey(v, "mimeType", "mime_type")
	if !imageMIME(str(v[mime])) {
		return nil, unsupported(path + "/" + key + "/" + mime)
	}
	if key == "fileData" || key == "file_data" {
		uri := geminiKey(v, "fileUri", "file_uri")
		if err := fields(v, path+"/"+key, mime, uri); err != nil {
			return nil, err
		}
		if src := str(v[uri]); httpImage(src) {
			return r.image(src, "", "", path)
		}
		return nil, unsupported(path + "/" + key + "/" + uri)
	}
	name := geminiKey(v, "displayName", "display_name")
	if err := fields(v, path+"/"+key, mime, "data", name); err != nil {
		return nil, err
	}
	if str(v["data"]) == "" {
		return nil, unsupported(path + "/" + key + "/data")
	}
	src := "data:" + str(v[mime]) + ";base64," + str(v["data"])
	if v[name] != nil {
		if str(v[name]) == "" {
			return nil, unsupported(path + "/" + key + "/" + name)
		}
		if r.Target != chat {
			r.lose(path+"/"+key+"/"+name, "image block has no filename")
		}
	}
	return r.image(src, "", str(v[name]), path)
}
