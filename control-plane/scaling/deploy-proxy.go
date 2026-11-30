package scaling

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"control-plane/util"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"
)

var (
	username        string
	localPathProxy  string
	remotePathProxy string
	binaryProxy     string
	localPathPlane  string
	remotePathPlane string
	binaryPlane     string
	privateKey      string
)

const (
	// controlPlanePort is the controller gin port (config.yaml "port");
	// rendered into the staged data-plane config as control_host.
	controlPlanePort = "8081"

	sshDialAttempts = 5
	sshRetryBase    = 2 * time.Second
	commandTimeout  = 10 * time.Second
	optimizeTimeout = 30 * time.Second
	processAttempts = 5
	processInterval = 1 * time.Second
	healthAttempts  = 10
	healthInterval  = 2 * time.Second
)

// errSSHTimeout marks a command that outlived its deadline; the session is
// closed so the remote side is not left attached to a dead channel.
var errSSHTimeout = errors.New("ssh command timed out")

func InitScalingConfig() {
	uu := util.Config_
	username = uu.Scaling.Username
	localPathProxy = uu.Scaling.LocalPathProxy
	remotePathProxy = uu.Scaling.RemotePathProxy
	binaryProxy = uu.Scaling.BinaryProxy
	localPathPlane = uu.Scaling.LocalPathPlane
	remotePathPlane = uu.Scaling.RemotePathPlane
	binaryPlane = uu.Scaling.BinaryPlane
	privateKey = uu.Scaling.PrivateKey
}

type SSHConfig struct {
	Username   string
	Host       string
	Port       string
	PrivateKey string // Leave empty to use password
	Password   string // New: password field
}

func sshToDeployBinary(config *SSHConfig, localPath_, remotePath_, binaryString_, pre string, logger *slog.Logger) error {

	logger.Info("SshToDeployBinary", slog.String("pre", pre))

	// Fresh cloud VMs often have sshd down for a while after the public IP
	// appears; retry with backoff instead of failing the first scale-up.
	client, err := dialSSHWithRetry(config, sshDialAttempts, sshRetryBase, pre, logger)
	if err != nil {
		return err
	}
	defer client.Close()

	// Upload files
	if err := UploadDirSFTP(client, localPath_, remotePath_); err != nil {
		return fmt.Errorf("failed to upload binary: %v", err)
	}
	logger.Info("UploadDirSFTP success", slog.String("pre", pre))

	if err := startBinaryInBackground(client, remotePath_, binaryString_, pre, logger); err != nil {
		return err
	}

	// Verify the deploy actually took: a returned SSH session is NOT evidence
	// of a running service (missing binary / wrong arch / bad config all used
	// to report success here).
	if err := verifyProcessRunning(client, binaryString_, pre, logger); err != nil {
		logger.Error("Binary not running after deploy", slog.String("pre", pre),
			slog.String("binary", binaryString_), slog.Any("err", err),
			slog.String("nohup_tail", tailRemoteLog(client, remotePath_, logger)))
		return err
	}
	if binaryString_ == "data-proxy" {
		healthURL := "http://" + net.JoinHostPort(config.Host, "8095") + "/health"
		if err := waitHealthReady(healthURL, healthAttempts, healthInterval, pre, logger); err != nil {
			logger.Error("data-proxy health check failed after deploy", slog.String("pre", pre),
				slog.Any("err", err),
				slog.String("nohup_tail", tailRemoteLog(client, remotePath_, logger)))
			return err
		}
	}
	return nil
}

func buildAuthMethods(config *SSHConfig, pre string, logger *slog.Logger) ([]ssh.AuthMethod, error) {
	if config.PrivateKey != "" {
		key, err := os.ReadFile(config.PrivateKey)
		if err != nil {
			return nil, fmt.Errorf("read private key failed: %v", err)
		}
		signer, err := ssh.ParsePrivateKey(key)
		if err != nil {
			return nil, fmt.Errorf("parse private key failed: %v", err)
		}
		logger.Info("Using private key auth", slog.String("pre", pre))
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
	}
	if config.Password != "" {
		logger.Info("Using password auth", slog.String("pre", pre))
		return []ssh.AuthMethod{ssh.Password(config.Password)}, nil
	}
	return nil, fmt.Errorf("no private key or password provided")
}

// dialSSHWithRetry retries dial+handshake with exponential backoff. Each
// attempt gets its own TCP connection; a failed handshake closes it.
func dialSSHWithRetry(config *SSHConfig, attempts int, baseBackoff time.Duration, pre string, logger *slog.Logger) (*ssh.Client, error) {

	authMethods, err := buildAuthMethods(config, pre, logger)
	if err != nil {
		return nil, err
	}
	clientConfig := &ssh.ClientConfig{
		User:            config.Username,
		Auth:            authMethods,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         30 * time.Second,
	}
	addr := net.JoinHostPort(config.Host, config.Port)

	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			backoff := baseBackoff * (1 << (attempt - 1))
			logger.Info("SSH not ready, retrying", slog.String("pre", pre),
				slog.Int("attempt", attempt+1), slog.Duration("backoff", backoff))
			time.Sleep(backoff)
		}
		dialer := &net.Dialer{Timeout: 10 * time.Second}
		tcpConn, err := dialer.Dial("tcp", addr)
		if err != nil {
			lastErr = fmt.Errorf("failed to dial TCP: %v", err)
			continue
		}
		conn, chans, reqs, err := ssh.NewClientConn(tcpConn, addr, clientConfig)
		if err != nil {
			tcpConn.Close()
			lastErr = fmt.Errorf("failed to create SSH client: %v", err)
			continue
		}
		return ssh.NewClient(conn, chans, reqs), nil
	}
	return nil, fmt.Errorf("SSH connect to %s failed after %d attempts: %w", addr, attempts, lastErr)
}

// runSSHCommand runs one command on a FRESH session (ssh.Session is one-shot;
// the old code ran the optimize script and the start command on the same
// session, so the start always failed with "session already started").
func runSSHCommand(client *ssh.Client, cmd string, timeout time.Duration) error {
	session, err := client.NewSession()
	if err != nil {
		return fmt.Errorf("failed to create session: %v", err)
	}
	defer session.Close()

	errCh := make(chan error, 1)
	go func() { errCh <- session.Run(cmd) }()
	select {
	case err := <-errCh:
		return err
	case <-time.After(timeout):
		session.Close() // unblock Run
		return errSSHTimeout
	}
}

func buildOptimizeCmd(remotePath string) string {
	// Accept the repo name (trans-optimization.sh) and the legacy underscore
	// name; the old code only looked for the underscore variant, so the BBR
	// script shipped in the repo was silently never executed.
	repo := filepath.Join(remotePath, "trans-optimization.sh")
	legacy := filepath.Join(remotePath, "trans_optimization.sh")
	return fmt.Sprintf(`for f in %q %q; do if [ -x "$f" ]; then "$f"; break; fi; done`, repo, legacy)
}

func buildCheckCmd(remotePath, binary string) string {
	return fmt.Sprintf(`cd %q && test -x %q`, remotePath, binary)
}

func buildStartCmd(remotePath, binary string) string {
	return fmt.Sprintf(
		`cd %q && nohup ./%q > nohup.out 2>&1 < /dev/null & >/dev/null 2>&1`,
		remotePath, binary)
}

// startBinaryInBackground starts binary on remote server without blocking
func startBinaryInBackground(client *ssh.Client, remotePath_ string, binaryString_ string, pre string, logger *slog.Logger) error {

	if remotePath_ == "" || binaryString_ == "" {
		return fmt.Errorf("remotePath or binaryString is empty")
	}

	if binaryString_ == "data-proxy" {
		logger.Info("Running BBR optimization script before starting data-proxy", slog.String("pre", pre))
		// Bounded: a hung sudo prompt here used to block forever while
		// holding the FSM tryMu. Failure stays non-fatal (tuning is a bonus).
		if err := runSSHCommand(client, buildOptimizeCmd(remotePath_), optimizeTimeout); err != nil {
			logger.Warn("Optimization script failed or timed out (continuing)",
				slog.String("pre", pre), slog.Any("err", err))
		}
	}

	// Explicit executable check: the old `test -x && nohup &` chain silently
	// no-oped when the binary was missing and still reported success.
	if err := runSSHCommand(client, buildCheckCmd(remotePath_, binaryString_), commandTimeout); err != nil {
		return fmt.Errorf("binary %q missing or not executable in %s: %w", binaryString_, remotePath_, err)
	}

	cmd := buildStartCmd(remotePath_, binaryString_)
	logger.Info("Starting remote binary",
		slog.String("pre", pre),
		slog.String("workdir", remotePath_),
		slog.String("binary", binaryString_),
		slog.String("cmd", cmd),
	)

	if err := runSSHCommand(client, cmd, commandTimeout); err != nil {
		if errors.Is(err, errSSHTimeout) {
			// nohup may keep the channel open; the post-deploy verification
			// below decides whether the service actually came up.
			logger.Warn("Start command did not return, assuming started (will verify)",
				slog.String("pre", pre), slog.String("binary", binaryString_))
		} else {
			return fmt.Errorf("failed to start binary in background: %w", err)
		}
	}
	logger.Info("Binary start command accepted", slog.String("pre", pre),
		slog.String("binary", binaryString_))
	return nil
}

// verifyProcessRunning polls pgrep so an immediate crash (wrong architecture,
// missing config, port conflict) fails the deploy instead of silently passing.
func verifyProcessRunning(client *ssh.Client, binary string, pre string, logger *slog.Logger) error {
	cmd := fmt.Sprintf("pgrep -x %q", binary)
	var lastErr error
	for i := 0; i < processAttempts; i++ {
		if i > 0 {
			time.Sleep(processInterval)
		}
		if err := runSSHCommand(client, cmd, commandTimeout); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	return fmt.Errorf("process %q not running after deploy: %w", binary, lastErr)
}

// waitHealthReady polls the service health endpoint until it returns 200.
func waitHealthReady(url string, attempts int, interval time.Duration, pre string, logger *slog.Logger) error {
	client := &http.Client{Timeout: 2 * time.Second}
	var lastErr error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			time.Sleep(interval)
		}
		resp, err := client.Get(url)
		if err != nil {
			lastErr = err
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			logger.Info("Service health check passed", slog.String("pre", pre), slog.String("url", url))
			return nil
		}
		lastErr = fmt.Errorf("health endpoint returned %d", resp.StatusCode)
	}
	return fmt.Errorf("health check %s failed after %d attempts: %w", url, attempts, lastErr)
}

// tailRemoteLog fetches the last lines of nohup.out for deploy diagnostics.
func tailRemoteLog(client *ssh.Client, remotePath string, logger *slog.Logger) string {
	session, err := client.NewSession()
	if err != nil {
		return "(no ssh session for log tail)"
	}
	defer session.Close()

	type result struct {
		out []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		out, err := session.CombinedOutput(fmt.Sprintf("tail -n 20 %q", filepath.Join(remotePath, "nohup.out")))
		ch <- result{out, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return "(nohup.out unavailable: " + r.err.Error() + ")"
		}
		return string(r.out)
	case <-time.After(commandTimeout):
		session.Close()
		return "(nohup.out tail timed out)"
	}
}

// renderPlaneConfig points the staged data-plane config at THIS node's
// control-plane. The repo default (127.0.0.1) would make every scaled VM
// report to itself and never join the topology.
func renderPlaneConfig(localDir, pre string, logger *slog.Logger) error {
	if util.Config_ == nil {
		return fmt.Errorf("control-plane config not loaded")
	}
	path := filepath.Join(localDir, "config.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read staged data-plane config: %w", err)
	}
	var cfg map[string]interface{}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("parse staged data-plane config: %w", err)
	}
	if cfg == nil {
		cfg = map[string]interface{}{}
	}
	host := "http://" + util.Config_.Node.IP.Public + ":" + controlPlanePort
	cfg["control_host"] = host
	out, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal staged data-plane config: %w", err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return fmt.Errorf("write staged data-plane config: %w", err)
	}
	logger.Info("Rendered data-plane control_host", slog.String("pre", pre),
		slog.String("control_host", host))
	return nil
}

// UploadDirSFTP uploads binary files to remote server
func UploadDirSFTP(sshClient *ssh.Client, localDir, remoteDir string) error {

	sftpClient, err := sftp.NewClient(sshClient)
	if err != nil {
		return fmt.Errorf("create sftp client failed: %w", err)
	}
	defer sftpClient.Close()

	if err := sftpClient.MkdirAll(remoteDir); err != nil {
		return fmt.Errorf("create remote dir failed: %w", err)
	}

	return filepath.Walk(localDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		relPath, err := filepath.Rel(localDir, path)
		if err != nil {
			return err
		}
		if relPath == "." {
			return nil
		}

		remotePath := filepath.Join(remoteDir, relPath)
		if info.IsDir() {
			// Create remote directory
			return sftpClient.MkdirAll(remotePath)
		}

		srcFile, err := os.Open(path)
		if err != nil {
			return err
		}
		defer srcFile.Close()

		dstFile, err := sftpClient.Create(remotePath)
		if err != nil {
			return err
		}
		defer dstFile.Close()

		if _, err := io.Copy(dstFile, srcFile); err != nil {
			return err
		}
		if err := sftpClient.Chmod(remotePath, info.Mode()); err != nil {
			return err
		}

		return nil
	})
}

func deployBinaryToServer(username, host, password, port, localPath, remotePath, binaryString, pre string, logger *slog.Logger) error {
	config := SSHConfig{
		Username:   username,
		Host:       host,
		Port:       port,
		PrivateKey: privateKey,
	}
	if privateKey == "" {
		config.Password = password
	}
	return sshToDeployBinary(&config, localPath, remotePath, binaryString, pre, logger)
}
