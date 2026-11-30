package scaling

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"testing"
	"time"

	"control-plane/storage"
	"control-plane/util"
)

func fsmLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// fakeOperate records calls and lets tests force failures without any cloud API.
type fakeOperate struct {
	creates   int
	createErr error
	deleted   []string
	deleteErr error
}

func (f *fakeOperate) CreateVM(ctx context.Context, vmName, pre string, logger *slog.Logger) (interface{}, error) {
	f.creates++
	return nil, f.createErr
}

func (f *fakeOperate) GetVMPublicIP(ctx context.Context, vmName, pre string, logger *slog.Logger) (string, error) {
	return "", errors.New("not implemented in fake")
}

func (f *fakeOperate) DeleteVM(ctx context.Context, vmName, pre string, logger *slog.Logger) error {
	f.deleted = append(f.deleted, vmName)
	return f.deleteErr
}

func newTestScaler(op OperateInterface) *Scaler {
	// createVM reads the global config for the VM name prefix.
	util.Config_ = &util.Config{Node: util.NodeConfig{Provider: "gcp"}}
	return &Scaler{
		Interface:    VMScalingInterfaces{Operate: op},
		Config:       NewDefaultScaleConfig(),
		Node:         NewNodeState("test-node", util.NewFixedQueue(20, fsmLogger())),
		stopChan:     make(chan struct{}),
		ManualAction: ActionInit,
		logger:       fsmLogger(),
	}
}

func deltaPtr(v float64) *float64 { return &v }

// Regression: a failed scale-up used to leave the FSM in StateScalingUp,
// which every later tick skips -> permanently wedged. It must roll back to
// Inactive so the next tick retries.
func TestAutoScalingScaleUpFailureRollsBack(t *testing.T) {
	op := &fakeOperate{createErr: errors.New("cloud unavailable")}
	s := newTestScaler(op)
	s.Override = &ScalerOverride{Delta: deltaPtr(-1)}

	s.AutoScaling()
	if s.Node.State != StateInactive {
		t.Fatalf("state = %v, want StateInactive after failed scale-up", s.Node.State)
	}
	s.AutoScaling()
	if op.creates != 2 {
		t.Fatalf("creates = %d, want 2 (second tick must retry)", op.creates)
	}
}

// Regression: a dormant node WITHIN its retention window used to be released
// whenever delta >= 0 (the two switch blocks crossed paths). It must stay.
func TestAutoScalingDormantWithinRetentionNotReleased(t *testing.T) {
	op := &fakeOperate{}
	s := newTestScaler(op)
	s.Node.State = StateDormant
	s.Node.RetainTime = time.Now().Add(time.Hour)
	s.Node.ScaledVMs = []VM{{VMName: "vm-1", PublicIP: "1.2.3.4"}}
	s.Override = &ScalerOverride{Delta: deltaPtr(1)}

	s.AutoScaling()
	if s.Node.State != StateDormant {
		t.Fatalf("state = %v, want StateDormant (retention still valid)", s.Node.State)
	}
	if len(op.deleted) != 0 {
		t.Fatalf("DeleteVM called %v within retention", op.deleted)
	}
	if len(s.Node.ScaledVMs) != 1 {
		t.Fatalf("ScaledVMs = %v, want kept", s.Node.ScaledVMs)
	}
}

// Regression: an EXPIRED dormant node used to fall into the default branch and
// never release. It must now delete the VM, forget it, and return to Inactive.
func TestAutoScalingExpiredDormantReleased(t *testing.T) {
	op := &fakeOperate{}
	s := newTestScaler(op)
	s.Node.State = StateDormant
	s.Node.RetainTime = time.Now().Add(-time.Hour)
	s.Node.ScaledVMs = []VM{{VMName: "vm-1", PublicIP: "1.2.3.4"}}
	s.Override = &ScalerOverride{Delta: deltaPtr(1)}

	s.AutoScaling()
	if s.Node.State != StateInactive {
		t.Fatalf("state = %v, want StateInactive after release", s.Node.State)
	}
	if len(op.deleted) != 1 || op.deleted[0] != "vm-1" {
		t.Fatalf("deleted = %v, want [vm-1]", op.deleted)
	}
	if len(s.Node.ScaledVMs) != 0 {
		t.Fatalf("ScaledVMs = %v, want cleared (no redeploy to dead VM)", s.Node.ScaledVMs)
	}
}

// A failed DeleteVM must not lose track of a still-running (billed) VM:
// keep the record and retry after a retention window.
func TestAutoScalingReleaseFailureRetriesLater(t *testing.T) {
	op := &fakeOperate{deleteErr: errors.New("api down")}
	s := newTestScaler(op)
	s.Node.State = StateDormant
	s.Node.RetainTime = time.Now().Add(-time.Hour)
	s.Node.ScaledVMs = []VM{{VMName: "vm-1", PublicIP: "1.2.3.4"}}
	s.Override = &ScalerOverride{Delta: deltaPtr(1)}

	s.AutoScaling()
	if s.Node.State != StateDormant {
		t.Fatalf("state = %v, want StateDormant (retry later)", s.Node.State)
	}
	if len(s.Node.ScaledVMs) != 1 {
		t.Fatalf("ScaledVMs = %v, want kept after failed delete", s.Node.ScaledVMs)
	}
	if !s.Node.RetainTime.After(time.Now()) {
		t.Fatalf("RetainTime = %v, want a future retry window", s.Node.RetainTime)
	}
}

// Regression: an expired Triggered node had no handling branch and stayed
// Triggered forever. It must go dormant (VM kept, health off).
func TestAutoScalingTriggeredExpiredGoesDormant(t *testing.T) {
	op := &fakeOperate{}
	s := newTestScaler(op)
	s.Node.State = StateTriggered
	s.Node.RetainTime = time.Now().Add(-time.Hour)
	// No ScaledVMs: triggerDormant logs and returns false, but the state
	// transition must still happen (no HTTP involved).

	s.AutoScaling()
	if s.Node.State != StateDormant {
		t.Fatalf("state = %v, want StateDormant", s.Node.State)
	}
	if !s.Node.RetainTime.After(time.Now()) {
		t.Fatalf("RetainTime = %v, want fresh dormant window", s.Node.RetainTime)
	}
	if len(op.deleted) != 0 {
		t.Fatalf("expired Triggered must go dormant, not release: %v", op.deleted)
	}
}

func TestCalculatePerturbation(t *testing.T) {
	s := newTestScaler(&fakeOperate{})
	push := func(v float64) {
		s.Node.VolatilityQueue.Push(storage.NetworkTelemetry{
			NodeCongestion: storage.NodeCongestionInfo{AvgWeightedCache: v},
		})
	}

	// Sparse queue: no perturbation.
	push(0.1)
	if p := s.calculatePerturbation("t"); p != 0 {
		t.Fatalf("single sample perturbation = %v, want 0", p)
	}
	// Crossing the 0.6 threshold: perturbation = |diff|.
	push(0.8)
	if p := s.calculatePerturbation("t"); math.Abs(p-0.7) > 1e-9 {
		t.Fatalf("crossing perturbation = %v, want 0.7", p)
	}
	// Both on the same side: insignificant.
	push(0.9)
	if p := s.calculatePerturbation("t"); p != 0 {
		t.Fatalf("same-side perturbation = %v, want 0", p)
	}
}

func TestCalculateRetention(t *testing.T) {
	s := newTestScaler(&fakeOperate{})

	// One recent event: base 10min + ~400s extra < 40min permanent threshold.
	s.Node.ScaleHistory = []ScaleEvent{{Time: time.Now(), Amount: 1}}
	retain, state := s.calculateRetention("t")
	if state != StateEnd {
		t.Fatalf("state = %v, want StateEnd for a single recent event", state)
	}
	if !retain.After(time.Now()) {
		t.Fatalf("retain = %v, want future", retain)
	}

	// Sustained scaling (10 events in window): extra ~4000s pushes total
	// retention past the permanent threshold.
	s.Node.ScaleHistory = nil
	for i := 0; i < 10; i++ {
		s.Node.ScaleHistory = append(s.Node.ScaleHistory, ScaleEvent{Time: time.Now(), Amount: 1})
	}
	retain, state = s.calculateRetention("t")
	if state != StatePermanent {
		t.Fatalf("state = %v, want StatePermanent for sustained scaling", state)
	}
	want := time.Now().Add(s.Config.PermanentDuration)
	if math.Abs(retain.Sub(want).Seconds()) > 5 {
		t.Fatalf("retain = %v, want ~%v", retain, want)
	}
}
