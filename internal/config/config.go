package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

type Config struct {
	Server     ServerConfig     `toml:"server"`
	Idle       IdleConfig       `toml:"idle"`
	Limits     LimitsConfig     `toml:"limits"`
	Log        LogConfig        `toml:"logging"`
	Scanner    ScannerConfig    `toml:"scanner"`
	Replicator ReplicatorConfig `toml:"replicator"`
	Etcqlite   EtcqliteConfig   `toml:"etcqlite"`
	Updates    UpdatesConfig    `toml:"updates"`
}

type ServerConfig struct {
	GRPCPort      int    `toml:"grpc_port"`
	HTTPPort      int    `toml:"http_port"`
	DataDir       string `toml:"data_dir"`
	BindAddress   string `toml:"bind_address"`
	AuthTokenFile string `toml:"auth_token_file"`
	AuthToken     string `toml:"-" json:"-"`
}

type IdleConfig struct {
	ConnectionTimeout string `toml:"connection_timeout"`
	CheckInterval     string `toml:"check_interval"`
}

type LimitsConfig struct {
	MaxDatabases  int   `toml:"max_databases"`
	MaxQuerySize  int64 `toml:"max_query_size"`
	MaxResultRows int   `toml:"max_result_rows"`
}

type LogConfig struct {
	Level string `toml:"level"`
	File  string `toml:"file"`
}

type ScannerConfig struct {
	ScanRoot               string   `toml:"scan_root"`
	FileExtensions         []string `toml:"file_extensions"`
	ExcludePatterns        []string `toml:"exclude_patterns"`
	PriorityPathsDocker    []string `toml:"priority_paths_docker"`
	PriorityPathsWorkspace []string `toml:"priority_paths_workspace"`
	PriorityPathsCopilot   []string `toml:"priority_paths_copilot"`
	PriorityPathsAppData   []string `toml:"priority_paths_app_data"`
	AppDataDotdirPattern   string   `toml:"app_data_dotdir_pattern"`
	ScanInterval           string   `toml:"scan_interval"`
}

type ReplicatorConfig struct {
	Enabled           bool   `toml:"enabled"`
	SyncInterval      string `toml:"sync_interval"`
	SnapshotRetention int    `toml:"snapshot_retention"`
	ReplicaDir        string `toml:"replica_dir"`
	SnapshotDir       string `toml:"snapshot_dir"`
}

type EtcqliteConfig struct {
	Enabled       bool   `toml:"enabled"`
	Endpoint      string `toml:"endpoint"`
	AuthTokenFile string `toml:"auth_token_file"`
	AuthToken     string `toml:"-" json:"-"`
	TLSCAFile     string `toml:"tls_ca_file"`
	TLSCertFile   string `toml:"tls_cert_file"`
	TLSKeyFile    string `toml:"tls_key_file"`
}

type UpdatesConfig struct {
	Enabled       bool   `toml:"enabled"`
	CheckInterval string `toml:"check_interval"`
}

const DefaultScanInterval = "30m"
const DefaultUpdateCheckInterval = "6h"
const DefaultReplicationInterval = "5s"

func defaultScannerConfig(homeDir string) ScannerConfig {
	return ScannerConfig{
		ScanRoot:               homeDir,
		FileExtensions:         []string{".sqlite", ".db", ".sqlite3", ".sqlitedb"},
		ExcludePatterns:        []string{"node_modules", ".git/objects", "*.tmp"},
		PriorityPathsDocker:    []string{filepath.Join(homeDir, ".orbstack"), filepath.Join(homeDir, ".docker"), "/var/lib/docker/volumes"},
		PriorityPathsWorkspace: []string{filepath.Join(homeDir, "workspace"), filepath.Join(homeDir, "projects")},
		PriorityPathsCopilot:   []string{filepath.Join(homeDir, ".copilot")},
		PriorityPathsAppData: []string{
			filepath.Join(homeDir, "Library", "Application Support"),
			filepath.Join(homeDir, ".config"),
			filepath.Join(homeDir, ".local"),
		},
		AppDataDotdirPattern: filepath.Join(homeDir, ".{repo-name}", "data"),
		ScanInterval:         DefaultScanInterval,
	}
}

func DefaultConfig() *Config {
	homeDir, _ := os.UserHomeDir()
	baseDir := filepath.Join(homeDir, ".sql-not-so-lite")

	return &Config{
		Server: ServerConfig{
			GRPCPort:    50051,
			HTTPPort:    9147,
			DataDir:     filepath.Join(baseDir, "databases"),
			BindAddress: "127.0.0.1",
		},
		Idle: IdleConfig{
			ConnectionTimeout: "5m",
			CheckInterval:     "30s",
		},
		Limits: LimitsConfig{
			MaxDatabases:  100,
			MaxQuerySize:  10 * 1024 * 1024, // 10MB
			MaxResultRows: 100000,
		},
		Log: LogConfig{
			Level: "info",
			File:  filepath.Join(baseDir, "sqnsl.log"),
		},
		Scanner: defaultScannerConfig(homeDir),
		Replicator: ReplicatorConfig{
			Enabled:           true,
			SyncInterval:      DefaultReplicationInterval,
			SnapshotRetention: 10,
			ReplicaDir:        filepath.Join(baseDir, "replicas"),
			SnapshotDir:       filepath.Join(baseDir, "snapshots"),
		},
		Etcqlite: EtcqliteConfig{Endpoint: "http://127.0.0.1:2379"},
		Updates:  UpdatesConfig{Enabled: true, CheckInterval: DefaultUpdateCheckInterval},
	}
}

func ConfigPath() string {
	homeDir, _ := os.UserHomeDir()
	return filepath.Join(homeDir, ".sql-not-so-lite", "config.toml")
}

func Load() (*Config, error) {
	cfg := DefaultConfig()
	path := ConfigPath()

	if _, err := os.Stat(path); err == nil {
		if _, err := toml.DecodeFile(path, cfg); err != nil {
			return nil, fmt.Errorf("failed to load config from %s: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("failed to inspect config %s: %w", path, err)
	}

	if cfg.Server.DataDir == "" {
		cfg.Server.DataDir = DefaultConfig().Server.DataDir
	}

	applyEnvironmentOverrides(cfg)
	if value, ok := os.LookupEnv("SQNSL_AUTO_UPDATE"); ok {
		enabled, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return nil, fmt.Errorf("SQNSL_AUTO_UPDATE must be true or false")
		}
		cfg.Updates.Enabled = enabled
	}
	if token, ok := os.LookupEnv("SQNSL_AUTH_TOKEN"); ok {
		cfg.Server.AuthToken = strings.TrimSpace(token)
		if cfg.Server.AuthToken == "" {
			return nil, fmt.Errorf("SQNSL_AUTH_TOKEN must not be empty")
		}
	} else if cfg.Server.AuthTokenFile != "" {
		data, err := os.ReadFile(cfg.Server.AuthTokenFile)
		if err != nil {
			return nil, fmt.Errorf("read admin token file: %w", err)
		}
		cfg.Server.AuthToken = strings.TrimSpace(string(data))
		if cfg.Server.AuthToken == "" {
			return nil, fmt.Errorf("admin token file is empty")
		}
	}
	if err := cfg.ValidateNetwork(); err != nil {
		return nil, err
	}
	if cfg.Etcqlite.Enabled {
		if token, ok := os.LookupEnv("SQNSL_ETCQLITE_TOKEN"); ok {
			cfg.Etcqlite.AuthToken = strings.TrimSpace(token)
			if cfg.Etcqlite.AuthToken == "" {
				return nil, fmt.Errorf("SQNSL_ETCQLITE_TOKEN must not be empty when Etcqlite inspection is enabled")
			}
		}
	}
	if err := cfg.ValidateEtcqlite(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) ValidateEtcqlite() error {
	if !c.Etcqlite.Enabled {
		return nil
	}
	if len(c.Server.AuthToken) < 32 {
		return fmt.Errorf("Etcqlite inspection requires a workspace admin token of at least 32 characters, including on loopback")
	}
	return c.Etcqlite.ValidateTransport()
}

func (c EtcqliteConfig) ValidateTransport() error {
	endpoint, err := url.Parse(c.Endpoint)
	if err != nil || endpoint.Host == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" ||
		(endpoint.Path != "" && endpoint.Path != "/") {
		return fmt.Errorf("etcqlite.endpoint must be an HTTP(S) origin without credentials, a path, query or fragment")
	}
	ip := net.ParseIP(endpoint.Hostname())
	loopback := endpoint.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
	hasCertificate := c.TLSCertFile != "" && c.TLSKeyFile != ""
	if (c.TLSCertFile == "") != (c.TLSKeyFile == "") {
		return fmt.Errorf("Etcqlite mTLS requires both tls_cert_file and tls_key_file")
	}
	if !loopback && (endpoint.Scheme != "https" || !hasCertificate) {
		return fmt.Errorf("non-loopback Etcqlite inspection requires HTTPS with mTLS")
	}
	if endpoint.Scheme != "https" && (hasCertificate || c.TLSCAFile != "") {
		return fmt.Errorf("Etcqlite TLS credentials require an HTTPS endpoint")
	}
	if c.AuthToken == "" && c.AuthTokenFile == "" && !hasCertificate {
		return fmt.Errorf("Etcqlite inspection requires an etcd token or TLS client certificate")
	}
	if strings.ContainsAny(c.AuthToken, "\r\n") {
		return fmt.Errorf("Etcqlite token must not contain line breaks")
	}
	for _, path := range []string{c.AuthTokenFile, c.TLSCAFile, c.TLSCertFile, c.TLSKeyFile} {
		if path != "" && !filepath.IsAbs(path) {
			return fmt.Errorf("Etcqlite credential paths must be absolute")
		}
	}
	return nil
}

func (c *Config) ValidateNetwork() error {
	if c.Server.AuthToken != "" && len(c.Server.AuthToken) < 32 {
		return fmt.Errorf("admin token must contain at least 32 characters")
	}
	host := c.Server.BindAddress
	if host == "" {
		return fmt.Errorf("server.bind_address must be an IP address or localhost")
	}
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("server.bind_address must be an IP address or localhost")
	}
	if !ip.IsLoopback() && c.Server.AuthToken == "" {
		return fmt.Errorf("non-loopback listeners require SQNSL_AUTH_TOKEN or server.auth_token_file")
	}
	return nil
}

func applyEnvironmentOverrides(cfg *Config) {
	if address := strings.TrimSpace(os.Getenv("SQNSL_BIND_ADDRESS")); address != "" {
		cfg.Server.BindAddress = address
	}
	if dataDir := strings.TrimSpace(os.Getenv("SQNSL_DATA_DIR")); dataDir != "" {
		cfg.Server.DataDir = filepath.Clean(dataDir)
	}

	if scanRoot := strings.TrimSpace(os.Getenv("SQNSL_SCAN_ROOT")); scanRoot != "" {
		defaults := defaultScannerConfig(filepath.Clean(scanRoot))
		cfg.Scanner.ScanRoot = defaults.ScanRoot
		cfg.Scanner.PriorityPathsDocker = defaults.PriorityPathsDocker
		cfg.Scanner.PriorityPathsWorkspace = defaults.PriorityPathsWorkspace
		cfg.Scanner.PriorityPathsCopilot = defaults.PriorityPathsCopilot
		cfg.Scanner.PriorityPathsAppData = defaults.PriorityPathsAppData
		cfg.Scanner.AppDataDotdirPattern = defaults.AppDataDotdirPattern
	}
}

func (c *Config) EnsureDirs() error {
	if err := os.MkdirAll(c.Server.DataDir, 0755); err != nil {
		return fmt.Errorf("failed to create data dir %s: %w", c.Server.DataDir, err)
	}

	logDir := filepath.Dir(c.Log.File)
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("failed to create log dir %s: %w", logDir, err)
	}

	if err := os.MkdirAll(c.Replicator.ReplicaDir, 0755); err != nil {
		return fmt.Errorf("failed to create replica dir %s: %w", c.Replicator.ReplicaDir, err)
	}
	if err := os.MkdirAll(c.Replicator.SnapshotDir, 0755); err != nil {
		return fmt.Errorf("failed to create snapshot dir %s: %w", c.Replicator.SnapshotDir, err)
	}

	return nil
}

func (c *Config) Save() error {
	path := ConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}

	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	encoder := toml.NewEncoder(f)
	return encoder.Encode(c)
}
