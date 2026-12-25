package provider

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// trimAddress drops the spaces around an address and its trailing slashes;
// with a query the slashes may belong to a value and stay.
func trimAddress(address string) string {
	address = strings.TrimSpace(address)
	if strings.ContainsAny(address, "?#") {
		return address
	}
	return strings.TrimRight(address, "/")
}

// editPath changes only an address's path (given without a trailing slash);
// the scheme, host, a proxy's path prefix and the query stay as typed. An
// address that is no URL is completed as plain text, and the call reports it.
func editPath(address string, edit func(path string) string) string {
	u, err := url.Parse(address)
	if err != nil || u.Opaque != "" {
		return edit(strings.TrimRight(address, "/"))
	}
	p := edit(strings.TrimRight(u.EscapedPath(), "/"))
	plain, err := url.PathUnescape(p)
	if err != nil {
		plain = p
	}
	u.Path, u.RawPath = plain, p
	return u.String()
}

// appendPath adds suffix to an address's path.
func appendPath(address, suffix string) string {
	return editPath(address, func(p string) string { return p + suffix })
}

// comparableAddress writes an address so that two ways to type the same one
// are equal: the scheme and host in lower case, no default port, no slash at
// the path's end, no fragment (it is never sent).
func comparableAddress(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return strings.TrimRight(address, "/")
	}
	u.Host = strings.ToLower(u.Host) // Parse gives the scheme in lower case
	switch u.Scheme {
	case "https":
		u.Host = strings.TrimSuffix(u.Host, ":443")
	case "http":
		u.Host = strings.TrimSuffix(u.Host, ":80")
	}
	u.Fragment, u.RawFragment = "", ""
	return appendPath(u.String(), "")
}

// redactAddress is an address fit to show: without its user and password,
// every query value masked (a custom address can carry a key there). One
// with neither is returned as it is.
func redactAddress(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		if strings.Contains(address, "@") {
			return "***"
		}
		head, _, found := strings.Cut(address, "?")
		if found {
			head += "?***"
		}
		return head
	}
	if u.User == nil && u.RawQuery == "" {
		return address
	}
	u.User = nil
	if u.RawQuery != "" {
		parts := strings.Split(u.RawQuery, "&")
		for i, part := range parts {
			name, _, pair := strings.Cut(part, "=")
			switch {
			case pair:
				parts[i] = name + "=***"
			case part != "":
				parts[i] = "***" // a value alone
			}
		}
		u.RawQuery = strings.Join(parts, "&")
	}
	return u.String()
}

var (
	// a query value under such a name is a credential, however short
	secretQuery = regexp.MustCompile(`(?i)key|token|secret|sig|auth|pass|pwd|cred|code`)
	// settings an error may be about (a version not supported): never masked
	ordinaryQuery = regexp.MustCompile(`(?i)^(alt|(api[-_]?)?version|region|location|model|deployment|beta)$`)
)

// urlSecrets are the credentials an address carries, for scrub: a server can
// show the address it was called at in its answer. They are the password (a
// user alone is one too), the login the client makes of both, and the query
// values, each in the forms it can come back in. A password under 6 bytes, and
// such a value not named as a key, is masked only in its place in the address,
// or any text with that letter or number in it would be lost.
func urlSecrets(address string) []string {
	u, err := url.Parse(address)
	if err != nil {
		return nil // no call is made to it
	}
	var out []string
	if u.User != nil {
		user, typed := u.User.Username(), u.User.String()
		password, _ := u.User.Password()
		out = append(out, slashed(base64.StdEncoding.EncodeToString([]byte(user+":"+password)))...)
		secret, login := password, user+":"+password
		if password == "" {
			secret, login = user, user
		}
		switch {
		case secret == "":
		case len(secret) < 6:
			out = append(append(out, typed+"@"), plainForms(login+"@")...)
		default:
			if password != "" {
				_, typed, _ = strings.Cut(typed, ":")
			}
			out = append(append(out, typed), plainForms(secret)...)
		}
	}
	for _, part := range strings.Split(u.RawQuery, "&") {
		name, value, pair := strings.Cut(part, "=")
		if !pair {
			name, value = "", part // a value alone
		}
		switch {
		case value == "" || ordinaryQuery.MatchString(name):
		case len(value) < 6 && !secretQuery.MatchString(name):
			out = append(out, slashed("?"+part, "&"+part)...)
		default:
			out = append(out, slashed(value)...)
			if plain, err := url.QueryUnescape(value); err == nil {
				out = append(out, plainForms(plain)...)
			}
			if plain, err := url.PathUnescape(value); err == nil { // a + is a +
				out = append(out, plainForms(plain)...)
			}
		}
	}
	return out
}

// plainForms are a decoded value as it is, encoded for an address, and as
// JSON writes it, with <, > and & escaped (as Go does) and without, and with
// / escaped (as PHP does) and without.
func plainForms(plain string) []string {
	out := []string{plain, url.QueryEscape(plain), url.PathEscape(plain)}
	if quoted, err := json.Marshal(plain); err == nil {
		out = append(out, string(quoted[1:len(quoted)-1]))
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(plain); err == nil {
		quoted := strings.TrimSuffix(b.String(), "\n")
		out = append(out, quoted[1:len(quoted)-1])
	}
	return slashed(out...)
}

// slashed are the forms, and those with a / also as JSON may write it: \/.
func slashed(forms ...string) []string {
	for _, s := range forms {
		if strings.Contains(s, "/") {
			forms = append(forms, strings.ReplaceAll(s, "/", `\/`))
		}
	}
	return forms
}

// requestError is a failed request's error without the credentials it
// carried: the secrets, and what the address itself holds.
func requestError(err error, secrets ...string) error {
	text := err.Error()
	var failed *url.Error
	if errors.As(err, &failed) && failed.URL != "" {
		text = strings.ReplaceAll(text, failed.URL, redactAddress(failed.URL))
	}
	return errors.New(scrub(text, secrets...))
}

// readNote is what an error says of an answer that stopped while it was read
// ("" when it was read whole).
func readNote(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	return " (answer read stopped: " + truncate(scrub(err.Error(), secrets...), 300) + ")"
}
