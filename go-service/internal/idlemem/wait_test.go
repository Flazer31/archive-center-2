package idlemem

import (
	"errors"
	"testing"
	"time"
)

// countTrims replaces Trim; every call is sent to the returned channel.
func countTrims(t *testing.T, delay time.Duration) <-chan struct{} {
	t.Helper()
	calls := make(chan struct{}, 16)
	oldTrim, oldDelay := trim, settleDelay
	trim, settleDelay = func() { calls <- struct{}{} }, delay
	t.Cleanup(func() { trim, settleDelay = oldTrim, oldDelay })
	return calls
}

type waitResult struct {
	ended Ended
	err   error
}

func TestWaitTrimsOnceMoreAfterTheChildSettled(t *testing.T) {
	const delay = 50 * time.Millisecond
	calls := countTrims(t, delay)
	child, result := make(chan error, 1), make(chan waitResult, 1)
	start := time.Now()
	go func() {
		ended, err := Wait(make(chan struct{}), child, nil)
		result <- waitResult{ended, err}
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-calls:
		case <-time.After(10 * time.Second):
			t.Fatalf("trim %d did not run", i+1)
		}
	}
	if elapsed := time.Since(start); elapsed < delay {
		t.Fatalf("the second trim ran after %v", elapsed)
	}
	select {
	case <-calls:
		t.Fatal("a third trim ran")
	case got := <-result:
		t.Fatalf("the wait ended by itself: %+v", got)
	case <-time.After(6 * delay):
	}
	exit := errors.New("exit")
	child <- exit
	select {
	case got := <-result:
		if got.ended != ChildEnded || got.err != exit {
			t.Fatalf("result %+v", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the child's exit was not seen after the second trim")
	}
}

func TestWaitEndsWithoutWaitingForTheSecondTrim(t *testing.T) {
	exit := errors.New("exit")
	for name, want := range map[string]waitResult{
		"stop": {Stopped, nil}, "child": {ChildEnded, exit}, "database": {DatabaseEnded, exit},
	} {
		t.Run(name, func(t *testing.T) {
			calls := countTrims(t, time.Hour)
			stop, child, database := make(chan struct{}), make(chan error, 1), make(chan error, 1)
			result := make(chan waitResult, 1)
			go func() {
				ended, err := Wait(stop, child, database)
				result <- waitResult{ended, err}
			}()
			<-calls // the wait has begun
			switch name {
			case "stop":
				close(stop)
			case "child":
				child <- exit
			case "database":
				database <- exit
			}
			select {
			case got := <-result:
				if got != want {
					t.Fatalf("got %+v, want %+v", got, want)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the wait went on")
			}
			if len(calls) != 0 {
				t.Fatal("the second trim ran")
			}
		})
	}
}
