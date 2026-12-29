package relay

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type modelItem struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	OwnedBy string `json:"owned_by"`
}

type modelList struct {
	Object string        `json:"object"`
	Data   []modelItem   `json:"data"`
	Models *[]codexModel `json:"models,omitempty"`
}

func (s *Service) models(w http.ResponseWriter, r *http.Request) {
	snap, k, e := s.authenticate(r)
	if e != nil {
		reject(w, e)
		return
	}
	client := clientinfo.Identify(r.Header)
	s.traceClient("models", client)
	list := modelList{Object: "list", Data: []modelItem{}}
	codex := isCodexModelsRequest(r)
	models := []codexModel{}
	for i := range snap.Models {
		m := &snap.Models[i]
		visible, ws := m.Access(k, client)
		if !visible {
			continue
		}
		if codex {
			info, err := modelInfo(m, len(list.Data), ws)
			if err != nil {
				reject(w, problem("gateway_error"))
				return
			}
			models = append(models, info)
		}
		list.Data = append(list.Data, modelItem{m.Slug, "model", "ai-gateway"})
	}
	if codex {
		slices.SortFunc(models, func(a, b codexModel) int {
			if a.Priority != b.Priority {
				return cmp.Compare(a.Priority, b.Priority)
			}
			return strings.Compare(a.Slug, b.Slug)
		})
		list.Models = &models
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(list); err != nil {
		reject(w, problem("gateway_error"))
		return
	}
	body := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if codex {
		sum := sha256.Sum256(body)
		etag := fmt.Sprintf(`"%x"`, sum[:16])
		w.Header().Set("ETag", etag)
		for _, line := range r.Header.Values("If-None-Match") {
			for candidate := range strings.SplitSeq(line, ",") {
				tag := strings.TrimSpace(candidate)
				if tag == "*" || tag == etag || tag == "W/"+etag || tag == "w/"+etag {
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}

func isCodexModelsRequest(r *http.Request) bool {
	for pair := range strings.SplitSeq(r.URL.RawQuery, "&") {
		key, _, _ := strings.Cut(pair, "=")
		if key == "client_version" {
			return true
		}
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Originator"))), "codex") || strings.Contains(strings.ToLower(r.UserAgent()), "codex") {
		return true
	}
	for key := range r.Header {
		if strings.HasPrefix(strings.ToLower(key), "x-codex-") {
			return true
		}
	}
	return false
}

type reasoningLevel struct {
	Effort      string `json:"effort"`
	Description string `json:"description"`
}

type truncation struct {
	Mode  string `json:"mode"`
	Limit int64  `json:"limit"`
}

type codexModel struct {
	Slug             string              `json:"slug"`
	DisplayName      string              `json:"display_name"`
	Description      string              `json:"description"`
	Visibility       string              `json:"visibility"`
	Supported        bool                `json:"supported_in_api"`
	Priority         int                 `json:"priority"`
	Tiers            []routing.ModelTier `json:"service_tiers"`
	DefaultTier      string              `json:"default_service_tier,omitempty"`
	PreferWS         bool                `json:"prefer_websockets"`
	Reasoning        string              `json:"default_reasoning_level,omitempty"`
	Levels           []reasoningLevel    `json:"supported_reasoning_levels"`
	SummaryParameter bool                `json:"supports_reasoning_summary_parameter"`
	Summary          string              `json:"default_reasoning_summary"`
	EffortUpdates    bool                `json:"supports_reasoning_effort_updates"`
	Window           int64               `json:"context_window"`
	Percent          int                 `json:"effective_context_window_percent"`
	Truncation       truncation          `json:"truncation_policy"`
	Shell            string              `json:"shell_type"`
	Patch            string              `json:"apply_patch_tool_type,omitempty"`
	Search           string              `json:"web_search_tool_type"`
	SearchTool       bool                `json:"supports_search_tool"`
	Parallel         bool                `json:"supports_parallel_tool_calls"`
	Modalities       []string            `json:"input_modalities"`
	OriginalImage    bool                `json:"supports_image_detail_original"`
	Verbosity        bool                `json:"support_verbosity"`
	DefaultVerbosity string              `json:"default_verbosity,omitempty"`
	Lite             bool                `json:"use_responses_lite"`
}

func modelInfo(m *routing.ListedModel, index int, ws bool) (codexModel, error) {
	info := codexModel{Description: m.DisplayName, Priority: index, DefaultTier: "default", PreferWS: ws, Summary: "none", Window: 128000, Percent: 95, Truncation: truncation{"tokens", 10000}, Shell: "shell_command", Search: "text", SearchTool: true, Parallel: true}
	base := strings.ToLower(m.Slug[strings.LastIndexByte(m.Slug, '/')+1:])
	gpt6 := strings.HasPrefix(base, "gpt-6")
	gpt := gpt6 || strings.HasPrefix(base, "gpt-5") || strings.Contains(base, "codex")
	reasoning := gpt || strings.HasPrefix(base, "o1") || strings.HasPrefix(base, "o3") || strings.HasPrefix(base, "o4")
	if reasoning {
		info.Reasoning = "medium"
		info.SummaryParameter = true
		info.Summary = "auto"
		info.EffortUpdates = true
		info.Window = 200000
		info.Patch = "function"
	}
	if gpt {
		info.Window = 272000
		if gpt6 {
			info.Window = 400000
		}
		info.Patch = "freeform"
		info.Search = "text_and_image"
		info.OriginalImage = true
		info.Verbosity = true
		info.DefaultVerbosity = "medium"
	}
	if len(m.Capabilities) > 0 {
		if err := json.Unmarshal(m.Capabilities, &info); err != nil {
			return info, err
		}
		info.PreferWS = ws && info.PreferWS
	}
	if info.Modalities == nil {
		info.Modalities = []string{"text", "image"}
	}
	if info.Levels == nil {
		info.Levels = []reasoningLevel{}
		if reasoning {
			info.Levels = []reasoningLevel{
				{"low", "Fast responses with lighter reasoning"},
				{"medium", "Balances speed and reasoning depth for everyday tasks"},
				{"high", "Greater reasoning depth for complex problems"},
				{"xhigh", "Extra high reasoning depth for long-horizon problems"},
			}
		}
	}
	info.Slug = m.Slug
	info.DisplayName = m.DisplayName
	info.Visibility = "list"
	info.Supported = true
	info.Tiers = m.ServiceTiers
	if m.DefaultDisabled && (info.DefaultTier == "auto" || info.DefaultTier == "default") {
		info.DefaultTier = ""
	}
	return info, nil
}
