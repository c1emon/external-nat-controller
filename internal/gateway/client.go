package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const Root = "/api/external_nat/v1/"

var (
	ErrConfig    = errors.New("invalid gateway binding")
	ErrBlocked   = errors.New("gateway operation blocked")
	ErrTransport = errors.New("gateway transport failed")
	dnsLabel     = regexp.MustCompile("^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$")
)

// Binding is resolved independently from gateway settings and credential annotations.
type Binding struct {
	Provider, Host, TLSServerName, CARef string
	Port                                 uint16
}
type Config struct {
	Binding
	Metrics                   *Metrics
	SourceIP                  string
	CAPEM                     []byte
	ReadTimeout, WriteTimeout time.Duration
}
type Credentials struct {
	Binding
	Type, Username, Password string
}

func dns(s string) bool {
	if len(s) > 253 {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}
func (b Binding) normalized() (Binding, error) {
	if b.Provider != "OPNsense" {
		return b, ErrConfig
	}
	if a, err := netip.ParseAddr(b.Host); err == nil {
		if a.Zone() != "" || a.Is4In6() {
			return b, ErrConfig
		}
		b.Host = a.String()
	} else {
		b.Host = strings.TrimSuffix(strings.ToLower(b.Host), ".")
		if !dns(b.Host) {
			return b, ErrConfig
		}
	}
	if b.TLSServerName != "" {
		b.TLSServerName = strings.TrimSuffix(strings.ToLower(b.TLSServerName), ".")
		if _, err := netip.ParseAddr(b.TLSServerName); err == nil || !dns(b.TLSServerName) {
			return b, ErrConfig
		}
	}
	return b, nil
}
func roots(ref string, data []byte) (*x509.CertPool, error) {
	if ref == "@system" && len(data) == 0 {
		return nil, nil
	}
	if !dns(ref) || len(bytes.TrimSpace(data)) == 0 {
		return nil, ErrConfig
	}
	pool := x509.NewCertPool()
	for data = bytes.TrimSpace(data); len(data) > 0; data = bytes.TrimSpace(data) {
		const start = "-----BEGIN CERTIFICATE-----"
		if !bytes.HasPrefix(data, []byte(start)) {
			return nil, ErrConfig
		}
		block, rest := pem.Decode(data)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 || bytes.Count(data[:len(data)-len(rest)], []byte("-----BEGIN")) != 1 {
			return nil, ErrConfig
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !cert.IsCA {
			return nil, ErrConfig
		}
		pool.AddCert(cert)
		data = rest
	}
	return pool, nil
}

type Backoff struct{ All, Write time.Time }
type Client struct {
	BeforeSend               func(context.Context) bool
	metrics                  *Metrics
	mu                       sync.Mutex
	http                     *http.Client
	base, username, password string
	read, write              time.Duration
	now                      func() time.Time
	backoff                  Backoff
	compatibility            string
	versionKnown             bool
	readOK, writeOK          bool
	limits                   Limits
}

func New(cfg Config, cred Credentials) (*Client, error) {
	if cfg.Port == 0 {
		cfg.Port = 443
	}
	if cfg.CARef == "" {
		cfg.CARef = "@system"
	} else if cfg.CARef == "@system" {
		return nil, ErrConfig
	}
	b, err := cfg.Binding.normalized()
	auth, e := cred.Binding.normalized()
	if err != nil || e != nil || b != auth || cred.Type != "kubernetes.io/basic-auth" || !textOK(cred.Username) || strings.Contains(cred.Username, ":") || !textOK(cred.Password) {
		return nil, ErrConfig
	}
	pool, err := roots(b.CARef, cfg.CAPEM)
	if err != nil {
		return nil, err
	}
	dial := &net.Dialer{}
	if cfg.SourceIP != "" {
		a, err := netip.ParseAddr(cfg.SourceIP)
		if err != nil || a.IsUnspecified() || a.Zone() != "" || a.Is4In6() {
			return nil, ErrConfig
		}
		dial.LocalAddr = &net.TCPAddr{IP: a.AsSlice()}
	}
	if cfg.ReadTimeout < 0 || cfg.WriteTimeout < 0 {
		return nil, ErrConfig
	}
	if cfg.ReadTimeout == 0 {
		cfg.ReadTimeout = 10 * time.Second
	}
	if cfg.WriteTimeout == 0 {
		cfg.WriteTimeout = 30 * time.Second
	}
	tr := &http.Transport{DialContext: dial.DialContext, TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: b.TLSServerName, MinVersion: tls.VersionTLS12}, IdleConnTimeout: 90 * time.Second}
	return &Client{metrics: cfg.Metrics, http: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		base: "https://" + net.JoinHostPort(b.Host, strconv.Itoa(int(b.Port))) + Root, username: cred.Username, password: cred.Password, read: cfg.ReadTimeout, write: cfg.WriteTimeout, now: time.Now}, nil
}

func (c *Client) Close()             { c.http.CloseIdleConnections() }
func (c *Client) Backoff() Backoff   { c.mu.Lock(); defer c.mu.Unlock(); return c.backoff }
func (c *Client) Restrict(b Backoff) { c.mu.Lock(); defer c.mu.Unlock(); c.restrict(b) }
func (c *Client) restrict(b Backoff) {
	if b.Write.After(c.backoff.Write) {
		c.backoff.Write = b.Write
	}
	if b.All.After(c.backoff.All) {
		c.backoff.All = b.All
	}
}

type HTTPError struct {
	Status   int
	Code     string
	Retry    Backoff
	Revision *string
}

func (e *HTTPError) Error() string { return "gateway HTTP " + strconv.Itoa(e.Status) }

func retryTime(s string, now time.Time) time.Time {
	if t, err := http.ParseTime(s); err == nil {
		return t
	}
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return time.Time{}
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || n > uint64((1<<63-1)/time.Second) {
		return time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	}
	return now.Add(time.Duration(n) * time.Second)
}
func (h Header) valid() bool {
	return h.APIVersion == "v1" && (h.Revision == nil || ValidVersion(*h.Revision))
}

func (c *Client) failure(resp *http.Response, data []byte) error {
	e := &HTTPError{Status: resp.StatusCode}
	var f Failure
	writeOnly := false
	if Decode(data, &f, false) == nil && f.Header.valid() && textOK(f.Error.Code) {
		e.Code = f.Error.Code
		e.Revision = f.Revision
		writeOnly = f.Error.RetryScope == "Write"
	}
	if e.Status == 401 || e.Status == 403 && e.Code != "LocalDenied" {
		c.compatibility = ""
	}
	until := retryTime(resp.Header.Get("Retry-After"), c.now())
	if writeOnly {
		e.Retry.Write = until
	} else {
		e.Retry.All = until
	}
	c.restrict(e.Retry)
	return e
}

// call serializes permission checks with capability refresh and backoff updates.
// The caller owns durable restrictions and reconciliation after uncertain writes.
func (c *Client) call(ctx context.Context, path string, in any, count int, pureDelete bool, decode func([]byte) error) (result error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	write := path == "apply" || path == "resume"
	if now.Before(c.backoff.All) || write && now.Before(c.backoff.Write) {
		return ErrBlocked
	}
	if path == "capabilities" {
		c.compatibility = ""
	} else {
		if !one(c.compatibility, "Full", "CleanupOnly") || !c.readOK || write && (!c.versionKnown || !c.writeOK || c.compatibility == "CleanupOnly" && !pureDelete) || uint64(count) > c.limits.MaxBatch {
			return ErrBlocked
		}
	}
	timeout := c.read
	if write {
		timeout = c.write
	}
	method := http.MethodGet
	var body io.Reader
	if in != nil {
		method = http.MethodPost
		data, err := json.Marshal(in)
		if err != nil || uint64(len(data)) > c.limits.MaxRequestBytes {
			return ErrProtocol
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return ErrConfig
	}
	req.GetBody = nil
	req.SetBasicAuth(c.username, c.password)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.versionKnown = false
	if c.BeforeSend != nil && !c.BeforeSend(ctx) {
		return ErrBlocked
	}
	// Lease verification has its own deadline. Only charge gateway I/O
	// against the device-specific timeout.
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if c.metrics != nil {
		start := time.Now()
		defer func() {
			c.metrics.record(ctx, path, result, time.Since(start), c.now())
		}()
	}
	resp, err := c.http.Do(req.WithContext(ctx))
	if err != nil {
		return errors.Join(ErrTransport, ctx.Err())
	}
	defer resp.Body.Close()
	const maxResponse = 32 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse {
		if resp.StatusCode != 200 {
			return c.failure(resp, nil)
		}
		return errors.Join(ErrTransport, ctx.Err())
	}
	if resp.StatusCode != 200 {
		return c.failure(resp, data)
	}
	if err := decode(data); err != nil {
		return err
	}
	var h Header
	c.versionKnown = json.Unmarshal(data, &h) == nil && h.Revision != nil
	return nil
}
