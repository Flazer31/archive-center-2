package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// The backend stops what uses the DB before the DB, whatever ends it.
func TestM123StopOrder(t *testing.T) {
	var steps []string
	step := func(name string) func(context.Context) error {
		return func(ctx context.Context) error {
			if _, bounded := ctx.Deadline(); !bounded || ctx.Err() != nil {
				t.Errorf("%s: no time of its own to stop in", name)
			}
			steps = append(steps, name)
			return nil
		}
	}
	parts := backendParts{http: step("http"), worker: step("worker"), upkeep: step("upkeep"),
		db: func() error { steps = append(steps, "db"); return nil }}
	stopBackend(parts, signalStopBounds, func(format string, args ...any) { t.Errorf(format, args...) })
	if !slices.Equal(steps, []string{"http", "worker", "upkeep", "db"}) {
		t.Fatalf("order %v", steps)
	}
	// without a DB only the HTTP part runs
	steps = nil
	stopBackend(backendParts{http: step("http")}, signalStopBounds, t.Logf)
	if !slices.Equal(steps, []string{"http"}) {
		t.Fatalf("without a DB: %v", steps)
	}
}

// A part that fails or does not end in its time is logged and does not keep
// the ones after it from stopping, nor the backend from ending.
func TestM123StopGoesOnAfterAPartThatDoesNotEnd(t *testing.T) {
	stuck := make(chan struct{})
	defer close(stuck)
	var steps, logged []string
	dbAsked := make(chan struct{})
	parts := backendParts{
		http: func(context.Context) error { steps = append(steps, "http"); return errors.New("broken") },
		worker: func(ctx context.Context) error {
			steps = append(steps, "worker")
			<-ctx.Done()
			return ctx.Err()
		},
		upkeep: func(context.Context) error { steps = append(steps, "upkeep"); return nil },
		db:     func() error { close(dbAsked); <-stuck; return nil },
	}
	short := 20 * time.Millisecond
	stopBackend(parts, stopBounds{http: short, worker: short, upkeep: short, db: short}, func(format string, args ...any) {
		logged = append(logged, fmt.Sprintf(format, args...))
	})
	select {
	case <-dbAsked:
	case <-time.After(10 * time.Second):
		t.Fatal("the DB was not asked to close")
	}
	if !slices.Equal(steps, []string{"http", "worker", "upkeep"}) {
		t.Fatalf("order %v", steps)
	}
	if len(logged) != 3 || !strings.Contains(logged[0], "HTTP: broken") || !strings.Contains(logged[1], "memory generation") || !strings.Contains(logged[2], "DB") {
		t.Fatalf("logged %q", logged)
	}
}

// A signal's stop ends before a launcher gives up waiting; an update keeps
// the time its HTTP answer had.
func TestM123StopBounds(t *testing.T) {
	if total := signalStopBounds.total(); total >= managedStopGrace {
		t.Fatalf("a signal's stop may take %v, the launcher waits %v", total, managedStopGrace)
	}
	if updateStopBounds.http != 15*time.Second {
		t.Fatalf("an update's HTTP bound is %v", updateStopBounds.http)
	}
}

// m123Server serves one request that waits and has come in when it returns;
// the request is answered once release closes. The channel receives the
// client's outcome.
func m123Server(t *testing.T, release <-chan struct{}) (*http.Server, <-chan error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	entered, got := make(chan struct{}), make(chan error, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		io.WriteString(w, "answered")
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	go func() {
		resp, err := client.Get("http://" + ln.Addr().String() + "/")
		if err != nil {
			got <- err
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err == nil && string(b) != "answered" {
			err = fmt.Errorf("answer %q", b)
		}
		got <- err
	}()
	select {
	case <-entered:
	case err := <-got:
		t.Fatalf("the request ended early: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the request did not come in")
	}
	return srv, got
}

// A request going on when the servers stop is answered; one that goes on
// past the time given is cut off.
func TestM123StopHTTP(t *testing.T) {
	t.Run("answered", func(t *testing.T) {
		release := make(chan struct{})
		srv, got := m123Server(t, release)
		srv.RegisterOnShutdown(func() { close(release) }) // the stop has begun
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := stopHTTP(ctx, []*http.Server{srv}); err != nil {
			t.Fatal(err)
		}
		if err := <-got; err != nil {
			t.Fatalf("the request going on was not answered: %v", err)
		}
	})
	t.Run("cut off", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		srv, got := m123Server(t, release)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if err := stopHTTP(ctx, []*http.Server{srv}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("stop with a request going on: %v", err)
		}
		select {
		case err := <-got:
			if err == nil {
				t.Fatal("the request was answered")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the connection was not closed")
		}
	})
}
