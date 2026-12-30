package protocol

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net/url"
	"slices"
	"strings"
)

const geminiModelsPath = "/v1beta/models"

func (f Format) ModelsPath(cursor string) string {
	path, key := "/v1/models", "after_id"
	if f == Gemini {
		path, key = geminiModelsPath, "pageToken"
	}
	if cursor != "" {
		path += "?" + key + "=" + url.QueryEscape(cursor)
	}
	return path
}

type ModelPage struct {
	IDs  []string
	Next string
}

func (f Format) DecodeModels(body []byte) (ModelPage, bool) {
	if f == Gemini {
		return geminiModels(body)
	}
	type list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	var envelope struct {
		list
		HasMore bool   `json:"has_more"`
		LastID  string `json:"last_id"`
	}
	var page ModelPage
	if f == Anthropic {
		if jsonv2.Unmarshal(body, &envelope) != nil {
			return ModelPage{}, false
		}
		if envelope.HasMore {
			if len(envelope.Data) == 0 || strings.TrimSpace(envelope.LastID) == "" {
				return ModelPage{}, false
			}
			page.Next = envelope.LastID
		}
	} else if json.Unmarshal(body, &envelope.list) != nil {
		return ModelPage{}, false
	}
	for _, m := range envelope.Data {
		page.IDs = append(page.IDs, m.ID)
	}
	return page, envelope.Data != nil
}

func geminiModels(body []byte) (ModelPage, bool) {
	var envelope struct {
		Models []struct {
			Name    string   `json:"name"`
			Methods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
		Next string `json:"nextPageToken"`
	}
	if jsonv2.Unmarshal(body, &envelope) != nil || envelope.Models == nil {
		return ModelPage{}, false
	}
	page := ModelPage{Next: envelope.Next}
	for _, m := range envelope.Models {
		if m.Methods != nil && !slices.Contains(m.Methods, "generateContent") {
			continue
		}
		id, ok := strings.CutPrefix(m.Name, "models/")
		if !ok || !validGeminiID(id) {
			return ModelPage{}, false
		}
		page.IDs = append(page.IDs, id)
	}
	return page, true
}

func validGeminiID(id string) bool {
	return id != "" && len(id) <= 300 && id != "." && id != ".." && !strings.Contains(id, ":") && url.PathEscape(id) == id
}
