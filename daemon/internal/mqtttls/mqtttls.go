// Package mqtttls: MQTT ueber TLS fuer normale Nutzer - gleiches Konzept wie
// abfallio fork.5 und MiraiBridge: Zertifikat wird in der Web-UI
// hochgeladen (kein Terminal), hier geprueft und als PEM abgelegt; ein
// Verbindungstest meldet Fehler als Art ("kind"), die die Web-UI in
// verstaendliche Saetze uebersetzt.
//
// Zertifikate werden immer geprueft (kein InsecureSkipVerify), mindestens
// TLS 1.2.
package mqtttls

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"time"
)

// MaxCertBytes: groesser ist keine CA-Datei, sondern ein Versehen.
const MaxCertBytes = 64 * 1024

var (
	ErrNotACertificate = errors.New("not_a_certificate")
	ErrTooLarge        = errors.New("too_large")
)

// CertInfo: lesbare Zusammenfassung fuer die Web-UI.
type CertInfo struct {
	Subject     string   `json:"subject"`
	Issuer      string   `json:"issuer"`
	SelfSigned  bool     `json:"self_signed"`
	IsCA        bool     `json:"is_ca"`
	Names       []string `json:"names"`
	ValidFrom   string   `json:"valid_from"`
	ValidTo     string   `json:"valid_to"`
	Expired     bool     `json:"expired"`
	Count       int      `json:"count"`
	Fingerprint string   `json:"fingerprint"`
}

// ParseCertificates: PEM-Bloecke oder ein einzelnes DER-Zertifikat.
func ParseCertificates(data []byte) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	rest := data
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, ErrNotACertificate
		}
		certs = append(certs, c)
	}
	if len(certs) > 0 {
		return certs, nil
	}
	if c, err := x509.ParseCertificate(bytes.TrimSpace(data)); err == nil {
		return []*x509.Certificate{c}, nil
	}
	return nil, ErrNotACertificate
}

func certNames(c *x509.Certificate) []string {
	var names []string
	seen := map[string]bool{}
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			names = append(names, s)
		}
	}
	for _, n := range c.DNSNames {
		add(n)
	}
	for _, ip := range c.IPAddresses {
		add(ip.String())
	}
	if len(names) == 0 {
		add(c.Subject.CommonName)
	}
	return names
}

func Describe(certs []*x509.Certificate, now time.Time) CertInfo {
	c := certs[0]
	fp := sha256.Sum256(c.Raw)
	hexfp := make([]string, len(fp))
	for i, b := range fp {
		hexfp[i] = fmt.Sprintf("%02X", b)
	}
	// CheckSignature statt CheckSignatureFrom: auch Broker-Zertifikate ohne
	// CA-Kennzeichen (typisch selbst erzeugt) gelten als selbst ausgestellt.
	selfSigned := bytes.Equal(c.RawSubject, c.RawIssuer) && c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature) == nil
	return CertInfo{
		Subject:     nameOf(c.Subject.CommonName, c.Subject.String()),
		Issuer:      nameOf(c.Issuer.CommonName, c.Issuer.String()),
		SelfSigned:  selfSigned,
		IsCA:        c.IsCA,
		Names:       certNames(c),
		ValidFrom:   c.NotBefore.UTC().Format("2006-01-02"),
		ValidTo:     c.NotAfter.UTC().Format("2006-01-02"),
		Expired:     now.After(c.NotAfter),
		Count:       len(certs),
		Fingerprint: strings.Join(hexfp, ":"),
	}
}

func nameOf(cn, full string) string {
	if cn != "" {
		return cn
	}
	return full
}

// Import prueft die hochgeladene Datei und legt sie als PEM unter dest ab
// (0644: ein CA-Zertifikat ist nicht geheim, Web-Server und Dienst muessen
// es lesen koennen).
func Import(src, dest string) (CertInfo, error) {
	f, err := os.Open(src)
	if err != nil {
		return CertInfo{}, ErrNotACertificate
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxCertBytes+1))
	if err != nil {
		return CertInfo{}, ErrNotACertificate
	}
	if len(data) > MaxCertBytes {
		return CertInfo{}, ErrTooLarge
	}
	certs, err := ParseCertificates(data)
	if err != nil {
		return CertInfo{}, err
	}
	var buf bytes.Buffer
	for _, c := range certs {
		pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	tmp := dest + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return CertInfo{}, err
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return CertInfo{}, err
	}
	return Describe(certs, time.Now()), nil
}

// Info liest eine abgelegte Datei; nil, wenn sie fehlt oder unbrauchbar ist.
func Info(file string) *CertInfo {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	certs, err := ParseCertificates(data)
	if err != nil {
		return nil
	}
	i := Describe(certs, time.Now())
	return &i
}

// HostMatches: host gleich einem Namen oder passend zu "*.domain".
func HostMatches(host string, names []string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	for _, n := range names {
		n = strings.ToLower(n)
		if n == h {
			return true
		}
		if strings.HasPrefix(n, "*.") && net.ParseIP(h) == nil {
			if i := strings.Index(h, "."); i >= 0 && h[i+1:] == n[2:] {
				return true
			}
		}
	}
	return false
}

// SuggestServername: erster DNS-Name des Broker-Zertifikats, wenn der Host
// nicht darin vorkommt (typisch: Broker als "localhost"/IP eingetragen,
// Zertifikat auf "loxberry" ausgestellt). Leer = nichts einzutragen.
func SuggestServername(host string, names []string) string {
	if host == "" || HostMatches(host, names) {
		return ""
	}
	for _, n := range names {
		if net.ParseIP(n) == nil && !strings.HasPrefix(n, "*.") && !strings.ContainsAny(n, " \t") {
			return n
		}
	}
	return ""
}

// Config baut die tls.Config: eigene CA-Datei, sonst die System-CAs
// (fuer Broker mit oeffentlichem Zertifikat).
func Config(caFile, servername string) (*tls.Config, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: servername}
	if caFile != "" {
		data, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("TLS CA file %s nicht lesbar: %w", caFile, err)
		}
		certs, err := ParseCertificates(data)
		if err != nil {
			return nil, fmt.Errorf("TLS CA file %s enthaelt kein Zertifikat", caFile)
		}
		pool := x509.NewCertPool()
		for _, c := range certs {
			pool.AddCert(c)
		}
		tc.RootCAs = pool
	}
	return tc, nil
}

// Fehlerarten fuer die Web-UI (gleiche Namen wie in abfallio).
const (
	KindUntrusted   = "tls_untrusted"
	KindName        = "tls_name"
	KindExpired     = "tls_expired"
	KindTLSOnPlain  = "tls_on_plain_port"
	KindPlainOnTLS  = "plain_on_tls_port"
	KindAuth        = "auth"
	KindRefused     = "refused"
	KindUnreachable = "unreachable"
	KindTimeout     = "timeout"
	KindCAFile      = "ca_file"
	KindOther       = "other"
)

// Classify ordnet einen Verbindungsfehler einer Art zu. Erst ueber die
// Fehlertypen, dann - weil paho Fehler teils nur als Text weitergibt - ueber
// den Text.
func Classify(err error, useTLS bool) (string, []string) {
	if err == nil {
		return "", nil
	}
	var hostErr x509.HostnameError
	if errors.As(err, &hostErr) {
		var names []string
		if hostErr.Certificate != nil {
			names = certNames(hostErr.Certificate)
		}
		return KindName, names
	}
	var invErr x509.CertificateInvalidError
	if errors.As(err, &invErr) && invErr.Reason == x509.Expired {
		return KindExpired, nil
	}
	var uaErr x509.UnknownAuthorityError
	if errors.As(err, &uaErr) {
		return KindUntrusted, nil
	}
	var recErr tls.RecordHeaderError
	if errors.As(err, &recErr) {
		return KindTLSOnPlain, nil
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return KindRefused, nil
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return KindUnreachable, nil
	}
	if errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) {
		return KindUnreachable, nil
	}
	var nerr net.Error
	if errors.As(err, &nerr) && nerr.Timeout() {
		return KindTimeout, nil
	}

	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "tls ca file"):
		return KindCAFile, nil
	case strings.Contains(msg, "certificate is valid for") || strings.Contains(msg, "doesn't contain any ip sans"):
		return KindName, nil
	case strings.Contains(msg, "certificate has expired") || strings.Contains(msg, "is not yet valid"):
		return KindExpired, nil
	case strings.Contains(msg, "unknown authority") || strings.Contains(msg, "self-signed") || strings.Contains(msg, "self signed"):
		return KindUntrusted, nil
	case strings.Contains(msg, "does not look like a tls handshake") || strings.Contains(msg, "record header"):
		return KindTLSOnPlain, nil
	case strings.Contains(msg, "bad user name or password") || strings.Contains(msg, "not authorized") || strings.Contains(msg, "not authorised"):
		return KindAuth, nil
	case strings.Contains(msg, "connection refused") || strings.Contains(msg, "actively refused"):
		return KindRefused, nil
	case strings.Contains(msg, "no such host") || strings.Contains(msg, "no route to host") || strings.Contains(msg, "network is unreachable"):
		return KindUnreachable, nil
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "timed out"):
		return KindTimeout, nil
	case strings.Contains(msg, "eof") || strings.Contains(msg, "connection reset") || strings.Contains(msg, "forcibly closed"):
		// Broker legt sofort auf: Klartext-Client an einem TLS-Port, bzw.
		// TLS-Client an einem Klartext-Port (Mosquitto verwirft den
		// TLS-Handshake als ungueltiges MQTT-Paket und trennt).
		if useTLS {
			return KindTLSOnPlain, nil
		}
		return KindPlainOnTLS, nil
	}
	return KindOther, nil
}
