package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startupReviewCertificateError(t *testing.T, kind string) error {
	t.Helper()
	now := time.Now()
	rootPublic, rootPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Synthetic review CA"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: now.Add(-48 * time.Hour), NotAfter: now.Add(48 * time.Hour)}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTemplate, rootTemplate, rootPublic, rootPrivate)
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatal(err)
	}
	leafPublic, leafPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	switch kind {
	case "expired":
		leaf.NotBefore = now.Add(-2 * time.Hour)
		leaf.NotAfter = now.Add(-time.Hour)
	case "future":
		leaf.NotBefore = now.Add(time.Hour)
		leaf.NotAfter = now.Add(2 * time.Hour)
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, root, leafPublic, rootPrivate)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unverified TLS request reached HTTP handler")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der, rootDER}, PrivateKey: leafPrivate}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	if kind != "untrusted" {
		roots.AddCert(root)
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	response, err := client.Get(server.URL + "/api/tokens/current/renew")
	if response != nil {
		response.Body.Close()
	}
	if err == nil {
		t.Fatal("expected a real TLS verification failure")
	}
	return describeDaemonCertificateValidityError(err, now)
}

func TestDaemonStartupCertificateLogProvenance(t *testing.T) {
	for _, kind := range []string{"untrusted", "expired", "future"} {
		t.Run(kind, func(t *testing.T) {
			failure := startupReviewCertificateError(t, kind)
			debug := fmt.Sprintf("18:00:00.000 DBG token renewal failed; will retry on next cycle component=daemon error=%q\n", failure.Error())
			for _, mode := range []string{"structured fatal", "crash fatal", "debug then 503", "debug only", "stale debug then 503"} {
				t.Run(mode, func(t *testing.T) {
					dir := t.TempDir()
					logs := daemonStartupLogs{logPath: filepath.Join(dir, "daemon.log"), errLogPath: filepath.Join(dir, "daemon.err.log")}
					structured, crash := "", ""
					positive := mode == "structured fatal" || mode == "crash fatal"
					switch mode {
					case "structured fatal":
						structured = fmt.Sprintf("18:00:00.000 ERR startup failed component=daemon error=%q\n", failure.Error())
					case "crash fatal":
						crash = failure.Error() + "\n"
					case "debug then 503":
						structured = debug
						crash = "list workspaces: GET /api/daemon/workspaces returned 503: service unavailable\n"
					case "debug only":
						structured = debug
					case "stale debug then 503":
						structured = debug + "18:00:01.000 INF starting daemon component=daemon\n"
						logs.logOffset = int64(len(debug))
						crash = "list workspaces: GET /api/daemon/workspaces returned 503: service unavailable\n"
					}
					if err := os.WriteFile(logs.logPath, []byte(structured), 0600); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(logs.errLogPath, []byte(crash), 0600); err != nil {
						t.Fatal(err)
					}
					got := daemonStartupFailureError(logs, nil, "synthetic", "https://example.test").Error()
					certificateAdvice := strings.Contains(got, "Verify the certificate issuer") || strings.Contains(got, "Check the certificate expiry") || strings.Contains(got, "Check the certificate validity start")
					if positive && !certificateAdvice {
						t.Fatalf("expected actionable certificate error, got %q", got)
					}
					if !positive && certificateAdvice {
						t.Fatalf("nonfatal debug certificate error replaced the exit cause: %q", got)
					}
					if strings.Contains(mode, "503") && !strings.Contains(got, "returned 503") {
						t.Fatalf("lost actual exit cause: %q", got)
					}
				})
			}
		})
	}
}
