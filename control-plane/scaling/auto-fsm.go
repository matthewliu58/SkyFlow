package scaling

import (
	"bytes"
	"context"
	em "control-plane/pkg/envoy-manager"
	"control-plane/scaling/vultr"
	"control-plane/storage"
	"control-plane/util"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"time"
)

func (s *Scaler) StartAutoScalingTicker(pre string) {

	s.logger.Info("StartAutoScalingTicker", slog.String("pre", pre))

	ticker := time.NewTicker(s.Config.TickerInterval)
	go func() {
		for {
			select {
			case <-ticker.C:
				s.AutoScaling()
			case <-s.stopChan:
				ticker.Stop()
				return
			}
		}
	}()
}

// StopTicker stops the periodic task
func (s *Scaler) StopTicker() {
	close(s.stopChan)
}

// Calculate current perturbation \widetilde P_i(t)
func (s *Scaler) calculatePerturbation(pre string) float64 {

	var queue []interface{}

	queue = s.Node.VolatilityQueue.SnapshotLatestFirst()
	if len(queue) <= 1 {
		s.logger.Info("The data of volatility queue is spare", slog.String("pre", pre))
		return 0
	}

	avgCache := queue[0].(storage.NetworkTelemetry).NodeCongestion.AvgWeightedCache
	avgCache_ := queue[1].(storage.NetworkTelemetry).NodeCongestion.AvgWeightedCache
	threshold := s.Config.VolatilityThreshold

	if (avgCache <= threshold && avgCache_ <= threshold) || (avgCache >= threshold && avgCache_ >= threshold) {
		s.logger.Info("Latest volatility is insignificant",
			slog.String("pre", pre), slog.Float64("avg_cache_curr", avgCache),
			slog.Float64("avg_cache_prev", avgCache_), slog.Float64("threshold", threshold))
		return 0
	}
	return math.Abs(avgCache - avgCache_)
}

func (s *Scaler) calculateVolatilityAccumulation() float64 {
	a := s.Node.Perturbation*s.Config.VolatilityWeight + s.Node.Accumulation*s.Config.DecayFactor
	if a < 0 {
		return 0
	}
	return a
}

func (s *Scaler) calculateDelta(node *NodeState) float64 {
	if s.Override != nil && s.Override.Delta != nil {
		return *s.Override.Delta
	}
	P := node.Perturbation
	A := node.Accumulation
	cost := s.calculateCost(node)
	delta := -s.Config.DecayFactor*s.Config.VolatilityWeight*s.Config.QueueWeight*A*P + s.Config.CostWeight*cost
	return delta
}

// calculateCost calculates cost using paper formula
func (s *Scaler) calculateCost(node *NodeState) float64 {
	switch node.State {
	case StateInactive:
		return s.Config.ScalingCostFixed + s.Config.ScalingCostVariable*node.Perturbation
	case StateDormant:
		return s.Config.ScalingCostVariable * node.Perturbation
	default:
		return 0
	}
}

func (s *Scaler) AutoScaling() {

	pre := util.GenerateRandomLetters(5)
	s.logger.Info("AutoScaling", slog.String("pre", pre))

	if !s.tryMu.TryLock() {
		s.logger.Warn("Cannot get lock", slog.String("pre", pre))
		return
	}
	defer s.tryMu.Unlock()

	//1. Check current state
	s.scalerDump(pre+"-before-check-state", s.logger)

	node := s.Node
	switch s.getState() {
	case StateScalingUp, StateReleasing:
		// Transient states: operations run synchronously under tryMu and
		// resolve within the same tick, so skip if one is still in flight.
		s.logger.Info("Node is in a transient state", slog.String("pre", pre))
		return
	case StateTriggered:
		if s.now().Before(s.getRetainTime()) {
			s.logger.Info("Node is triggered, retention is available",
				slog.String("pre", pre))
			return
		}
		// Active retention expired: go dormant (VM kept, health off) with a
		// fresh dormant retention window; re-evaluate on the next tick.
		node.State = StateDormant
		s.triggerDormant(VM{}, pre)
		node.RetainTime = s.now().Add(s.Config.BaseRetentionTime)
		s.logger.Info("Triggered retention expired, node changed to dormant", slog.String("pre", pre))
		return
	case StateDormant, StatePermanent:
		if s.now().Before(s.getRetainTime()) {
			// Within retention: stay dormant, but fresh volatility below may
			// still re-activate the node (fast restart).
			s.logger.Info("Node is dormant or permanent, retention is available",
				slog.String("pre", pre))
		} else {
			// Retention expired: mark for release; a negative delta below can
			// still re-activate before the VM is actually deleted.
			s.logger.Info("Node is dormant or permanent, retention expired",
				slog.String("pre", pre))
			node.State = StateReleasing
		}
	case StateInactive:
		s.logger.Info("Node is inactive", slog.String("pre", pre))
	default:
		s.logger.Warn("Unhandled default case", slog.String("pre", pre))
	}

	// 2. Calculate current perturbation P, volatility Z, and delta
	node.Perturbation = s.calculatePerturbation(pre)
	node.Accumulation = s.calculateVolatilityAccumulation()
	delta := s.calculateDelta(s.Node)
	s.scalerDump(pre+"-after-calculate-delta", s.logger)
	s.logger.Info("Calculate delta", slog.String("pre", pre), slog.Float64("delta", delta))

	// 3. Perform scaling
	if delta < 0 {
		switch s.getState() {
		case StateInactive:
			node.State = StateScalingUp
			ok, vm := s.triggerScalingFromInit(1, VM{}, pre, s.logger)
			if vm.PublicIP != "" {
				node.ScaledVMs = append(node.ScaledVMs, vm)
			}
			if ok {
				node.State = StateTriggered
				node.ScaleHistory = append(node.ScaleHistory, ScaleEvent{Time: s.now(), Amount: 1, ScaledVM: vm})
				retain, state := s.calculateRetention(pre)
				node.RetainTime = retain
				if state == StatePermanent {
					node.State = StatePermanent
				}
			} else {
				// Roll back so the next tick can retry; leaving StateScalingUp
				// here used to wedge the FSM forever.
				s.logger.Error("TriggerScalingFromInit failed, roll back to inactive", slog.String("pre", pre))
				node.State = StateInactive
			}
		case StateDormant, StateReleasing:
			// Releasing here means dormancy expired but the VM is not deleted
			// yet; fresh volatility re-activates it instead of releasing.
			if s.triggerScalingFromDormant(VM{}, pre) {
				node.State = StateTriggered
				node.ScaleHistory = append(node.ScaleHistory, ScaleEvent{Time: s.now(), Amount: 1})
				retain, state := s.calculateRetention(pre)
				node.RetainTime = retain
				if state == StatePermanent {
					node.State = StatePermanent
				}
			} else {
				s.logger.Error("TriggerScalingFromDormant failed", slog.String("pre", pre))
			}
		default:
			s.logger.Warn("Unhandled default case", slog.String("pre", pre))
		}
	}

	s.scalerDump(pre+"-after-scaling", s.logger)
	if node.State == StateScalingUp || node.State == StateTriggered || node.State == StatePermanent {
		return
	}

	// 4. No scale-up: release nodes whose dormancy/permanence expired.
	if s.getState() == StateReleasing {
		if s.triggerRelease(VM{}, pre) {
			node.State = StateInactive
		} else {
			// Delete failed: keep the VM record and retry after a window
			// instead of losing track of a running (billed) VM.
			node.State = StateDormant
			node.RetainTime = s.now().Add(s.Config.BaseRetentionTime)
		}
	}

	s.scalerDump(pre+"-before-end", s.logger)
}

func (s *Scaler) triggerScalingFromDormant(vm_ VM, pre string) bool {

	s.logger.Info("TriggerScalingFromDormant", slog.String("pre", pre), slog.Any("VM", vm_))
	var ip string

	if vm_.PublicIP != "" {
		ip = vm_.PublicIP
	} else {
		if len(s.Node.ScaledVMs) <= 0 {
			s.logger.Error("No scaled VMs found", slog.String("pre", pre))
			return false
		}
		vm := s.Node.ScaledVMs[0]
		ip = vm.PublicIP
	}

	setState := "on"
	if b := setHealthState(ip, setState, pre, s.logger); b == false {
		return false
	}
	return true
}

func (s *Scaler) triggerDormant(vm_ VM, pre string) bool {

	s.logger.Info("TriggerDormant", slog.String("pre", pre), slog.Any("VM", vm_))
	var ip string

	if vm_.PublicIP != "" {
		ip = vm_.PublicIP
	} else {
		if len(s.Node.ScaledVMs) <= 0 {
			s.logger.Error("No scaled VMs found", slog.String("pre", pre))
			return false
		}
		vm := s.Node.ScaledVMs[0]
		ip = vm.PublicIP
	}

	setState := "off"
	if b := setHealthState(ip, setState, pre, s.logger); b == false {
		return false
	}
	return true
}

func (s *Scaler) triggerRelease(vm_ VM, pre string) bool {

	s.logger.Info("TriggerRelease", slog.String("pre", pre), slog.Any("VM", vm_))
	var vm VM

	if vm_.PublicIP != "" {
		vm = vm_
	} else {
		if len(s.Node.ScaledVMs) <= 0 {
			// Nothing to release: treat as success so the FSM can move on.
			s.logger.Info("No scaled VMs to release", slog.String("pre", pre))
			return true
		}
		vm = s.Node.ScaledVMs[0]
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Minute)
	defer cancel()

	if err := s.Interface.Operate.DeleteVM(ctx, vm.VMName, pre, logger); err != nil {
		s.logger.Error("DeleteVM failed", slog.String("pre", pre), slog.Any("err", err))
		return false
	}

	// Forget the released VM so a later scale-up creates a fresh one instead
	// of redeploying to a deleted instance.
	kept := s.Node.ScaledVMs[:0]
	for _, v := range s.Node.ScaledVMs {
		if v.VMName != vm.VMName {
			kept = append(kept, v)
		}
	}
	s.Node.ScaledVMs = kept

	// Update envoy configuration
	if _, err := sendAddTargetIpsRequest([]em.EnvoyTargetAddr{{IP: vm.PublicIP, Port: 8095}},
		ActionDelVM, pre, logger); err != nil {
		s.logger.Error("SendAddTargetIpsRequest failed", slog.String("pre", pre),
			slog.Any("VM", vm_), slog.Any("err", err))
	} else {
		s.logger.Info("SendAddTargetIpsRequest success", slog.String("pre", pre),
			slog.Any("VM", vm_))
	}
	s.logger.Info("Releasing node", slog.String("pre", pre), slog.String("VM name", vm.VMName))
	return true
}

func (s *Scaler) calculateRetention(pre string) (time.Time, NodeStatus) {

	now := s.now()
	var activePotent float64
	retDecay := s.Config.RetentionDecay // Decay window, e.g., 10min

	validHistory := make([]ScaleEvent, 0)
	for _, evt := range s.Node.ScaleHistory {
		delta := now.Sub(evt.Time)
		if delta > retDecay {
			continue // Beyond decay window, discard
		}
		validHistory = append(validHistory, evt)
		weight := expDecay(delta, retDecay)
		activePotent += float64(evt.Amount) * weight
	}
	s.Node.ScaleHistory = validHistory

	// Configuration parameters
	baseRetention := s.Config.BaseRetentionTime
	amplifier := s.Config.RetentionAmplifier
	permanentThreshold := s.Config.PermanentThreshold
	permanentDuration := s.Config.PermanentDuration

	// Formula: extra time = amplifier * activePotent (seconds)
	extraRetention := time.Duration(amplifier*activePotent) * time.Second
	totalRetention := baseRetention + extraRetention

	s.logger.Info("CalculateRetention", slog.String("pre", pre), slog.Float64("activePotent", activePotent),
		slog.Duration("extraRetention", extraRetention), slog.Duration("totalRetention", totalRetention))

	if totalRetention >= permanentThreshold {
		return now.Add(permanentDuration), StatePermanent
	}

	return now.Add(totalRetention), StateEnd
}

// Exponential decay function
func expDecay(delta time.Duration, tau time.Duration) float64 {
	deltaSec := delta.Seconds()
	tauSec := tau.Seconds()
	return math.Exp(-deltaSec / tauSec)
}

func setHealthState(apiHost, setState, pre string, logger *slog.Logger) bool {

	apiURL := fmt.Sprintf("http://%s:8095/healthStateChange", apiHost) // Use the passed apiHost
	params := url.Values{}
	params.Add("set", setState)

	reqURL := fmt.Sprintf("%s?%s", apiURL, params.Encode())
	resp, err := http.Get(reqURL)
	if err != nil {
		logger.Error("Request failed", slog.String("pre", pre),
			slog.String("url", reqURL), slog.Any("err", err))
		return false
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		logger.Info("HealthStateChange success", slog.String("pre", pre),
			slog.String("set state", setState))
	} else {
		logger.Error("HealthStateChange failed", slog.String("pre", pre),
			slog.Int64("status code", int64(resp.StatusCode)))
		return false
	}
	return true
}

// sendAddTargetIpsRequest sends request to specified API route
func sendAddTargetIpsRequest(targetIps []em.EnvoyTargetAddr,
	action, pre string, logger *slog.Logger) (*em.APICommonResp, error) {

	url := "http://127.0.0.1:8081/envoy/cfg/setTargetIps"
	body, err := json.Marshal(targetIps)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request body: %v", err)
	}

	logger.Info("SendAddTargetIpsRequest", slog.String("pre", pre),
		slog.String("action", action), slog.Any("addr", targetIps))

	req, err := http.NewRequest("POST", url, bytes.NewBuffer(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %v", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Action", action)

	client := &http.Client{Timeout: time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %v", err)
	}
	defer resp.Body.Close()

	var response em.APICommonResp
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return nil, fmt.Errorf("failed to decode response: %v", err)
	}

	return &response, nil
}

func (s *Scaler) createVM(ctx context.Context, pre string, logger *slog.Logger) (VM, error) {

	vmName := util.Config_.Node.Provider + "-" + util.GenerateRandomLetters_(5)
	logger.Info("Creating VM", slog.String("pre", pre), slog.String("VM", vmName))

	var password string

	// 1. Creating VM
	instance, err := s.Interface.Operate.CreateVM(ctx, vmName, pre, logger)
	if err != nil {
		return VM{}, err
	}
	// Provider-specific result: vultr returns CreateInstanceResp (ID +
	// password), AWS returns the instance ID string, GCP returns nil (the
	// instance name is the label generated above). The old unconditional
	// vultr type assertion panicked for AWS.
	switch v := instance.(type) {
	case vultr.CreateInstanceResp:
		vmName = v.Instance.ID
		password = v.Instance.DefaultPassword
	case string:
		vmName = v
	}
	logger.Info("Waiting for VM startup & public IP", slog.String("pre", pre), slog.String("VM", vmName))

	const (
		totalTimeout = 2 * time.Minute
		pollInterval = 10 * time.Second
	)
	var ip string
	timeout := time.After(totalTimeout)
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	//2. Checking for public IP
	for {
		select {
		case <-ctx.Done():
			return VM{}, fmt.Errorf("CreateVM context canceled: %w", ctx.Err())
		case <-timeout:
			return VM{}, fmt.Errorf("Timeout waiting for VM %s public IP after %v", vmName, totalTimeout)
		case <-ticker.C:
			ip, err = s.Interface.Operate.GetVMPublicIP(ctx, vmName, pre, logger)
			if err == nil && ip != "" && ip != "0.0.0.0" {
				logger.Info("Got VM public IP successfully",
					slog.String("pre", pre), slog.String("vmName", vmName), slog.String("ip", ip))
				goto END
			}
			logger.Info("VM IP not ready yet, retrying...",
				slog.String("pre", pre), slog.String("vmName", vmName))
		}
	}
END:
	return VM{PublicIP: ip, VMName: vmName, StartTime: s.now(), Password: password}, nil
}

func (s *Scaler) deployAndAttachVM(vm VM, pre string, logger *slog.Logger) error {

	logger.Info("Deploying binaries to VM", slog.String("pre", pre), slog.Any("vm", vm))

	if err := deployBinaryToServer(
		username,
		vm.PublicIP,
		vm.Password,
		"22",
		localPathProxy,
		remotePathProxy,
		binaryProxy,
		pre,
		logger,
	); err != nil {
		s.logger.Error("DeployAndAttachVM failed", slog.String("pre", pre),
			slog.String("binaryProxy", binaryProxy), slog.Any("VM", vm), slog.Any("err", err))
		return err
	} else {
		s.logger.Info("deployAndAttachVM success", slog.String("pre", pre),
			slog.String("binaryProxy", binaryProxy), slog.Any("VM", vm))
	}

	time.Sleep(2 * time.Second)

	if err := deployBinaryToServer(
		username,
		vm.PublicIP,
		vm.Password,
		"22",
		localPathPlane,
		remotePathPlane,
		binaryPlane,
		pre,
		logger,
	); err != nil {
		s.logger.Error("DeployAndAttachVM failed", slog.String("pre", pre),
			slog.String("binaryPlane", binaryPlane), slog.Any("VM", vm), slog.Any("err", err))
		return err
	} else {
		s.logger.Info("DeployAndAttachVM success", slog.String("pre", pre),
			slog.String("binaryPlane", binaryPlane), slog.Any("VM", vm))
	}

	if _, err := sendAddTargetIpsRequest([]em.EnvoyTargetAddr{{IP: vm.PublicIP, Port: 8095}},
		ActionAddVM, pre, logger); err != nil {
		s.logger.Error("SendAddTargetIpsRequest failed", slog.String("pre", pre),
			slog.Any("VM", vm), slog.Any("err", err))
		return err
	} else {
		s.logger.Info("SendAddTargetIpsRequest success", slog.String("pre", pre),
			slog.Any("VM", vm))
	}
	return nil
}

func (s *Scaler) triggerScalingFromInit(n int, vm_ VM, pre string, logger *slog.Logger) (bool, VM) {

	logger.Info("TriggerScalingFromInit", slog.String("pre", pre), slog.Any("n", n), slog.Any("vm", vm_))
	vm := VM{}
	var err error

	if vm_.PublicIP != "" {
		s.logger.Info("Specific VM action", slog.String("pre", pre))
		vm = vm_
	} else {
		if len(s.Node.ScaledVMs) == 0 {
			s.logger.Info("Crete new VM", slog.String("pre", pre))
			// Must outlive createVM's 2-minute public-IP polling window;
			// the old 1-minute ctx always expired first.
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			vm, err = s.createVM(ctx, pre, logger)
			if err != nil {
				s.logger.Error("Create VM failed", slog.String("pre", pre), slog.Any("err", err))
				return false, VM{}
			}
		} else {
			vm = s.Node.ScaledVMs[0]
			s.logger.Info("Already exist VM", slog.String("pre", pre))
		}
	}
	logger.Info("Create VM success", slog.String("pre", pre), slog.Any("VM", vm))

	err = s.deployAndAttachVM(vm, pre, logger)
	if err != nil {
		s.logger.Error("DeployAndAttachVM failed", slog.String("pre", pre), slog.Any("err", err))
		return false, vm
	}

	s.logger.Info("DeployAndAttachVM success", slog.String("pre", pre), slog.Any("VM", vm))
	return true, vm
}
