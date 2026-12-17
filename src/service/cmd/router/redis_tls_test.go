package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestRedisTLSConfig(t *testing.T) {
	cert, ca := testRedisCert(t)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	cfg, err := redisTLSConfig(ca, "")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := (&tls.Dialer{Config: cfg}).DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close() // Best-effort cleanup after use.
	_, wrongCA := testRedisCert(t)
	wrong, err := redisTLSConfig(wrongCA, "")
	if err != nil {
		t.Fatal(err)
	}
	if conn, err := (&tls.Dialer{Config: wrong}).DialContext(t.Context(), "tcp", addr); err == nil {
		_ = conn.Close() // Best-effort cleanup after use.
		t.Fatal("accepted wrong CA")
	}
	client, ok := testRedisClient(t, config{redisAddr: addr, redisTLS: true}).(*redis.Client)
	if !ok {
		t.Fatal("expected a standalone client")
	}
	// Loading system roots on the first handshake can exceed the dial budget in CI.
	systemTLS := client.Options().TLSConfig
	if systemTLS == nil || systemTLS.RootCAs != nil || systemTLS.InsecureSkipVerify || systemTLS.MinVersion != tls.VersionTLS12 {
		t.Fatal("--redis-tls must enable verified TLS 1.2 or later with system roots")
	}
}

func testRedisCert(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, ca
}
