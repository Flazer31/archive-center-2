package main

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"archivecenter2/goservice/internal/provider"
)

func TestValidBufferPoolSize(t *testing.T) {
	for in, want := range map[string]string{"256M": "256M", "1g": "1G", " 512m ": "512M", "1024M": "1024M", "16M": "16M", "64G": "64G", "65536M": "65536M"} {
		if got, ok := validBufferPoolSize(in); !ok || got != want {
			t.Fatalf("%q: %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "0M", "064M", "256", "256K", "1.5G", "-1G", "256MB", "M", "1 G", "15M", "65G", "65537M", "999999999999999999999G", "18446744073709551615M"} {
		if got, ok := validBufferPoolSize(in); ok {
			t.Fatalf("%q accepted as %q", in, got)
		}
	}
}

func TestBufferPoolForRAM(t *testing.T) {
	const g = uint64(1) << 30
	for _, c := range []struct {
		ram     uint64
		android bool
		want    string
	}{
		{0, false, "128M"}, {1 * g, false, "64M"}, {2*g - 1, false, "64M"}, {2 * g, false, "128M"},
		{4 * g, false, "256M"}, {8 * g, false, "256M"}, {16*g - 1, false, "256M"}, {16 * g, false, "256M"}, {64 * g, false, "256M"},
		{1 * g, true, "64M"}, {3 * g, true, "128M"}, {6 * g, true, "256M"}, {12 * g, true, "256M"}, {32 * g, true, "256M"},
	} {
		if got := bufferPoolForRAM(c.ram, c.android); got != c.want {
			t.Fatalf("ram %d android %v: %s, want %s", c.ram, c.android, got, c.want)
		}
	}
}

func TestResolveMariaDBBufferPoolOrder(t *testing.T) {
	t.Setenv("PREFIX", "")
	auto := func() string { return "256M" }
	for _, c := range []struct {
		flag, env, install, want, source string
	}{
		{"1g", "512M", "128M", "1G", "-mariadb-buffer-pool"},
		{"", "512m", "128M", "512M", "AC2_MARIADB_BUFFER_POOL"},
		{"", "", "128M", "128M", "install.json mariadb_buffer_pool"},
		{"", "", "", "256M", "auto"},
		// a value that is no size is skipped for the size by RAM
		{"lots", "512M", "128M", "512M", "AC2_MARIADB_BUFFER_POOL"},
		{"lots", "invalid", "128M", "128M", "install.json mariadb_buffer_pool"},
		{"", "", "64", "256M", "auto"},
	} {
		got, source := resolveMariaDBBufferPool(c.flag, c.env, c.install, auto)
		want := c.want
		if runtime.GOOS == "android" && (want == "1G" || want == "512M") {
			want = "256M"
		}
		if got != want || source != c.source {
			t.Fatalf("%+v: %s (%s)", c, got, source)
		}
	}
}

func TestMeminfoTotal(t *testing.T) {
	if got := meminfoTotal("MemFree:  100 kB\nMemTotal:       8000000 kB\n"); got != 8000000*1024 {
		t.Fatalf("MemTotal %d", got)
	}
	if meminfoTotal("nothing") != 0 || meminfoTotal("MemTotal: x kB") != 0 {
		t.Fatal("unreadable meminfo read as RAM")
	}
}

// When the request's time ran out during the observation or session step,
// no embedding is asked and the warning says so (not an embedding failure).
func TestAskQueryObserveTimeout(t *testing.T) {
	calls := 0
	vectors := func(ctx context.Context, _ *provider.Embedder, input, recent string) ([]float32, []float32, error, error) {
		calls++
		if ctx.Err() != nil {
			return nil, nil, ctx.Err(), nil
		}
		return []float32{1}, []float32{2}, nil, nil
	}
	q := &provider.Embedder{}
	done, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	cancel()
	if a := askQuery(done, q, "입력", "", vectors); a.warning != "observe_timeout" || a.called || a.err != nil || calls != 0 {
		t.Fatalf("expired: %+v calls %d", a, calls)
	}
	// the other reasons keep their warnings and order
	if a := askQuery(done, nil, "입력", "", vectors); a.warning != "query_vector_off" || calls != 0 {
		t.Fatalf("no embedder: %+v", a)
	}
	if a := askQuery(done, q, "  ", "", vectors); a.warning != "no_input_text" || calls != 0 {
		t.Fatalf("no input: %+v", a)
	}
	live := context.Background()
	if a := askQuery(live, q, "입력", "앞 턴", vectors); a.warning != "" || !a.called || len(a.vector) != 1 || len(a.recent) != 1 || calls != 1 {
		t.Fatalf("live: %+v calls %d", a, calls)
	}
	canceled, stop := context.WithCancel(context.Background())
	stop()
	if a := askQuery(canceled, q, "input", "", vectors); a.warning != "query_vector_failed" || !a.called || !errors.Is(a.err, context.Canceled) || calls != 2 {
		t.Fatalf("canceled: %+v calls %d", a, calls)
	}

	failing := func(context.Context, *provider.Embedder, string, string) ([]float32, []float32, error, error) {
		return nil, nil, errors.New("401"), nil
	}
	if a := askQuery(live, q, "입력", "", failing); a.warning != "query_vector_failed" || a.err == nil {
		t.Fatalf("failed: %+v", a)
	}
	recentFailing := func(context.Context, *provider.Embedder, string, string) ([]float32, []float32, error, error) {
		return []float32{1}, nil, nil, errors.New("recent")
	}
	if a := askQuery(live, q, "입력", "앞 턴", recentFailing); a.warning != "recent_query_vector_failed" || !a.called || a.recentErr == nil {
		t.Fatalf("recent failed: %+v", a)
	}
}

func TestResolveMariaDBBufferPoolAndroidCap(t *testing.T) {
	t.Setenv("PREFIX", "/data/data/com.termux/files/usr")
	for _, c := range []struct{ flag, env, install, want string }{
		{"1G", "", "", "256M"}, {"", "512M", "", "256M"}, {"", "", "64G", "256M"},
		{"256M", "", "", "256M"}, {"128M", "", "", "128M"},
	} {
		got, _ := resolveMariaDBBufferPool(c.flag, c.env, c.install, func() string { return "128M" })
		if got != c.want {
			t.Fatalf("%+v: %s", c, got)
		}
	}
}
