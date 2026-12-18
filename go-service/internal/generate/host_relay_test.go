package generate

import (
	"context"
	"errors"
	"testing"
	"time"

	"archivecenter2/goservice/internal/provider"
)

func TestMaintainPreemptsHostAroundAdmission(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "gate already held"
		if late {
			name = "maintenance already waiting"
		}
		t.Run(name, func(t *testing.T) {
			timeout := int64(60000)
			chat, err := provider.New(provider.Config{Provider: provider.HostProviderID, Options: provider.Options{TimeoutMS: &timeout}})
			if err != nil {
				t.Fatal(err)
			}
			gate := provider.NewLLMGate()
			release, err := gate.Acquire(t.Context(), provider.PriorityInteractive)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			chat = provider.WrapChat(chat, gate, provider.PriorityBackground)
			w := NewWorker(nil, chat, "otherAx", time.Minute)
			w.workMu.RLock()
			var ctx context.Context
			var cancel context.CancelFunc
			if !late {
				ctx, cancel = w.criticContext(t.Context(), "chat:host", chat)
			}
			finished := make(chan error, 1)
			go func() { finished <- w.Maintain(func() error { return nil }) }()
			if late {
				if !waitFor(t, func() bool {
					w.mu.Lock()
					defer w.mu.Unlock()
					return w.maintenance != 0
				}) {
					w.workMu.RUnlock()
					return
				}
				ctx, cancel = w.criticContext(t.Context(), "chat:host", chat)
			}
			called := make(chan error, 1)
			go func() {
				_, err := (timedProvider{chat, time.Minute}).Chat(ctx, "synthetic prompt")
				cancel()
				w.workMu.RUnlock()
				called <- err
			}()
			select {
			case err := <-called:
				if !errors.Is(err, provider.ErrHostRelayPreempted) {
					t.Fatalf("call returned %v", err)
				}
			case <-time.After(200 * time.Millisecond):
				t.Fatal("background call waited for the interactive gate")
			}
			select {
			case err := <-finished:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(200 * time.Millisecond):
				t.Fatal("maintenance did not acquire the write lock")
			}
		})
	}
}
