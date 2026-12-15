package identity

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Fields of a signed message in Castmill's device-auth format, version 1.
type Fields struct {
	Purpose string
	Origin  string
	Subject string
	KID     string
	Alg     int
	Nonce   string
	Extra   string
}

// Build is the message a device signs: UTF-8 lines in a fixed order,
// joined with "\n", without a trailing newline. Only extra may be empty,
// and no value may contain a line break.
func Build(f Fields) ([]byte, error) {
	vals := []struct{ name, v string }{
		{"purpose", f.Purpose}, {"origin", f.Origin}, {"subject", f.Subject},
		{"kid", f.KID}, {"nonce", f.Nonce}, {"extra", f.Extra},
	}
	for _, v := range vals {
		if strings.ContainsAny(v.v, "\n\r") {
			return nil, fmt.Errorf("%s contains a line break", v.name)
		}
		if v.v == "" && v.name != "extra" {
			return nil, fmt.Errorf("%s is empty", v.name)
		}
	}
	lines := []string{
		"castmill-device-auth",
		"v=1",
		"purpose=" + f.Purpose,
		"origin=" + f.Origin,
		"subject=" + f.Subject,
		"kid=" + f.KID,
		"alg=" + strconv.Itoa(f.Alg),
		"nonce=" + f.Nonce,
		"extra=" + f.Extra,
	}
	return []byte(strings.Join(lines, "\n")), nil
}

// Origin normalizes the URL of the Castmill server the device was built or
// provisioned with: lower-case scheme://host[:port], without the default
// port of the scheme, an IPv6 address in brackets, no path.
func Origin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", fmt.Errorf("origin %q: not an http or https URL", raw)
	}
	if u.User != nil || u.Opaque != "" {
		return "", fmt.Errorf("origin %q: not a server URL", raw)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", fmt.Errorf("origin %q: no host", raw)
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("origin %q: bad port", raw)
		}
		return scheme + "://" + net.JoinHostPort(host, port), nil
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host, nil
}

var errNonce = errors.New("nonce must be 32 bytes in base64url without padding")

// ValidNonce reports whether s is a nonce of Castmill's: 32 bytes in
// base64url without padding.
func ValidNonce(s string) bool {
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return err == nil && len(b) == 32
}
