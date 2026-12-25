package provider

import (
	"net/url"
	"strings"
)

// Capability is what a connection takes, for the settings screen: every text
// is ready to show, so the screen keeps no provider list of its own. It
// advises only. Nothing here changes a saved choice or refuses a call.
type Capability struct {
	Transport string `json:"transport"` // the request format ("" = unknown provider)
	// Endpoint is the address a custom URL gives, its query values and user
	// masked ("" without a custom URL, or when it cannot be read)
	Endpoint      string          `json:"endpoint"`
	EndpointGuide string          `json:"endpoint_guide"`
	Tiers         []TierInfo      `json:"tiers"` // choices besides the default
	Batch         BatchCapability `json:"batch"`
}

// TierInfo is one service tier a provider's request format carries.
type TierInfo struct {
	ID   string `json:"id"`
	Note string `json:"note"`
	// PaidStandard: choosing it is choosing the Standard price
	PaidStandard bool `json:"paid_standard"`
	// Deprecated: the provider announced its end. The choice stays, and stays
	// in use, until the user changes it.
	Deprecated bool `json:"deprecated"`
}

// BatchCapability tells whether NewBatch can serve the connection.
type BatchCapability struct {
	Supported bool   `json:"supported"`
	Format    string `json:"format"` // "openai", "claude", "gemini", or ""
	Note      string `json:"note"`
}

// tierEnds names a tier a provider announced to end ("provider/tier", with
// what to tell the user). None is known. An entry marks the tier in the
// settings and does nothing else: see TierInfo.Deprecated.
var tierEnds = map[string]string{}

func tierInfo(id string) []TierInfo {
	out := []TierInfo{}
	if !SupportsServiceTier(id) {
		return out
	}
	out = append(out,
		TierInfo{ID: "standard", Note: "일반 요금과 속도입니다.", PaidStandard: true},
		TierInfo{ID: "flex", Note: "더 느릴 수 있는 할인 등급입니다. 제공자와 모델이 지원해야 적용됩니다. 용량이 부족할 때 Standard로 다시 보낼지는 아래 설정을 따릅니다(기본 켜짐)."},
		TierInfo{ID: "priority", Note: "우선 처리 등급입니다. 일반 요금보다 비쌀 수 있습니다."})
	for i := range out {
		if note := tierEnds[id+"/"+out[i].ID]; note != "" {
			out[i].Deprecated = true
			out[i].Note = note + " 저장한 선택은 직접 바꾸기 전까지 그대로 둡니다."
		}
	}
	return out
}

const unreadableAddress = "주소를 읽지 못했습니다. http:// 또는 https://로 시작하는 주소인지 확인해 주세요."

// customEndpoint is a typed address completed as the call completes it, fit
// to show ("" when it is none, or the provider's own).
func customEndpoint(address, defaultURL string, complete func(base string) string) (endpoint string, readable bool) {
	base := trimAddress(address)
	if base == "" || base == defaultURL {
		return "", true
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return "", false
	}
	return redactAddress(complete(base)), true
}

// Describe is the capability of a chat connection (an Info.ID).
func Describe(id, model, address string) Capability {
	out := Capability{Tiers: tierInfo(id)}
	p, ok := Find(id)
	if !ok {
		return out
	}
	if id == HostProviderID {
		out.Transport = "host"
		return out
	}
	if strings.TrimSpace(model) == "" {
		model = "MODEL" // shows where the model goes
	}
	base := trimAddress(address)
	if base == "" {
		base = p.DefaultURL
	}
	if base == "" {
		base = "http://address.invalid/v1" // none typed yet: the format only
	}
	var complete func(string) string
	out.Transport, out.EndpointGuide, complete = chatTransport(Config{Provider: id, Model: model, URL: base})
	endpoint, readable := customEndpoint(address, p.DefaultURL, complete)
	out.Endpoint = endpoint
	if !readable {
		out.EndpointGuide = unreadableAddress
	}
	switch format := batchFormat(id); {
	case format == "":
	case endpoint == "" && readable:
		out.Batch = BatchCapability{Supported: true, Format: format, Note: "제공자가 Batch API를 제공합니다. 기억 생성은 아직 Batch로 보내지 않으며, 자동으로 바꾸지도 않습니다."}
	default:
		out.Batch = BatchCapability{Format: format, Note: "직접 입력한 주소의 서버가 Batch API를 지원하는지 확인되지 않았습니다."}
	}
	return out
}

// chatTransport is the request format newChat gives a connection, what the
// screen says of its address, and how it completes one.
func chatTransport(c Config) (transport, guide string, complete func(string) string) {
	const (
		chat      = "/v1까지 입력하면 뒤에 /chat/completions를 붙입니다. 전체 주소와 ? 뒤의 값은 그대로 씁니다."
		responses = "/responses로 끝나는 주소는 Responses API로 보냅니다. ? 뒤의 값은 그대로 씁니다."
		claude    = "서버 주소나 /v1까지 입력하면 /v1/messages로 보냅니다. ? 뒤의 값은 그대로 씁니다."
		gemini    = "/v1beta까지 입력하면 모델 이름과 :generateContent를 붙입니다. :streamGenerateContent 전체 주소도 쓸 수 있습니다."
		vertex    = "…/models까지 입력하면 모델 이름과 :generateContent를 붙입니다. PROJECT_ID는 서비스 계정의 프로젝트로 바뀝니다."
		ollama    = "서버 주소만 입력하면 /api/chat으로, /v1이나 /chat/completions로 끝나면 OpenAI 방식으로 보냅니다."
	)
	if c.Provider == "vertex" {
		return "vertex", vertex, func(base string) string { return vertexEndpoint(base, c.Model) }
	}
	// the constructor itself decides; the key is only asked to be present
	c.Key = "describe"
	made, err := newChat(c)
	if err != nil {
		return "", "", func(base string) string { return base }
	}
	at := func(endpoint string) func(string) string { return func(string) string { return endpoint } }
	switch m := made.(type) {
	case openAIChat:
		if c.Provider == "ollama" {
			return "chat", ollama, at(m.endpoint)
		}
		return "chat", chat, at(m.endpoint)
	case responsesChat:
		return "responses", responses, at(m.endpoint)
	case claudeChat:
		return "claude", claude, at(m.endpoint)
	case geminiChat:
		return "gemini", gemini, at(m.endpoint)
	case Ollama:
		return "ollama", ollama, at(m.endpoint())
	}
	return "", "", func(base string) string { return base }
}

// DescribeEmbedding is the capability of an embedding connection (an
// EmbedProviders ID): no tier, no batch.
func DescribeEmbedding(id, model, address string) Capability {
	out := Capability{Tiers: []TierInfo{}}
	p, ok := FindEmbed(id)
	if !ok {
		return out
	}
	if strings.TrimSpace(model) == "" {
		model = "MODEL"
	}
	out.Transport = "embedding"
	endpoint, readable := customEndpoint(address, p.DefaultURL, func(base string) string {
		switch id {
		case "gemini":
			return geminiEmbedEndpoint(base, model)
		case "vertex":
			return vertexEmbedEndpoint(base, model)
		case "voyageai":
			if Contextual(model) {
				return voyageContextEndpoint(base)
			}
			return voyageEmbedEndpoint(base)
		case "ollama":
			if !strings.HasSuffix(urlPath(base), "/embeddings") {
				return ollamaEmbedEndpoint(base)
			}
		}
		return openAIEmbedEndpoint(base)
	})
	out.Endpoint = endpoint
	if !readable {
		out.EndpointGuide = unreadableAddress
	}
	return out
}

// DescribeDecision is the capability of a decision connection (a
// DecisionProviders ID): no tier, no batch.
func DescribeDecision(id, address string) Capability {
	out := Capability{Tiers: []TierInfo{}}
	p, ok := FindDecision(id)
	if !ok {
		return out
	}
	if id == HostProviderID {
		out.Transport = "host"
		return out
	}
	out.Transport = "decision"
	endpoint, readable := customEndpoint(address, p.DefaultURL, func(base string) string { return decisionEndpoint(base, id) })
	out.Endpoint = endpoint
	if !readable {
		out.EndpointGuide = unreadableAddress
	}
	return out
}
