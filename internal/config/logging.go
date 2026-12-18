package config

import (
	"errors"
	"log/slog"
	"strings"
)

type LogLevels struct {
	Gateway, Proxy, Metrics, HTTP slog.Level
}

func (l *LogLevels) UnmarshalText(text []byte) error {
	levels := make(map[string]slog.Level)
	for item := range strings.SplitSeq(string(text), ",") {
		target, name, scoped := strings.Cut(strings.TrimSpace(item), "=")
		if !scoped {
			target, name = "", target
		} else {
			target = strings.TrimSpace(target)
			switch target {
			case "ai_gateway", "ai_gateway::application::proxy", "ai_gateway::request_log_metrics", "tower_http":
			default:
				return errors.New("unknown logging target")
			}
		}
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "trace":
			levels[target] = slog.LevelDebug - 4
		case "debug":
			levels[target] = slog.LevelDebug
		case "info":
			levels[target] = slog.LevelInfo
		case "warn":
			levels[target] = slog.LevelWarn
		case "error":
			levels[target] = slog.LevelError
		case "off":
			levels[target] = slog.LevelError + 4
		default:
			return errors.New("unknown logging level")
		}
	}
	resolve := func(target string, fallback slog.Level) slog.Level {
		if level, ok := levels[target]; ok {
			return level
		}
		return fallback
	}
	base := resolve("", slog.LevelError)
	l.Gateway = resolve("ai_gateway", base)
	l.Proxy = resolve("ai_gateway::application::proxy", l.Gateway)
	l.Metrics = resolve("ai_gateway::request_log_metrics", l.Gateway)
	l.HTTP = resolve("tower_http", base)
	return nil
}
