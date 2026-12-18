package config

import (
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/pelletier/go-toml/v2"
)

type Listener struct {
	Host string `toml:"host"`
	Port uint16 `toml:"port"`
}

func (l Listener) Address() string { return net.JoinHostPort(l.Host, strconv.Itoa(int(l.Port))) }

type Config struct {
	Observability struct {
		Filter LogLevels `toml:"filter"`
	} `toml:"observability"`
	Server struct {
		Listener
		Grace int `toml:"shutdown_grace_period_seconds"`
	} `toml:"server"`
	Console struct {
		Listener
		Enabled bool     `toml:"enabled"`
		UI      bool     `toml:"ui_enabled"`
		Origins []string `toml:"allowed_origins"`
	} `toml:"console"`
	Auth     auth.Config `toml:"auth"`
	Database struct {
		URL      string `toml:"url"`
		Password string `toml:"password_file"`
		Max      int    `toml:"max_connections"`
		Timeout  int    `toml:"connect_timeout_seconds"`
	} `toml:"database"`
	Plugin struct {
		Path   string `toml:"executable"`
		Digest string `toml:"sha256"`
	} `toml:"plugins"`
	Limits struct {
		ImageMemory int64  `toml:"image_edit_memory_bytes"`
		ImageDir    string `toml:"image_edit_spool_directory"`
		Console     int64  `toml:"console_body_bytes"`
		Auth        int64  `toml:"auth_body_bytes"`
	} `toml:"request_limits"`
	Runtime struct {
		Interval int `toml:"reload_interval_seconds"`
	} `toml:"runtime_config"`
	Log struct {
		Dir   string `toml:"spool_directory"`
		Max   uint64 `toml:"spool_max_bytes"`
		Free  uint64 `toml:"spool_min_free_bytes"`
		Drain int    `toml:"shutdown_drain_seconds"`
	} `toml:"request_logging"`
	Diagnostics struct {
		Directory string `toml:"directory"`
		Max       int64  `toml:"max_total_bytes"`
	} `toml:"diagnostics"`
}

func Load(path string) (Config, error) {
	var c Config
	c.Observability.Filter.Proxy = slog.LevelWarn
	c.Server.Listener = Listener{"127.0.0.1", 3000}
	c.Server.Grace = 60
	c.Log.Dir = "./data/go-request-log"
	c.Diagnostics.Max = 1 << 32
	c.Log.Max = 1 << 30
	c.Log.Free = 64 << 20
	c.Log.Drain = 60
	c.Runtime.Interval = 30
	c.Limits.ImageDir = "./data/image-edit-spool"
	c.Limits.ImageMemory = 1 << 20
	c.Limits.Auth = 16384
	c.Limits.Console = 262144
	c.Database.Timeout = 5
	c.Database.Max = 10
	f, e := os.Open(path)
	if e != nil {
		return c, e
	}
	defer f.Close()
	if e = toml.NewDecoder(f).DisallowUnknownFields().Decode(&c); e != nil {
		return Config{}, errors.New("invalid configuration: check TOML field names and types")
	}
	if c.Database.URL == "" || c.Database.Max < 1 || c.Database.Timeout <= 0 || c.Server.Grace <= 0 || c.Server.Host == "" || c.Server.Port == 0 || c.Log.Dir == "" || c.Log.Drain < 1 || c.Runtime.Interval <= 0 || c.Limits.Auth <= 0 || c.Limits.Console <= 0 || c.Limits.ImageMemory < 0 || c.Console.Enabled && (c.Console.Host == "" || c.Console.Port == 0) || c.Plugin.Path == "" && c.Plugin.Digest != "" {
		return Config{}, errors.New("missing or invalid configuration")
	}
	if c.Plugin.Path != "" {
		digest, err := hex.DecodeString(c.Plugin.Digest)
		if err != nil || len(digest) != 32 || strings.ToLower(c.Plugin.Digest) != c.Plugin.Digest || !filepath.IsAbs(c.Plugin.Path) {
			return Config{}, errors.New("connector requires absolute executable and lowercase SHA-256")
		}
	}
	c.Auth.AuthBodyBytes = c.Limits.Auth
	if c.Database.Password != "" {
		u, err := url.Parse(c.Database.URL)
		if err != nil || u.User == nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
			return Config{}, errors.New("invalid database configuration")
		}
		if _, inline := u.User.Password(); inline {
			return Config{}, errors.New("ambiguous database credentials")
		}
		v, err := os.ReadFile(c.Database.Password)
		if err != nil {
			return Config{}, err
		}
		defer clear(v)
		password := strings.TrimRight(string(v), "\r\n")
		if password == "" {
			return Config{}, errors.New("empty database password")
		}
		u.User = url.UserPassword(u.User.Username(), password)
		c.Database.URL = u.String()
	}
	return c, nil
}
