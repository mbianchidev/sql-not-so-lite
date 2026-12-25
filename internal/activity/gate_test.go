package activity

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCloseWhenIdleWaitsForRunningOperations(t *testing.T) {
	var gate Gate
	if !gate.Enter() || !gate.Enter() {
		t.Fatal("open gate refused an operation")
	}
	closed := make(chan error, 1)
	go func() { closed <- gate.CloseWhenIdle(context.Background()) }()

	gate.Exit()
	select {
	case <-closed:
		t.Fatal("gate closed while an operation was running")
	case <-time.After(20 * time.Millisecond):
	}
	gate.Exit()
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if gate.Enter() {
		t.Fatal("closed gate admitted an operation")
	}
}

func TestCancelledCloseLeavesGateOpen(t *testing.T) {
	var gate Gate
	gate.Enter()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := gate.CloseWhenIdle(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("CloseWhenIdle = %v", err)
	}
	gate.Exit()
	if !gate.Enter() {
		t.Fatal("cancelled close left the gate shut")
	}
}
