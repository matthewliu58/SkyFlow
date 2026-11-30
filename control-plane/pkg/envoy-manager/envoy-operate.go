package envoy_manager

import (
	"bufio"
	"context"
	"control-plane/util"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//const EnvoyPath = "/home/matth/envoy"

var (
	EnvoyPath string
	EnvoyLog  string
)

// EnvoyOperator Envoy operator (adapted for matth directory)
type EnvoyOperator struct {
	AdminAddr  string // Admin address (fixed as http://127.0.0.1:9901)
	ConfigPath string // Config file path (fixed as /home/matth/envoy.yaml)
	GlobalCfg  *EnvoyGlobalConfig
	//flag       bool         //flag == false: system cannot serve, 8083 has no IP
	mu sync.RWMutex // Read-write lock: more efficient for read-heavy scenarios
}

// slogWriter custom Writer that parses Envoy log real level and writes to slog
type slogWriter struct {
	logger *slog.Logger
	stream string // Flag for stdout or stderr (backup only)
}

// Write implements io.Writer interface: parse real level, preserve original newlines
func (w *slogWriter) Write(p []byte) (n int, err error) {
	// 1. Preserve original content (including newlines)
	content := string(p)
	if strings.TrimSpace(content) == "" { // Filter empty lines
		return len(p), nil
	}

	// 2. Guard: if logger (logger1) is nil (e.g. not wired through API path),
	//    skip slog forwarding to avoid nil dereference panic. Console output
	//    (teeWriter.console) is unaffected.
	if w.logger == nil {
		return len(p), nil
	}

	// 2. Core: parse Envoy log real level
	level, msg := parseEnvoyLogLevel(content)

	// 3. Write to slog by real level, preserve original content
	switch level {
	case slog.LevelDebug:
		w.logger.DebugContext(context.Background(), "envoy_log", "stream", w.stream, "content", msg)
	case slog.LevelInfo:
		w.logger.InfoContext(context.Background(), "envoy_log", "stream", w.stream, "content", msg)
	case slog.LevelWarn:
		w.logger.WarnContext(context.Background(), "envoy_log", "stream", w.stream, "content", msg)
	case slog.LevelError:
		w.logger.ErrorContext(context.Background(), "envoy_log", "stream", w.stream, "content", msg)
	default:
		// Unrecognized level, output as info
		w.logger.InfoContext(context.Background(), "envoy_log", "stream", w.stream, "content", msg)
	}

	return len(p), nil
}

// parseEnvoyLogLevel parses Envoy log real level
// Envoy log format: [2025-12-26 16:33:41.715][267487][info][main] xxxx
func parseEnvoyLogLevel(content string) (slog.Level, string) {
	switch {
	case strings.Contains(content, "[debug]"):
		return slog.LevelDebug, content
	case strings.Contains(content, "[info]"):
		return slog.LevelInfo, content
	case strings.Contains(content, "[warn]"):
		return slog.LevelWarn, content
	case strings.Contains(content, "[error]"):
		return slog.LevelError, content
	case strings.Contains(content, "[critical]"):
		return slog.LevelError, content // critical mapped to error level
	default:
		return slog.LevelInfo, content // unknown level defaults to info
	}
}

// teeWriter implements dual output: console + slog (buffered but flushed timely)
type teeWriter struct {
	console io.Writer     // Console output (os.Stdout/os.Stderr)
	slog    *bufio.Writer // slog buffered Writer
}

// Write implements io.Writer interface, core: pass through all bytes (including \n) + flush buffer
func (t *teeWriter) Write(p []byte) (n int, err error) {
	// Step 1: Write to console (preserve original newlines)
	n, err = t.console.Write(p)
	if err != nil {
		return n, err
	}

	// Step 2: Write to slog buffer (including \n)
	_, err = t.slog.Write(p)
	if err != nil {
		return n, err
	}

	// Key point: flush buffer immediately if newline is included (prevent \n from being swallowed)
	if len(p) > 0 && p[len(p)-1] == '\n' {
		err = t.slog.Flush()
	}

	return n, err
}

// Helper function: create Writer with dual output
func NewEnvoyLogWriter(logger *slog.Logger, stream string, console io.Writer) io.Writer {
	// Create slogWriter
	slogW := &slogWriter{
		logger: logger,
		stream: stream,
	}
	// Wrap as buffered Writer (avoid frequent writes)
	bufSlogW := bufio.NewWriter(slogW)
	// Dual output: console + slog
	return &teeWriter{
		console: console,
		slog:    bufSlogW,
	}
}

// NewEnvoyOperator creates Envoy operator instance
func NewEnvoyOperator(adminAddr, configPath string) *EnvoyOperator {
	// Normalize config file path (ensure it's absolute)
	absPath, _ := filepath.Abs(configPath)

	return &EnvoyOperator{
		AdminAddr:  adminAddr,
		ConfigPath: absPath,
		//flag:       false,
		mu: sync.RWMutex{}, // Initialize lock
	}
}

// InitEnvoyGlobalConfig initializes Envoy global config
func (o *EnvoyOperator) InitEnvoyGlobalConfig(uu *util.Config, adminPort int,
	pre string, logger *slog.Logger) error {

	o.mu.Lock()
	defer o.mu.Unlock()

	// Default port 8090
	ports := make([]EnvoyPortConfig, 0)
	for i := 8090; i <= 8090; i++ {
		ports = append(ports, EnvoyPortConfig{Port: i, Enabled: true, RateLimit: PortRateLimitConfig{Bandwidth: 0}})
	}

	// Data plane forwarding port 8083
	targetAddresses := make([]EnvoyTargetAddr, 0)
	for _, ip := range uu.Proxy.IPs {
		targetAddresses = append(targetAddresses, EnvoyTargetAddr{IP: ip, Port: 8095}) //34.174.125.203
	}

	o.GlobalCfg = &EnvoyGlobalConfig{
		AdminPort:   adminPort,
		PathBase:    uu.EnvoyPathBase,
		Ports:       ports,
		TargetAddrs: targetAddresses,
	}

	b, _ := json.Marshal(o.GlobalCfg)
	logger.Info("Initialized Envoy global config", slog.String("pre", pre), slog.String("config", string(b)))

	return nil
}

// CreateOrUpdateEnvoyPort creates/updates Envoy port config
func (o *EnvoyOperator) CreateOrUpdateEnvoyPort(req EnvoyPortCreateReq,
	pre string, logger, logger1 *slog.Logger) (EnvoyPortConfig, error) {

	o.mu.Lock()
	defer o.mu.Unlock()

	// 1. Check if port already exists
	portIdx := -1
	for i, p := range o.GlobalCfg.Ports {
		if p.Port == req.Port {
			portIdx = i
			break
		}
	}

	// 2. Construct port config
	newPortCfg := EnvoyPortConfig{
		Port:    req.Port,
		Enabled: true,
	}

	// 3. Update/add port config
	if portIdx >= 0 {
		o.GlobalCfg.Ports[portIdx] = newPortCfg
	} else {
		o.GlobalCfg.Ports = append(o.GlobalCfg.Ports, newPortCfg)
	}

	logger.Info("CreateOrUpdateEnvoyPort", slog.String("pre", pre),
		slog.Int("port", req.Port))

	// 4. Render config file to matth directory
	if err := RenderEnvoyYamlConfig(o.GlobalCfg, o.ConfigPath); err != nil {
		return EnvoyPortConfig{}, fmt.Errorf("failed to render config: %w", err)
	}

	// 5. Check if Envoy is running; start first time if not, hot reload if yes
	if !o.IsEnvoyRunning() {
		if err := o.StartFirstEnvoy(pre, logger, logger1); err != nil {
			return EnvoyPortConfig{}, fmt.Errorf("failed to start Envoy for the first time: %w", err)
		}
	} else {
		if err := o.HotReloadEnvoyConfig(pre, logger, logger1); err != nil {
			return EnvoyPortConfig{}, fmt.Errorf("failed to hot reload config: %w", err)
		}
	}

	return newPortCfg, nil
}

// DisableEnvoyPort disables Envoy port
func (o *EnvoyOperator) DisableEnvoyPort(port int, pre string, logger, logger1 *slog.Logger) error {

	o.mu.Lock()
	defer o.mu.Unlock()

	// 1. Find and disable port
	portIdx := -1
	for i, p := range o.GlobalCfg.Ports {
		if p.Port == port {
			portIdx = i
			break
		}
	}
	if portIdx < 0 {
		return errors.New("port not configured")
	}

	o.GlobalCfg.Ports[portIdx].Enabled = false
	logger.Info("Disabled port", slog.Int("port", port))

	// 2. Re-render config to matth directory
	if err := RenderEnvoyYamlConfig(o.GlobalCfg, o.ConfigPath); err != nil {
		return fmt.Errorf("failed to render disabled port config: %w", err)
	}

	// 3. Hot reload config
	return o.HotReloadEnvoyConfig(pre, logger, logger1)
}

// UpdateGlobalTargetAddrs updates backend addresses (with write lock)
func (o *EnvoyOperator) UpdateGlobalTargetAddrs(targetAddrs []EnvoyTargetAddr,
	action, pre string, logger, logger1 *slog.Logger) error {
	// Write lock: modifying TargetAddrs, exclusive lock
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.GlobalCfg == nil {
		return errors.New("global config not initialized")
	}
	if len(targetAddrs) == 0 {
		return errors.New("target addrs cannot be empty")
	}

	logger.Info("UpdateGlobalTargetAddrs", slog.String("pre", pre), slog.Any("targetAddrs", targetAddrs))

	b, _ := json.Marshal(o.GlobalCfg)
	logger.Info("UpdateGlobalTargetAddrs, old config",
		slog.String("pre", pre), slog.String("config", string(b)))

	// Snapshot for rollback: a failed render/reload must not leave memory
	// and disk ahead of the running Envoy.
	oldAddrs := append([]EnvoyTargetAddr(nil), o.GlobalCfg.TargetAddrs...)
	o.GlobalCfg.TargetAddrs = applyTargetAction(o.GlobalCfg.TargetAddrs, targetAddrs, action)

	b, _ = json.Marshal(o.GlobalCfg)
	logger.Info("UpdateGlobalTargetAddrs, new config",
		slog.String("pre", pre), slog.String("config", string(b)))

	// Render config
	if err := RenderEnvoyYamlConfig(o.GlobalCfg, o.ConfigPath); err != nil {
		o.rollbackTargetAddrs(oldAddrs, pre, logger)
		return fmt.Errorf("render target addrs failed: %w", err)
	}

	logger.Info("RenderEnvoyYamlConfig success", slog.String("pre", pre))

	if err := o.HotReloadEnvoyConfig(pre, logger, logger1); err != nil {
		o.rollbackTargetAddrs(oldAddrs, pre, logger)
		return fmt.Errorf("hot reload envoy config failed: %w", err)
	}

	//o.flag = true
	logger.Info("UpdateGlobalTargetAddrs, flag changed to true", slog.String("pre", pre))

	return nil
}

// applyTargetAction computes the new target list. Pure function so the
// add/del semantics are unit-testable without a running Envoy. Del keeps
// the original order (the old map rebuild shuffled it on every call).
func applyTargetAction(current, targets []EnvoyTargetAddr, action string) []EnvoyTargetAddr {
	switch action {
	case "add":
		existing := make(map[string]bool, len(current))
		for _, v := range current {
			existing[v.IP] = true
		}
		out := append([]EnvoyTargetAddr(nil), current...)
		for _, v := range targets {
			if !existing[v.IP] {
				out = append(out, v)
				existing[v.IP] = true
			}
		}
		return out
	case "del":
		del := make(map[string]bool, len(targets))
		for _, v := range targets {
			del[v.IP] = true
		}
		out := make([]EnvoyTargetAddr, 0, len(current))
		for _, v := range current {
			if !del[v.IP] {
				out = append(out, v)
			}
		}
		return out
	default:
		return current
	}
}

// rollbackTargetAddrs restores the previous list and re-renders it so disk
// matches the running Envoy again. Caller holds o.mu.
func (o *EnvoyOperator) rollbackTargetAddrs(old []EnvoyTargetAddr, pre string, logger *slog.Logger) {
	o.GlobalCfg.TargetAddrs = old
	if err := RenderEnvoyYamlConfig(o.GlobalCfg, o.ConfigPath); err != nil {
		logger.Error("Rollback render failed", slog.String("pre", pre), slog.Any("err", err))
	}
}

// GetCurrentConfig gets current config (read lock, no data modification)
func (o *EnvoyOperator) GetCurrentConfig() (*EnvoyGlobalConfig, error) {
	// Read lock: read-only access, shared lock (multiple goroutines can read simultaneously)
	o.mu.RLock()
	defer o.mu.RUnlock()

	if o.GlobalCfg == nil {
		return nil, errors.New("global config not initialized")
	}

	// Deep copy: copy scalar fields and reallocate slices so the caller
	// cannot mutate the operator's internal config (including slice elements).
	cfgCopy := &EnvoyGlobalConfig{
		AdminPort: o.GlobalCfg.AdminPort,
		PathBase:  o.GlobalCfg.PathBase,
	}
	if o.GlobalCfg.TargetAddrs != nil {
		cfgCopy.TargetAddrs = make([]EnvoyTargetAddr, len(o.GlobalCfg.TargetAddrs))
		copy(cfgCopy.TargetAddrs, o.GlobalCfg.TargetAddrs)
	}
	if o.GlobalCfg.Ports != nil {
		cfgCopy.Ports = make([]EnvoyPortConfig, len(o.GlobalCfg.Ports))
		copy(cfgCopy.Ports, o.GlobalCfg.Ports)
	}

	return cfgCopy, nil
}

// StartFirstEnvoy starts Envoy for the first time (epoch=0)
func (o *EnvoyOperator) StartFirstEnvoy(pre string, logger, logger1 *slog.Logger) error {

	// 4. Render config file to matth directory
	if err := RenderEnvoyYamlConfig(o.GlobalCfg, o.ConfigPath); err != nil {
		return fmt.Errorf("failed to render config: %w", err)
	}

	// Check if config file exists
	if _, err := os.Stat(o.ConfigPath); os.IsNotExist(err) {
		return fmt.Errorf("config file does not exist: %s", o.ConfigPath)
	}

	// Construct first start command (epoch=0)
	cmd := exec.Command(
		EnvoyPath,
		"-c", o.ConfigPath,
		"--restart-epoch", "0",
		"--base-id", "1000",
		"--log-level", "info",
		"--log-path", EnvoyLog,
		"--drain-time-s", "30",
		"--parent-shutdown-time-s", "60",
	)

	// Log output
	//cmd.Stdout = os.Stdout
	//cmd.Stderr = os.Stderr
	// --------------------------
	// Core modification: preserve console output + forward to logger1
	// --------------------------
	// 1. Create slogWriter for stdout/stderr (associated with logger1)
	//stdoutSlogWriter := &slogWriter{logger: logger1, stream: "stdout"}
	//stderrSlogWriter := &slogWriter{logger: logger1, stream: "stderr"}

	// NewEnvoyLogWriter already tees console + slog; wrapping it in another
	// teeWriter printed every Envoy log line twice on the console.
	cmd.Stdout = NewEnvoyLogWriter(logger1, "stdout", os.Stdout)
	cmd.Stderr = NewEnvoyLogWriter(logger1, "stderr", os.Stderr)

	// Start process
	logger.Info("Starting Envoy for the first time (epoch=0)", slog.String("pre", pre))
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start failed: %w", err)
	}

	// Fail-fast readiness poll: a bad config kills Envoy within a few hundred
	// ms; detect it in one interval instead of after a blind sleep.
	if err := waitProcessAlive(cmd.Process.Pid, 1*time.Second, 100*time.Millisecond); err != nil {
		return fmt.Errorf("Envoy exited immediately after startup: %w", err)
	}

	// Initialize epoch file
	if err := os.WriteFile("/tmp/envoy_epoch", []byte("0"), 0644); err != nil {
		logger.Error("Failed to write epoch file", slog.String("pre", pre), slog.Any("err", err))
	}

	// Wait for process in background (prevent zombies)
	go func() {
		if err := cmd.Wait(); err != nil {
			logger.Error("Envoy process exited", slog.String("pre", pre), slog.Any("err", err))
		}
	}()

	logger.Info(
		"Envoy first start successful", slog.String("pre", pre), slog.Int("pid", cmd.Process.Pid),
	)
	return nil
}

// HotReloadEnvoyConfig fixed hot reload function
func (o *EnvoyOperator) HotReloadEnvoyConfig(pre string, logger, logger1 *slog.Logger) error {
	// Pre-check: ensure Envoy is running
	if !o.IsEnvoyRunning() {
		return errors.New("Envoy is not running, cannot hot reload")
	}

	// ===== 1. Read previous epoch =====
	epoch := 0
	if data, err := os.ReadFile("/tmp/envoy_epoch"); err == nil {
		s := strings.TrimSpace(string(data))
		if n, err := strconv.Atoi(s); err == nil {
			epoch = n
		}
	}
	newEpoch := epoch + 1

	// ===== 2. Start new Envoy =====
	cmd := exec.Command(
		EnvoyPath,
		"-c", o.ConfigPath,
		"--restart-epoch", strconv.Itoa(newEpoch),
		"--base-id", "1000",
		"--log-level", "info",
		"--log-path", EnvoyLog,
		// Bound the old process drain: the 600s default piled up draining
		// processes when reloads happen every scaling tick.
		"--drain-time-s", "30",
		"--parent-shutdown-time-s", "60",
	)

	// Log output
	//cmd.Stdout = os.Stdout
	//cmd.Stderr = os.Stderr
	// --------------------------
	// Core modification: preserve console output + forward to logger1
	// --------------------------
	// 1. Create slogWriter for stdout/stderr (associated with logger1)
	//stdoutSlogWriter := &slogWriter{logger: logger1, stream: "stdout"}
	//stderrSlogWriter := &slogWriter{logger: logger1, stream: "stderr"}

	// NewEnvoyLogWriter already tees console + slog; wrapping it in another
	// teeWriter printed every Envoy log line twice on the console.
	cmd.Stdout = NewEnvoyLogWriter(logger1, "stdout", os.Stdout)
	cmd.Stderr = NewEnvoyLogWriter(logger1, "stderr", os.Stderr)

	// Start new process
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start new Envoy: %w", err)
	}

	// Fail-fast readiness poll. Admin /ready is deliberately NOT used: during
	// hot restart the OLD process still answers LIVE on the shared admin
	// socket, a false positive before the new process validates its config.
	if err := waitProcessAlive(cmd.Process.Pid, 2*time.Second, 200*time.Millisecond); err != nil {
		return fmt.Errorf("new Envoy process exited immediately after startup (PID: %d): %w", cmd.Process.Pid, err)
	}

	// Wait for new process in background (prevent zombies)
	go func() {
		if err := cmd.Wait(); err != nil {
			logger.Error("New Envoy process exited", slog.String("pre", pre), slog.Any("err", err))
		}
	}()

	// ===== 3. Update epoch file =====
	if err := os.WriteFile(
		"/tmp/envoy_epoch",
		[]byte(strconv.Itoa(newEpoch)),
		0644,
	); err != nil {
		return fmt.Errorf("failed to write epoch file: %w", err)
	}

	logger.Info("Envoy hot reload successful", slog.String("pre", pre),
		slog.Int("old_epoch", epoch), slog.Int("new_epoch", newEpoch))
	return nil
}

// IsEnvoyRunning checks if Envoy is running
func (o *EnvoyOperator) IsEnvoyRunning() bool {
	// Exact match: the loose "envoy" pattern also matched unrelated processes.
	cmd := exec.Command("pgrep", "-x", "envoy")
	output, err := cmd.Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(output)) != ""
}

// isProcessAlive checks if process is alive
func isProcessAlive(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// Send null signal to check if process exists
	if err := proc.Signal(syscall.Signal(0)); err != nil {
		return false
	}
	return true
}

// waitProcessAlive returns nil only if the process stays alive for the whole
// window; a crash is reported within one poll interval.
func waitProcessAlive(pid int, window, interval time.Duration) error {
	deadline := time.Now().Add(window)
	for {
		if !isProcessAlive(pid) {
			return fmt.Errorf("process %d is not alive", pid)
		}
		if !time.Now().Before(deadline) {
			return nil
		}
		time.Sleep(interval)
	}
}
