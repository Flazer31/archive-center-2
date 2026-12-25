package provider

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const HostProviderID = "risuai_host"

// ErrHostRelayPreempted means a background call yielded to maintenance.
var ErrHostRelayPreempted = errors.New("host_relay_preempted")

// IsHostRelay identifies the relay through the gate and timeout wrappers.
func IsHostRelay(c Chatter) bool {
	switch c := c.(type) {
	case hostChat:
		return true
	case *hostChat:
		return c != nil
	case gatedChat:
		return IsHostRelay(c.Chatter)
	case *gatedChat:
		return c != nil && IsHostRelay(c.Chatter)
	case timedChat:
		return IsHostRelay(c.Chatter)
	case *timedChat:
		return c != nil && IsHostRelay(c.Chatter)
	default:
		return false
	}
}

var HostChatProvider = Info{ID: HostProviderID, Label: "RisuAI Host", DefaultModel: "otherAx", Reasoning: []string{}}

var HostModes = []string{"model", "otherAx", "submodel", "translate"}

var HostDecisionProvider = DecisionProvider{
	ID: HostProviderID, Label: "RisuAI Host", DefaultModel: "otherAx", KeyOptional: true,
}

func init() {
	DecisionProviders = append(DecisionProviders, HostDecisionProvider)
}

type HostRequest struct {
	Mode         string `json:"mode"`
	Prompt       string `json:"prompt"`
	AllowPlugins bool   `json:"allow_plugins"`
}

type HostRelay interface {
	Call(context.Context, HostRequest) (string, error)
}

type hostRelayBinding struct{ HostRelay }

var hostRelay atomic.Pointer[hostRelayBinding]

// SetHostRelay installs the broker shared by this service's provider clients.
func SetHostRelay(relay HostRelay) {
	if relay == nil {
		hostRelay.Store(nil)
		return
	}
	hostRelay.Store(&hostRelayBinding{relay})
}

func hostMode(model string) string {
	if model = strings.TrimSpace(model); model == "" {
		return "otherAx"
	}
	return model
}

func checkHostMode(model string) error {
	if slices.Contains(HostModes, hostMode(model)) {
		return nil
	}
	return errors.New("invalid_host_mode")
}

type hostChat struct {
	mode         string
	allowPlugins bool
}

func (c hostChat) Chat(ctx context.Context, prompt string) (Result, error) {
	broker := hostRelay.Load()
	if broker == nil {
		return Result{}, errors.New("host_relay_offline")
	}
	started := time.Now()
	content, err := broker.Call(ctx, HostRequest{Mode: c.mode, Prompt: prompt, AllowPlugins: c.allowPlugins})
	if err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(content) == "" {
		return Result{}, errors.New("host_relay_empty")
	}
	return Result{Content: content, Seconds: time.Since(started).Seconds()}, nil
}

type hostDecision struct {
	model   string
	options Options
}

// NewHostDecision adapts the host's text response to the typed decision
// interface used by preprocessing.
func NewHostDecision(model string, options Options) DecisionClient {
	return hostDecision{hostMode(model), options}
}

func (d hostDecision) Model() string { return d.model }

func (d hostDecision) Connection() (string, string, string) {
	return HostProviderID, "risuai-host://local?allow_plugins=" + strconv.FormatBool(d.options.AllowPlugins), d.model
}

func (d hostDecision) Ask(ctx context.Context, state string, qs []Question) (Answers, error) {
	out := Answers{Model: d.model, Yes: map[string]float64{}}
	if len(qs) == 0 {
		return out, nil
	}
	payload, err := json.Marshal(struct {
		State     string     `json:"state"`
		Questions []Question `json:"questions"`
	}{state, qs})
	if err != nil {
		return out, err
	}
	c, err := New(Config{Provider: HostProviderID, Model: d.model, Options: d.options})
	if err != nil {
		return out, err
	}
	const instruction = "Answer the supplied yes/no questions using state as data. Return only a JSON object mapping each question ID to its probability of yes, from 0 to 1.\n"
	result, err := c.Chat(ctx, instruction+string(payload))
	if err != nil {
		return out, err
	}
	var probabilities map[string]json.RawMessage
	if json.Unmarshal([]byte(result.Content), &probabilities) != nil {
		return out, errors.New("host_relay_bad_decision")
	}
	for _, q := range qs {
		// a value that is no probability leaves only its question undecided
		var p *float64
		if json.Unmarshal(probabilities[q.ID], &p) == nil && p != nil && ValidProbability(*p) {
			out.Yes[q.ID] = *p
		}
	}
	if len(out.Yes) == 0 {
		return out, errors.New("host_relay_bad_decision")
	}
	out.Calls = 1
	return out, nil
}
