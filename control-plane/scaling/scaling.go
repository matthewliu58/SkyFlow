package scaling

import (
	"context"
	"control-plane/scaling/aws"
	"control-plane/scaling/gcp"
	"control-plane/scaling/vultr"
	"control-plane/util"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

type NodeStatus int

const (
	StateInactive NodeStatus = iota
	StateDormant
	StateTriggered
	StateScalingUp
	StateReleasing
	StatePermanent
	StateEnd
)

const (
	ActionInit    = "init"
	ActionScaleUp = "scale_up"
	ActionSleep   = "sleep"
	ActionReStart = "restart"
	ActionRelease = "release"
	ActionAddVM   = "add"
	ActionDelVM   = "del"
)

// ScaleConfig defines auto-scaling related parameters. Symbols follow the
// paper (Sec. 5, Eq. 5–6): w^P = VolatilityWeight, w^S = QueueWeight,
// γ = DecayFactor, V^S = CostWeight, α = ScalingCostFixed,
// β = ScalingCostVariable (α > β), η = ScalingRatio.
type ScaleConfig struct {
	VolatilityWeight    float64       `json:"volatility_weight"`     // w^P_i
	QueueWeight         float64       `json:"queue_weight"`          // w^S_i
	DecayFactor         float64       `json:"decay_factor"`          // γ_i
	CostWeight          float64       `json:"cost_weight"`           // V^S_i, DPP control parameter
	ScalingCostFixed    float64       `json:"scaling_cost_fixed"`    // α_i: cold-start cost per instance
	ScalingCostVariable float64       `json:"scaling_cost_variable"` // β_i: dormant-wake cost per instance, β < α
	ScalingRatio        float64       `json:"scaling_ratio"`         // η: m_i = ceil(η·N_i)
	RetentionAmplifier  float64       `json:"retention_amplifier"`
	BaseRetentionTime   time.Duration `json:"base_retention_time"` // Retention mechanism
	RetentionDecay      time.Duration `json:"retention_decay"`
	PermanentThreshold  time.Duration `json:"permanent_threshold"`
	PermanentDuration   time.Duration `json:"permanent_duration"`
	TickerInterval      time.Duration `json:"ticker_interval"` // Periodic task
}

// NodeState represents the auto-scaling state of each node
type NodeState struct {
	ID              string           `json:"id"`
	State           NodeStatus       `json:"state"`
	Perturbation    float64          `json:"perturbation"` //perturbation
	Accumulation    float64          `json:"accumulation"` //volatility accumulation
	RetainTime      time.Time        `json:"retain_time"`
	ScaledVMs       []VM             `json:"scaled_vms"` //Currently only supports single round state machine rotation
	ScaleHistory    []ScaleEvent     `json:"scale_history"`
	VolatilityQueue *util.FixedQueue `json:"volatility_queue"` // Volatility queue (only snapshot exposed)
}

type ScaleEvent struct {
	Time     time.Time `json:"time"`
	Amount   int       `json:"amount"`
	ScaledVM VM        `json:"scaled_vm,omitempty"`
}

type VM struct {
	PublicIP  string    `json:"public_ip"`
	VMName    string    `json:"vm_name"`
	StartTime time.Time `json:"start_time"`
	Password  string    `json:"password"`
	//Status    NodeStatus `json:"status"`
}

type ScalerOverride struct {
	Now        *time.Time  `json:"now"`
	Delta      *float64    `json:"delta"`
	State      *NodeStatus `json:"state"`
	RetainTime *time.Time  `json:"retain_time"`
}

type Scaler struct {
	Interface    VMScalingInterfaces
	Config       *ScaleConfig    `json:"config"`             // Configuration
	Node         *NodeState      `json:"node"`               // Single node state
	Override     *ScalerOverride `json:"override,omitempty"` // ====== For testing / simulation ======
	ManualAction string
	stopChan     chan struct{} // Periodic task stop channel
	tryMu        TryMutex      // Try-lock mutex to protect concurrent node state access
	logger       *slog.Logger  // Logger
}

type TryMutex struct {
	locked int32
	mu     sync.Mutex
}

func (m *TryMutex) TryLock() bool {
	if !atomic.CompareAndSwapInt32(&m.locked, 0, 1) {
		// Already locked, return false immediately
		return false
	}
	m.mu.Lock()
	return true
}

func (m *TryMutex) Unlock() {
	atomic.StoreInt32(&m.locked, 0)
	m.mu.Unlock()
}

// NewDefaultScaleConfig returns ScaleConfig with default values
func NewDefaultScaleConfig() *ScaleConfig {
	return &ScaleConfig{
		VolatilityWeight:    1.0, // w^P
		QueueWeight:         1.0, // w^S
		DecayFactor:         0.8, // γ
		CostWeight:          0.1, // V^S: default cost sensitivity
		ScalingCostFixed:    1.0, // α: cold start
		ScalingCostVariable: 0.2, // β: dormant wake, must stay < α (paper Eq. 6)
		ScalingRatio:        0.1, // η = 0.1 (paper default)
		RetentionAmplifier:  400.0,
		BaseRetentionTime:   10 * time.Minute, // Retention mechanism
		RetentionDecay:      10 * time.Minute,
		PermanentThreshold:  40 * time.Minute,
		PermanentDuration:   120 * time.Minute,
		TickerInterval:      30 * time.Second, // Periodic task
	}
}

// NewNodeState initializes a single node state
func NewNodeState(id string, queue *util.FixedQueue) *NodeState {
	return &NodeState{
		ID:              id,
		Perturbation:    0, // Current perturbation
		Accumulation:    0, // volatility accumulation
		State:           StateInactive,
		RetainTime:      time.Time{}, // Retention time
		ScaledVMs:       []VM{},      //Currently only supports single round state machine rotation
		ScaleHistory:    []ScaleEvent{},
		VolatilityQueue: queue,
	}
}

// NewScaler initializes the Scaler controller
func NewScaler(nodeID string, config *ScaleConfig, queue *util.FixedQueue, pre string, logger *slog.Logger) *Scaler {

	logger.Info("NewScaler", slog.String("pre", pre), slog.String("nodeID", nodeID), slog.Any("config", config))
	if config == nil {
		config = NewDefaultScaleConfig()
	}

	si := InitInterface(util.Config_.Node.Provider, util.Config_.Scaling.Config, pre, logger)
	return &Scaler{
		Interface:    si,
		Config:       config,
		Node:         NewNodeState(nodeID, queue),
		stopChan:     make(chan struct{}),
		Override:     nil,
		ManualAction: ActionInit,
		logger:       logger,
	}
}

func (s *Scaler) scalerDump(pre string, logger *slog.Logger) {
	s.logger.Info("Scalar dump", slog.String("pre", pre), slog.Any("config", s.Config),
		slog.Any("node", s.Node), slog.Any("override", s.Override))
}

func (s *Scaler) now() time.Time {
	now := time.Now()
	if s.Override != nil && s.Override.Now != nil {
		now = *s.Override.Now
	}
	return now
}

func (s *Scaler) getRetainTime() time.Time {
	if s.Override != nil && s.Override.RetainTime != nil {
		return *s.Override.RetainTime
	}
	return s.Node.RetainTime
}

func (s *Scaler) getState() NodeStatus {
	if s.Override != nil && s.Override.State != nil {
		return *s.Override.State
	}
	return s.Node.State
}

const (
	Vultr = "vultr"
	GCP   = "gcp"
	AWS   = "aws"
)

type OperateInterface interface {
	CreateVM(ctx context.Context, vmName string, pre string, logger *slog.Logger) (interface{}, error)
	GetVMPublicIP(ctx context.Context, vmName string, pre string, logger *slog.Logger) (string, error)
	DeleteVM(ctx context.Context, vmName string, pre string, logger *slog.Logger) error
}

type VMScalingInterfaces struct {
	Operate OperateInterface
}

func InitInterface(provider, config string, pre string, logger *slog.Logger) VMScalingInterfaces {

	var vs VMScalingInterfaces
	vs.Operate = nil

	switch provider {
	case GCP:
		gcpCfg, err := gcp.ExtractGCPFromInterface(config)
		if err != nil {
			logger.Error("ExtractGCPFromInterface failed", slog.String("pre", pre), slog.Any("err", err))
			return vs
		}
		vs.Operate = gcp.NewScalingOperate(gcpCfg, util.Config_.Scaling.SshKey, pre, logger)
	case Vultr:
		vultrCfg, err := vultr.ExtractVultrFromInterface(config)
		if err != nil {
			logger.Error("ExtractVultrFromInterface failed", slog.String("pre", pre), slog.Any("err", err))
			return vs
		}
		vs.Operate = vultr.NewScalingOperate(vultrCfg, pre, logger)
	case AWS:
		awsCfg, err := aws.ExtractAWSFromInterface(config)
		if err != nil {
			logger.Error("ExtractAWSFromInterface failed", slog.String("pre", pre), slog.Any("err", err))
			return vs
		}
		vs.Operate = aws.NewScalingOperate(awsCfg, util.Config_.Scaling.SshKey, pre, logger)
	default:
		logger.Error("Unsupported provider", slog.String("pre", pre), slog.String("provider", provider))
	}

	return vs
}
