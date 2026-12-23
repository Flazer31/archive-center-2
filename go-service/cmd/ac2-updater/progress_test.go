package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReadinessProgressAllowsLongWorkButBoundsStall(t *testing.T) {
	for _, mode := range []string{"progressing", "repeated_heartbeat", "process_death", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			const stall = 250 * time.Millisecond
			var ready atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/version" {
					fmt.Fprint(w, `{"machine_version":"2.0.0"}`)
					return
				}
				if ready.Load() {
					fmt.Fprint(w, `{"status":"ready"}`)
				} else {
					fmt.Fprint(w, `{"status":"initializing"}`)
				}
			}))
			defer server.Close()
			u, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			data := t.TempDir()
			writeLauncherFixture(t, filepath.Join(data, "token.txt"), "test")
			args := []string{"-port", u.Port(), "-listen", "127.0.0.1", "-managed"}
			progress := newReadinessProgress()
			done := make(chan error, 1)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			finished := make(chan struct{})
			defer close(finished)
			go func() {
				ticker := time.NewTicker(70 * time.Millisecond)
				defer ticker.Stop()
				for n := 1; ; n++ {
					select {
					case <-finished:
						return
					case <-ticker.C:
					}
					switch mode {
					case "progressing":
						progress.record([]byte(fmt.Sprintf("AC2_PROGRESS migration %d", n)))
						if n == 8 {
							ready.Store(true)
							return
						}
					case "repeated_heartbeat":
						progress.record([]byte("AC2_PROGRESS migration 1"))
						progress.record([]byte("still working"))
					case "process_death":
						done <- fmt.Errorf("child died")
						return
					case "cancelled":
						cancel()
						return
					}
				}
			}()
			begin := time.Now()
			err = waitReadyWithStall(ctx, data, args, "2.0.0", done, stall, progress)
			if mode == "progressing" {
				if err != nil || time.Since(begin) <= stall {
					t.Fatalf("long work: %v elapsed=%s", err, time.Since(begin))
				}
			} else if err == nil {
				t.Fatal("non-progressing backend accepted")
			} else if mode == "repeated_heartbeat" && !strings.Contains(err.Error(), "stalled") {
				t.Fatalf("heartbeat extended until external timeout: %v", err)
			} else if mode == "process_death" && !strings.Contains(err.Error(), "exited") {
				t.Fatalf("child death reason: %v", err)
			}
		})
	}
}

func TestProgressOnlyAdvancesOnStageOrCounter(t *testing.T) {
	p := newReadinessProgress()
	for _, line := range []string{"[1/5] start", "[1/5] start", "[1/5] 1.0 MB", "[1/5] 1.0 MB", "[1/5] 2.0 MB", "[4/5] DB init", "[4/5] DB init", "AC2_PROGRESS migration 1", "AC2_PROGRESS migration 1", "AC2_PROGRESS migration 2"} {
		p.record([]byte(line))
	}
	if got := p.sequence(); got != 6 {
		t.Fatalf("progress count=%d", got)
	}
}
