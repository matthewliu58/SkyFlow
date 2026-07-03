package util

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

var Config_ *Config

// Config represents the entire configuration file structure
type Config struct {
	//Name       string   `yaml:"name"`         // Current node name
	EnvoyPathBase string        `yaml:"envoy_path_base"` // Envoy executable path (base path)
	EnvoyPath     string        `yaml:"envoy_path"`      // Envoy executable path
	EnvoyLog      string        `yaml:"envoy_log"`
	EnvoyConfig   string        `yaml:"envoy_config"`
	ServerList    []string      `yaml:"server_list"` // Addresses of all Etcd cluster nodes
	ServerIP      string        `yaml:"server_ip"`   // Current node IP
	DataDir       string        `yaml:"data_dir"`    // Etcd data directory
	Scaling       ScalingConfig `yaml:"scaling"`
	Node          NodeConfig    `yaml:"node"`
	Proxy         ProxyConfig   `yaml:"proxy"`
}

type ScalingConfig struct {
	Username        string `yaml:"username"`
	LocalPathProxy  string `yaml:"local_path_proxy"`
	RemotePathProxy string `yaml:"remote_path_proxy"`
	BinaryProxy     string `yaml:"binary_proxy"`
	LocalPathPlane  string `yaml:"local_path_plane"`
	RemotePathPlane string `yaml:"remote_path_plane"`
	BinaryPlane     string `yaml:"binary_plane"`
	Config          string `yaml:"config"`
	PrivateKey      string `yaml:"private_key"`
	SshKey          string `yaml:"ssh_key"`
}

type ProxyConfig struct {
	IPs []string `yaml:"ips"`
}

// NodeConfig corresponds to node configuration
type NodeConfig struct {
	Provider  string `yaml:"provider"`  // gcp | aws | azure | vultr | digitalocean | onprem
	Continent string `yaml:"continent"` // Used only for bandwidth/cost queries
	Country   string `yaml:"country"`   // Optional, for logging/interpretability
	City      string `yaml:"city"`      // Optional, for logging/interpretability
	IP        NodeIP `yaml:"ip"`        // Internal/external IP
}

// NodeIP internal/external IP
type NodeIP struct {
	Private string `yaml:"private"` // Internal IP
	Public  string `yaml:"public"`  // External IP (optional)
}

// ReadYamlConfig reads config.yaml from the same directory
func ReadYamlConfig(logger *slog.Logger) (*Config, error) {
	// 1. Get current executable directory (ensure same level as config.yaml)
	exePath, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("failed to get executable path: %w", err)
	}
	exeDir := filepath.Dir(exePath)                    // Executable directory
	configPath := filepath.Join(exeDir, "config.yaml") // Join path to config.yaml at the same level

	// 2. Check if config file exists
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		return nil, fmt.Errorf("config file does not exist: %s (ensure config.yaml is in the same directory)", configPath)
	}

	// 3. Read config file content
	content, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	} else {
		logger.Info("config file read successfully", "path", configPath)
	}
	// 4. Parse yaml into struct
	var config Config
	if err := yaml.Unmarshal(content, &config); err != nil {
		return nil, fmt.Errorf("failed to parse yaml: %w", err)
	}

	return &config, nil
}
