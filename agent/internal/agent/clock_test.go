package agent

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// futureBackend serves HTTPS with a certificate valid from a week from now
// (the device clock is behind the certificate's renewal) and the given Date.
// With redirect set, it redirects there instead.
func futureBackend(t *testing.T, ip string, date time.Time, redirect ...string) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	notBefore := time.Now().Add(7 * 24 * time.Hour)
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: notBefore.Add(-time.Hour), NotAfter: notBefore.Add(365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, _ := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	ca, _ = x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "backend"},
		NotBefore: notBefore, NotAfter: notBefore.Add(90 * 24 * time.Hour),
		IPAddresses: []net.IP{net.ParseIP(ip)},
		KeyUsage:    x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, _ := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", date.UTC().Format(http.TimeFormat))
		if len(redirect) > 0 {
			http.Redirect(w, r, redirect[0], http.StatusFound)
		}
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	return srv, roots
}

func clockAgent(url string, roots *x509.CertPool) *Agent {
	return &Agent{backend: url, http: &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
	}}}
}

func TestBackendTimeNotYetValid(t *testing.T) {
	want := time.Now().Add(8 * 24 * time.Hour).Truncate(time.Second)
	srv, roots := futureBackend(t, "127.0.0.1", want)
	a := clockAgent(srv.URL, roots)

	// The normal request fails the way it does on a device whose clock is behind.
	_, err := a.http.Get(srv.URL)
	if err == nil || !strings.Contains(err.Error(), "not yet valid") && !strings.Contains(err.Error(), "expired") {
		t.Fatalf("normal request: %v", err)
	}
	got, err := a.backendTime(context.Background())
	if err != nil || !got.Equal(want) {
		t.Fatalf("backendTime = %v, %v; want %v", got, err, want)
	}
}

func TestBackendTimeRejected(t *testing.T) {
	inside := time.Now().Add(8 * 24 * time.Hour)
	t.Run("time outside the certificate", func(t *testing.T) {
		srv, roots := futureBackend(t, "127.0.0.1", time.Now().Add(200*24*time.Hour))
		if _, err := clockAgent(srv.URL, roots).backendTime(context.Background()); err == nil {
			t.Fatal("accepted a time outside the certificate's validity")
		}
	})
	t.Run("untrusted CA", func(t *testing.T) {
		srv, _ := futureBackend(t, "127.0.0.1", inside)
		_, other := futureBackend(t, "127.0.0.1", inside)
		if _, err := clockAgent(srv.URL, other).backendTime(context.Background()); err == nil {
			t.Fatal("accepted a certificate from another CA")
		}
	})
	t.Run("redirect to plain HTTP", func(t *testing.T) {
		// The attacker's plain HTTP server answers with its own time.
		forged := inside.Add(time.Hour).Truncate(time.Second)
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Date", forged.UTC().Format(http.TimeFormat))
		}))
		defer plain.Close()
		want := inside.Truncate(time.Second)
		srv, roots := futureBackend(t, "127.0.0.1", want, plain.URL)
		got, err := clockAgent(srv.URL, roots).backendTime(context.Background())
		if err != nil || !got.Equal(want) {
			t.Fatalf("backendTime = %v, %v; want the verified response's %v, not %v", got, err, want, forged)
		}
	})
	t.Run("wrong host", func(t *testing.T) {
		srv, roots := futureBackend(t, "127.0.0.2", inside)
		if _, err := clockAgent(srv.URL, roots).backendTime(context.Background()); err == nil {
			t.Fatal("accepted a certificate for another host")
		}
	})
}
