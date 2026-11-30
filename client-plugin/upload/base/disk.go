package base

import (
	"encoding/json"
	"log/slog"
	"net"
)

type SourceDisk struct {
	User      string `json:"ssh_user" form:"ssh_user"`             // SSH username
	Host      string `json:"ssh_host" form:"ssh_host"`             // SSH host IP
	Port      string `json:"ssh_port" form:"ssh_port"`             // SSH port
	Password  string `json:"ssh_password" form:"ssh_password"`     // SSH password
	RemoteDir string `json:"ssh_remote_dir" form:"ssh_remote_dir"` // Remote file directory
}

// SSHAddr builds the host:port address for ssh.Dial.
// Port falls back to 22 when not provided; Host alone is not dialable.
func (srcDisk *SourceDisk) SSHAddr() string {
	port := srcDisk.Port
	if port == "" {
		port = "22"
	}
	return net.JoinHostPort(srcDisk.Host, port)
}

func ExtractSourceDiskFromInterface(obj interface{}, logPrefix string, logger *slog.Logger) *SourceDisk {
	if obj == nil {
		logger.Error("SourceDisk interface is nil", slog.String("pre", logPrefix))
		return nil
	}

	// 1. Serialize interface{} to JSON
	data, err := json.Marshal(obj)
	if err != nil {
		logger.Error("marshal SourceDisk interface failed", slog.String("pre", logPrefix), slog.Any("err", err))
		return nil
	}

	// 2. Deserialize to struct
	var srcDisk SourceDisk
	if err = json.Unmarshal(data, &srcDisk); err != nil {
		logger.Error("unmarshal to SourceDisk failed", slog.String("pre", logPrefix), slog.Any("err", err))
		return nil
	}

	return &srcDisk
}
