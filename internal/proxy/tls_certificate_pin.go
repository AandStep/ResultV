package proxy

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	quic "github.com/quic-go/quic-go"
	sbtls "github.com/sagernet/sing-box/common/tls"
	sblog "github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
)

const (
	xrayCertificatePinTimeout  = 5 * time.Second
	xrayCertificatePinCacheTTL = 10 * time.Minute
)
const TLSCertificatePinFailureCode = "tls_certificate_pin_failed"

type certPinCacheEntry struct {
	key     []byte
	expires time.Time
}

var (
	certPinCacheMu sync.Mutex
	certPinCache   = map[string]certPinCacheEntry{}
)

func certPinCacheKey(proxy ProxyConfig, out *SBOutbound, rawPin string) string {
	sni := ""
	if out != nil && out.TLS != nil {
		sni = out.TLS.ServerName
	}
	return fmt.Sprintf("%s:%d|%s|%s|%s", strings.ToLower(strings.TrimSpace(proxy.IP)), proxy.Port, strings.ToLower(strings.TrimSpace(proxy.Type)), sni, strings.TrimSpace(rawPin))
}

func loadCertPinCache(k string) []byte {
	certPinCacheMu.Lock()
	defer certPinCacheMu.Unlock()
	e, ok := certPinCache[k]
	if !ok || time.Now().After(e.expires) {
		return nil
	}
	return append([]byte(nil), e.key...)
}

func storeCertPinCache(k string, key []byte) {
	if len(key) == 0 {
		return
	}
	certPinCacheMu.Lock()
	certPinCache[k] = certPinCacheEntry{
		key:     append([]byte(nil), key...),
		expires: time.Now().Add(xrayCertificatePinCacheTTL),
	}
	certPinCacheMu.Unlock()
}

// ResetXrayCertificatePinCache drops all cached verified certificate public
// keys. Called on tunnel teardown so a new VPN session re-verifies the peer.
func ResetXrayCertificatePinCache() {
	certPinCacheMu.Lock()
	certPinCache = map[string]certPinCacheEntry{}
	certPinCacheMu.Unlock()
}

var (
	errXrayCertificatePinCheck = errors.New("TLS certificate pin check failed")
	errXrayCertificateMismatch = errors.New("TLS leaf certificate does not match the configured fingerprint")
)

func parseCertSHA256Pin(raw string) ([sha256.Size]byte, bool) {
	s := strings.TrimSpace(raw)
	if len(s) >= 7 && (strings.EqualFold(s[:7], "sha256/") || strings.EqualFold(s[:7], "sha256:")) {
		s = strings.TrimSpace(s[7:])
	}
	noColons := strings.ReplaceAll(s, ":", "")
	if digest, err := hex.DecodeString(noColons); err == nil && len(digest) == sha256.Size {
		return [sha256.Size]byte(digest), true
	}
	if digest, err := base64.StdEncoding.DecodeString(s); err == nil && len(digest) == sha256.Size {
		return [sha256.Size]byte(digest), true
	}
	if digest, err := base64.RawStdEncoding.DecodeString(s); err == nil && len(digest) == sha256.Size {
		return [sha256.Size]byte(digest), true
	}
	return [sha256.Size]byte{}, false
}

// PrepareXrayCertificatePin verifies the exact leaf DER fingerprint before
// starting the core, then pins its public key in the core's actual TLS dials.
// This core version supports key pinning only. A mismatched or unreachable
// peer leaves the core unstarted. No application data is sent by this check.
func PrepareXrayCertificatePin(ctx context.Context, proxy ProxyConfig, cfg *SingBoxConfig, verifiedKey []byte) ([]byte, error) {
	extra := parseExtra(proxy)
	raw := firstNonEmpty(
		getStringField(extra, "pinnedPeerCertSha256", ""),
		getStringField(extra, "pinSHA256", ""),
		getStringField(extra, "pinsha256", ""),
		getStringField(extra, "pin_sha256", ""),
	)
	if raw == "" {
		return nil, nil
	}
	pins := make(map[[sha256.Size]byte]bool)
	for _, field := range strings.Split(raw, ",") {
		digest, ok := parseCertSHA256Pin(field)
		if !ok {
			return nil, errors.New("invalid TLS certificate SHA-256 fingerprint")
		}
		pins[digest] = true
	}

	for i := range cfg.Outbounds {
		out := &cfg.Outbounds[i]
		if out.Tag != "proxy" {
			continue
		}
		if out.TLS == nil || !out.TLS.Enabled || out.TLS.Reality != nil {
			return nil, errors.New("certificate pin requires a TLS proxy outbound")
		}
		if verifiedKey == nil {
			ck := certPinCacheKey(proxy, out, raw)
			if cached := loadCertPinCache(ck); cached != nil {
				verifiedKey = cached
			} else {
				key, err := resolveXrayCertificateKey(ctx, out, pins)
				if err != nil {
					return nil, err
				}
				verifiedKey = key[:]
				storeCertPinCache(ck, verifiedKey)
			}
		}
		out.TLS.Insecure = false
		out.TLS.CertificatePublicKeySHA256 = [][]byte{verifiedKey}
		return verifiedKey, nil
	}
	return nil, errors.New("certificate pin requires a TLS proxy outbound")
}

func resolveXrayCertificateKey(ctx context.Context, out *SBOutbound, pins map[[sha256.Size]byte]bool) ([sha256.Size]byte, error) {
	var key [sha256.Size]byte
	ctx, cancel := context.WithTimeout(ctx, xrayCertificatePinTimeout)
	defer cancel()
	if out.Type == "hysteria2" {
		hy2Opts := Hysteria2QUICOptions{
			SNI:         out.TLS.ServerName,
			ALPN:        out.TLS.ALPN,
			ServerPorts: out.ServerPorts,
		}
		if out.Obfs != nil {
			hy2Opts.ObfsType = out.Obfs.Type
			hy2Opts.ObfsPassword = out.Obfs.Password
			hy2Opts.GeckoMinPacketSize = out.Obfs.MinPacketSize
			hy2Opts.GeckoMaxPacketSize = out.Obfs.MaxPacketSize
		}
		var lastErr error
		for range 2 {
			key, err := probeHysteria2CertificateKey(ctx, out, hy2Opts, pins)
			if err == nil {
				return key, nil
			}
			lastErr = err
			if errors.Is(err, errXrayCertificateMismatch) || ctx.Err() != nil {
				break
			}
		}
		return key, wrapCertPinProbeError(ctx, lastErr)
	}
	// A mobile probe dials the hostname directly through Android's resolver.
	// Retry a transient failure once, within the overall deadline.
	tlsOptions := option.OutboundTLSOptions{
		Enabled:      true,
		ServerName:   out.TLS.ServerName,
		ALPN:         out.TLS.ALPN,
		MinVersion:   out.TLS.MinVersion,
		MaxVersion:   out.TLS.MaxVersion,
		CipherSuites: out.TLS.CipherSuites,
		Insecure:     true, // Only fetch the peer certificate. Its SHA-256 must match below.
	}
	if utls := out.TLS.UTLS; utls != nil {
		tlsOptions.UTLS = &option.OutboundUTLSOptions{Enabled: utls.Enabled, Fingerprint: utls.Fingerprint}
	}
	tlsClient, err := sbtls.NewClient(ctx, sblog.NewNOPFactory().Logger(), out.Server, tlsOptions)
	if err != nil {
		return key, fmt.Errorf("%w: invalid proxy TLS options", errXrayCertificatePinCheck)
	}
	var lastErr error
	for range 2 {
		key, err = probeXrayCertificateKey(ctx, out, tlsClient.Clone(), pins)
		if err == nil {
			return key, nil
		}
		lastErr = err
		// Never repeat a known rejection on the same endpoint.
		if errors.Is(err, errXrayCertificateMismatch) || ctx.Err() != nil {
			break
		}
	}
	return key, wrapCertPinProbeError(ctx, lastErr)
}

func wrapCertPinProbeError(ctx context.Context, lastErr error) error {
	// Raw dial and DNS errors may include a subscription server's address.
	var timeout net.Error
	switch {
	case errors.Is(lastErr, errXrayCertificateMismatch):
		return fmt.Errorf("%w: %w", errXrayCertificatePinCheck, errXrayCertificateMismatch)
	case errors.Is(ctx.Err(), context.Canceled):
		return fmt.Errorf("%w: %w", errXrayCertificatePinCheck, context.Canceled)
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("%w: timed out reaching the proxy", errXrayCertificatePinCheck)
	case errors.As(lastErr, &timeout) && timeout.Timeout():
		return fmt.Errorf("%w: timed out reaching the proxy", errXrayCertificatePinCheck)
	}
	return fmt.Errorf("%w: could not reach the proxy over TLS", errXrayCertificatePinCheck)
}

func verifyLeafCertAndExtractKey(certs []*x509.Certificate, pins map[[sha256.Size]byte]bool) ([sha256.Size]byte, error) {
	if len(certs) == 0 {
		return [sha256.Size]byte{}, errXrayCertificateMismatch
	}
	leafHash := sha256.Sum256(certs[0].Raw)
	if !pins[leafHash] {
		return [sha256.Size]byte{}, errXrayCertificateMismatch
	}
	publicKey, err := x509.MarshalPKIXPublicKey(certs[0].PublicKey)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(publicKey), nil
}

func probeHysteria2CertificateKey(ctx context.Context, out *SBOutbound, opts Hysteria2QUICOptions, pins map[[sha256.Size]byte]bool) ([sha256.Size]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	probePort := hysteria2ProbePort(out.ServerPort, opts)
	remote, err := net.ResolveUDPAddr("udp", net.JoinHostPort(out.Server, strconv.Itoa(probePort)))
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	network := "udp4"
	localAddr := &net.UDPAddr{IP: net.IPv4zero, Port: 0}
	if remote.IP != nil && remote.IP.To4() == nil {
		network = "udp6"
		localAddr = &net.UDPAddr{IP: net.IPv6zero, Port: 0}
	}
	udpConn, err := net.ListenUDP(network, localAddr)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	defer udpConn.Close()

	sni := strings.TrimSpace(opts.SNI)
	if sni == "" {
		sni = out.Server
	}
	alpn := opts.ALPN
	if len(alpn) == 0 {
		alpn = hysteria2ALPN
	}
	tlsConf := &tls.Config{
		InsecureSkipVerify: true, // Only fetch the peer certificate. Its SHA-256 must match below.
		NextProtos:         alpn,
		ServerName:         sni,
	}
	quicConf := &quic.Config{
		HandshakeIdleTimeout:    2500 * time.Millisecond,
		MaxIdleTimeout:          2500 * time.Millisecond,
		DisablePathMTUDiscovery: true,
	}
	pconn := wrapHysteria2PacketConn(udpConn, opts)
	tr := &quic.Transport{Conn: pconn}
	defer tr.Close()

	conn, err := tr.Dial(ctx, remote, tlsConf, quicConf)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	defer conn.CloseWithError(0, "")
	return verifyLeafCertAndExtractKey(conn.ConnectionState().TLS.PeerCertificates, pins)
}

func probeXrayCertificateKey(ctx context.Context, out *SBOutbound, tlsClient sbtls.Config, pins map[[sha256.Size]byte]bool) ([sha256.Size]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	dialer := &net.Dialer{}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(out.Server, strconv.Itoa(out.ServerPort)))
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	defer conn.Close()
	tlsConn, err := sbtls.ClientHandshake(ctx, conn, tlsClient)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return verifyLeafCertAndExtractKey(tlsConn.ConnectionState().PeerCertificates, pins)
}
