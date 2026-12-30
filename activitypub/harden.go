package activitypub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/util"
)

var hiddenServiceHost = regexp.MustCompile(`\.(onion|loki|i2p)$`)

func validateOutboundAPRequest(req *http.Request) error {
	if req == nil {
		return errors.New("missing request")
	}

	return validateOutboundAPURL(req.URL)
}

func validateOutboundAPURL(u *url.URL) error {
	if config.APAllowPrivate {
		return nil
	}

	if u == nil {
		return errors.New("missing request URL")
	}

	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("unsupported ActivityPub URL scheme")
	}

	host := u.Hostname()
	if host == "" {
		return errors.New("missing ActivityPub URL host")
	}

	host = strings.ToLower(host)

	if hiddenServiceHost.MatchString(host) {
		return nil
	}

	if isBlockedAPHostname(host) {
		return errors.New("blocked private ActivityPub destination")
	}

	if ip := net.ParseIP(host); ip != nil && isBlockedAPDialIP(ip) {
		return errors.New("blocked private ActivityPub destination")
	}

	return nil
}

func dialValidatedAPContext(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 30 * time.Second}

	if config.APAllowPrivate {
		return dialer.DialContext(ctx, network, address)
	}

	if host, _, err := net.SplitHostPort(address); err == nil {
		if ip := net.ParseIP(dialHostOnly(host)); ip != nil && isBlockedAPDialIP(ip) {
			return nil, errors.New("blocked private ActivityPub destination")
		}
	}

	dialer.Control = func(controlNetwork, controlAddress string, c syscall.RawConn) error {
		host, _, err := net.SplitHostPort(controlAddress)
		if err != nil {
			return util.MakeError(err, "dialValidatedAPContext.Control")
		}

		ip := net.ParseIP(dialHostOnly(host))
		if ip != nil && isBlockedAPDialIP(ip) {
			return errors.New("blocked private ActivityPub destination")
		}

		return nil
	}

	return dialer.DialContext(ctx, network, address)
}

func dialHostOnly(host string) string {
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if i := strings.Index(host, "%"); i >= 0 {
		host = host[:i]
	}

	return host
}

func isBlockedAPHostname(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))

	return host == "localhost" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".localdomain")
}

func isBlockedAPDialIP(ip net.IP) bool {
	if ip == nil {
		return true
	}

	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}

	return ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast()
}

func readHardenedAPBody(resp *http.Response) ([]byte, error) {
	if resp == nil || resp.Body == nil {
		return nil, errors.New("missing response body")
	}

	limit := config.APMaxFetchBytes
	if limit <= 0 {
		limit = 2 << 20
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, util.MakeError(err, "readHardenedAPBody")
	}

	if int64(len(body)) > limit {
		return nil, errors.New("ActivityPub response exceeds maximum size")
	}

	return body, nil
}

func verifyHardenedAPResponse(resp *http.Response) error {
	if resp == nil {
		return errors.New("missing response")
	}

	if resp.StatusCode != http.StatusOK {
		return errors.New("unexpected ActivityPub status " + resp.Status)
	}

	return verifyHardenedAPContentType(resp)
}

func verifyHardenedAPContentType(resp *http.Response) error {
	ct := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if ct == "" {
		return nil
	}

	ct = strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))

	switch ct {
	case "application/activity+json", "application/ld+json", "application/json", "application/jrd+json", "application/xrd+xml":
		return nil
	default:
		return errors.New("unexpected ActivityPub content-type " + ct)
	}
}

func verifyFetchedAPID(body []byte, requested string) error {
	var doc struct {
		Id string `json:"id"`
	}

	if err := json.Unmarshal(body, &doc); err != nil {
		return nil
	}

	if doc.Id == "" || requested == "" {
		return nil
	}

	got := normalizeAPIRI(doc.Id)
	want := normalizeAPIRI(requested)

	if got == want {
		return nil
	}

	if sameLocalAPIRIHost(got, want) {
		return nil
	}

	return errors.New("fetched ActivityPub document id does not match the requested URL")
}

func normalizeAPIRI(value string) string {
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil {
		return strings.TrimRight(strings.TrimSpace(value), "/")
	}

	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.RawQuery = ""
	u.Fragment = ""

	return strings.TrimRight(u.String(), "/")
}

func sameLocalAPIRIHost(got string, want string) bool {
	gotHost := normalizedAPIRIHost(got)
	wantHost := normalizedAPIRIHost(want)

	if gotHost == "" || wantHost == "" {
		return false
	}

	return gotHost == wantHost
}

func normalizedAPIRIHost(value string) string {
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || u.Host == "" {
		return ""
	}

	host := strings.ToLower(u.Hostname())

	if host == "127.0.0.1" || host == "localhost" || host == "::1" || strings.HasPrefix(host, "127.") {
		return "local"
	}

	return host
}

func hardenedAPClient(req *http.Request, resign func(*http.Request) error) *http.Client {
	client := &http.Client{Timeout: 60 * time.Second}

	// The nodeinfo probe tries https before http. A plaintext (or hidden
	// service) peer keeps the TCP connection open on an inbound TLS
	// ClientHello without ever answering a ServerHello, so the handshake
	// would otherwise hang until the full client timeout and stall first
	// contact (and, in tests, the whole delivery). Fail the handshake fast
	// so the https->http fallback is prompt.
	const tlsHandshakeTimeout = 5 * time.Second

	if util.GetPathProxyType(req.URL.Host) == "tor" {
		if torURL, err := url.Parse(config.TorProxy); err == nil {
			client.Transport = &http.Transport{Proxy: http.ProxyURL(torURL), TLSHandshakeTimeout: tlsHandshakeTimeout}
		}
	} else {
		client.Transport = &http.Transport{DialContext: dialValidatedAPContext, TLSHandshakeTimeout: tlsHandshakeTimeout}
	}

	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many ActivityPub redirects")
		}

		if next.Host == "" {
			next.Host = next.URL.Host
		}

		if err := validateOutboundAPRequest(next); err != nil {
			return err
		}

		if resign != nil {
			return resign(next)
		}

		return nil
	}

	return client
}
