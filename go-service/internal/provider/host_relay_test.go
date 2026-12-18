package provider

import (
	"context"
	"errors"
	"testing"
)

type hostRelayFake func(context.Context, HostRequest) (string, error)

func (f hostRelayFake) Call(ctx context.Context, r HostRequest) (string, error) { return f(ctx, r) }

func TestIsHostRelayWrappers(t *testing.T) {
	host := hostChat{}
	for _, c := range []Chatter{
		host, &host,
		timedChat{Chatter: host}, gatedChat{Chatter: host},
		gatedChat{Chatter: timedChat{Chatter: host}},
		&gatedChat{Chatter: &timedChat{Chatter: &host}},
	} {
		if !IsHostRelay(c) {
			t.Errorf("missed Host relay in %T", c)
		}
	}
	for _, c := range []Chatter{&gatedChat{Chatter: &timedChat{}}, (*hostChat)(nil), (*timedChat)(nil), (*gatedChat)(nil)} {
		if IsHostRelay(c) {
			t.Errorf("classified %T as a Host relay", c)
		}
	}
}

func TestHostRelayProvider(t *testing.T) {
	t.Cleanup(func() { SetHostRelay(nil) })
	var got HostRequest
	SetHostRelay(hostRelayFake(func(_ context.Context, req HostRequest) (string, error) {
		got = req
		return "fixture answer", nil
	}))
	c, err := New(Config{Provider: HostProviderID, Options: Options{ServiceTier: "flex"}, URL: "https://no-network.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := c.Chat(context.Background(), "fixture prompt")
	if err != nil || r.Content != "fixture answer" || got != (HostRequest{Mode: "otherAx", Prompt: "fixture prompt"}) {
		t.Fatalf("result=%+v err=%v relay input=%+v", r, err, got)
	}
	c, err = New(Config{Provider: HostProviderID, Model: "translate", Options: Options{AllowPlugins: true}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Chat(context.Background(), "translate"); err != nil || !got.AllowPlugins || got.Mode != "translate" {
		t.Fatalf("explicit mode/allow_plugins: %+v %v", got, err)
	}
	if _, err := New(Config{Provider: HostProviderID, Model: "unknown"}); err == nil {
		t.Fatal("accepted unknown mode")
	}
	SetHostRelay(nil)
	if _, err := c.Chat(context.Background(), "offline"); err == nil || err.Error() != "host_relay_offline" {
		t.Fatalf("missing broker: %v", err)
	}
}

func TestHostRelayDecision(t *testing.T) {
	t.Cleanup(func() { SetHostRelay(nil) })
	SetHostRelay(hostRelayFake(func(_ context.Context, req HostRequest) (string, error) {
		if req.Mode != "submodel" || req.AllowPlugins {
			t.Errorf("unexpected decision host request %+v", req)
		}
		return `{"a":0.5,"b":0,"unasked":1}`, nil
	}))
	d := NewHostDecision("submodel", Options{})
	r, err := d.Ask(context.Background(), "state", []Question{{ID: "a"}, {ID: "b"}})
	if err != nil || r.Calls != 1 || len(r.Yes) != 2 || r.Yes["a"] != .5 {
		t.Fatalf("decision %+v %v", r, err)
	}
	if _, err := d.Ask(context.Background(), "state", []Question{{ID: "missing"}}); err == nil {
		t.Fatal("accepted missing probability")
	}
	SetHostRelay(hostRelayFake(func(_ context.Context, _ HostRequest) (string, error) { return "", context.Canceled }))
	if _, err := d.Ask(context.Background(), "state", []Question{{ID: "a"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("relay errors were hidden: %v", err)
	}
}
