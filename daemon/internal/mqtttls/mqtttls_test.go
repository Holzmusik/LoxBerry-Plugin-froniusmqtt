package mqtttls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// selfSigned erzeugt ein Broker-Zertifikat wie das von LoxBerry: auf einen
// Namen ausgestellt, selbst signiert.
func selfSigned(t *testing.T, names []string, ips []net.IP, notAfter time.Time) (tls.Certificate, []byte) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: names[0]},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		DNSNames:     names,
		IPAddresses:  ips,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:         true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestImportAndInfo(t *testing.T) {
	dir := t.TempDir()
	_, pemData := selfSigned(t, []string{"loxberry"}, nil, time.Now().Add(24*time.Hour))
	src := filepath.Join(dir, "upload")
	os.WriteFile(src, append([]byte("Text davor\n"), pemData...), 0o600)
	dest := filepath.Join(dir, "mqtt-ca.pem")
	info, err := Import(src, dest)
	if err != nil {
		t.Fatal(err)
	}
	if info.Subject != "loxberry" || !info.SelfSigned || info.Count != 1 || info.Expired {
		t.Fatalf("info falsch: %+v", info)
	}
	if got := Info(dest); got == nil || got.Fingerprint != info.Fingerprint {
		t.Fatalf("Info nach Import: %+v", got)
	}
	// DER statt PEM
	blk, _ := pem.Decode(pemData)
	os.WriteFile(src, blk.Bytes, 0o600)
	if _, err := Import(src, dest); err != nil {
		t.Fatalf("DER: %v", err)
	}
	os.WriteFile(src, []byte("kein Zertifikat"), 0o600)
	if _, err := Import(src, dest); !errors.Is(err, ErrNotACertificate) {
		t.Fatalf("Muell: %v", err)
	}
	os.WriteFile(src, make([]byte, MaxCertBytes+10), 0o600)
	if _, err := Import(src, dest); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("zu gross: %v", err)
	}
}

func TestSuggestServername(t *testing.T) {
	names := []string{"loxberry", "192.168.1.5"}
	if s := SuggestServername("127.0.0.1", names); s != "loxberry" {
		t.Fatalf("got %q", s)
	}
	if s := SuggestServername("loxberry", names); s != "" {
		t.Fatalf("got %q", s)
	}
	if !HostMatches("broker.example.org", []string{"*.example.org"}) || HostMatches("example.org", []string{"*.example.org"}) {
		t.Fatal("Wildcard falsch")
	}
}

// handshake gegen einen lokalen TLS-Server und Fehlerart pruefen.
func handshakeKind(t *testing.T, srvCert tls.Certificate, caPEM []byte, servername string) string {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{srvCert}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			c.(*tls.Conn).Handshake()
			c.Close()
		}
	}()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	os.WriteFile(ca, caPEM, 0o644)
	tc, err := Config(ca, servername)
	if err != nil {
		t.Fatal(err)
	}
	if tc.ServerName == "" {
		tc.ServerName = "127.0.0.1"
	}
	c, err := tls.Dial("tcp", ln.Addr().String(), tc)
	if err == nil {
		c.Close()
		return ""
	}
	k, _ := Classify(fmt.Errorf("wrapped: %w", err), true)
	return k
}

func TestClassifyTLS(t *testing.T) {
	good, goodPEM := selfSigned(t, []string{"loxberry"}, []net.IP{net.ParseIP("127.0.0.1")}, time.Now().Add(time.Hour))
	if k := handshakeKind(t, good, goodPEM, ""); k != "" {
		t.Fatalf("gueltig: %s", k)
	}
	if k := handshakeKind(t, good, goodPEM, "anderer-name"); k != KindName {
		t.Fatalf("Name: %s", k)
	}
	_, otherPEM := selfSigned(t, []string{"fremd"}, nil, time.Now().Add(time.Hour))
	if k := handshakeKind(t, good, otherPEM, ""); k != KindUntrusted {
		t.Fatalf("fremde CA: %s", k)
	}
	old, oldPEM := selfSigned(t, []string{"loxberry"}, []net.IP{net.ParseIP("127.0.0.1")}, time.Now().Add(-time.Minute))
	if k := handshakeKind(t, old, oldPEM, ""); k != KindExpired {
		t.Fatalf("abgelaufen: %s", k)
	}
}

func TestClassifyPlain(t *testing.T) {
	// TLS-Client an Klartext-Port
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	go func() {
		c, err := ln.Accept()
		if err == nil {
			c.Write([]byte("HTTP/1.0 400 kein TLS\r\n\r\n"))
			time.Sleep(100 * time.Millisecond)
			c.Close()
		}
	}()
	_, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // nur Test
	ln.Close()
	if k, _ := Classify(err, true); k != KindTLSOnPlain {
		t.Fatalf("TLS an Klartext: %s (%v)", k, err)
	}
	// Verbindung abgelehnt
	ln2, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln2.Addr().String()
	ln2.Close()
	_, err = net.Dial("tcp", addr)
	if k, _ := Classify(err, false); k != KindRefused {
		t.Fatalf("refused: %s (%v)", k, err)
	}
	if k, _ := Classify(errors.New("connection refused: not Authorized"), false); k != KindAuth {
		t.Fatalf("auth: %s", k)
	}
	if k, _ := Classify(errors.New("EOF"), false); k != KindPlainOnTLS {
		t.Fatalf("plain on tls: %s", k)
	}
}
