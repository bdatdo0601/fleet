package tlsdns

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"golang.org/x/net/dns/dnsmessage"
)

func TestNormalizeDomain(t *testing.T) {
	got, err := NormalizeDomain("  Fleet.Example.COM. ")
	if err != nil || got != "fleet.example.com" {
		t.Fatalf("got (%q, %v)", got, err)
	}
	for _, bad := range []string{"", "localhost", "-bad.example.com", "bad-.example.com", "a/b.com", "*.example.com", "bad label.com"} {
		if _, err := NormalizeDomain(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestPolicyAndRoute53Helpers(t *testing.T) {
	pol, err := Policy(PolicyOpts{
		ZoneID:         "/hostedzone/Z0123ABC",
		Domain:         "fleet.example.com",
		DDNSName:       "lighthouse.example.com",
		IncludePublicA: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(pol)
	s := string(raw)
	for _, want := range []string{
		"_acme-challenge.fleet.example.com",
		`"TXT"`,
		`"DELETE"`,
		"fleet.example.com",
		`"\\052.fleet.example.com"`,
		"lighthouse.example.com",
		"arn:aws:route53:::change/*",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("expected %s in policy %s", want, s)
		}
	}

	var cmds [][]string
	runFn := func(name string, args ...string) (string, string, error) {
		cmds = append(cmds, append([]string{name}, args...))
		if len(args) >= 2 && args[1] == "get-change" {
			return `{"ChangeInfo":{"Id":"/change/C1","Status":"INSYNC"}}`, "", nil
		}
		return `{"ChangeInfo":{"Id":"/change/C1","Status":"PENDING"}}`, "", nil
	}
	cfg := Config{Domain: "fleet.example.com", ZoneID: "Z0123ABC", Profile: "fleet-ddns", Nameservers: []string{"ns-1.awsdns.com"}}
	id, err := UpsertStaticA(cfg, "10.213.0.1", "/opt/homebrew/bin/aws", runFn)
	if err != nil || id != "/change/C1" {
		t.Fatalf("UpsertStaticA got (%q, %v)", id, err)
	}
	var batchArg string
	for i := 0; i+1 < len(cmds[0]); i++ {
		if cmds[0][i] == "--change-batch" {
			batchArg = cmds[0][i+1]
			break
		}
	}
	if batchArg == "" {
		t.Fatalf("expected --change-batch in command %v", cmds[0])
	}
	var batch struct {
		Changes []struct {
			Action            string `json:"Action"`
			ResourceRecordSet struct {
				Name            string `json:"Name"`
				Type            string `json:"Type"`
				ResourceRecords []struct {
					Value string `json:"Value"`
				} `json:"ResourceRecords"`
			} `json:"ResourceRecordSet"`
		} `json:"Changes"`
	}
	if err := json.Unmarshal([]byte(batchArg), &batch); err != nil {
		t.Fatalf("decode change-batch %q: %v", batchArg, err)
	}
	gotA := map[string]string{}
	for _, ch := range batch.Changes {
		if ch.Action == "UPSERT" && ch.ResourceRecordSet.Type == "A" && len(ch.ResourceRecordSet.ResourceRecords) > 0 {
			gotA[ch.ResourceRecordSet.Name] = ch.ResourceRecordSet.ResourceRecords[0].Value
		}
	}
	if gotA["fleet.example.com"] != "10.213.0.1" || gotA["*.fleet.example.com"] != "10.213.0.1" {
		t.Fatalf("expected apex and wildcard A records pointing to 10.213.0.1, got %+v", gotA)
	}

	if err := WaitChangeInSync(context.Background(), cfg.Profile, "/change/C1", "/opt/homebrew/bin/aws", runFn, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	digCalls := 0
	err = WaitTXTValuesPropagated(context.Background(), "_acme-challenge.fleet.example.com", []string{"tok-val"}, cfg.Nameservers, func(...string) ([]string, error) {
		digCalls++
		if digCalls == 1 {
			return []string{`"stale"`}, nil
		}
		return []string{`"tok-val"`}, nil
	}, time.Millisecond)
	if err != nil || digCalls < 2 {
		t.Fatalf("WaitTXTValuesPropagated single value got err=%v calls=%d", err, digCalls)
	}

	multiCalls := 0
	err = WaitTXTValuesPropagated(context.Background(), "_acme-challenge.fleet.example.com", []string{"tok-1", "tok-2"}, cfg.Nameservers, func(...string) ([]string, error) {
		multiCalls++
		if multiCalls == 1 {
			return []string{`"tok-1"`}, nil
		}
		return []string{`"tok-1"`, `"tok-2"`}, nil
	}, time.Millisecond)
	if err != nil || multiCalls < 2 {
		t.Fatalf("WaitTXTValuesPropagated got err=%v calls=%d", err, multiCalls)
	}
}

func generateTestCAAndLeafCurve(t *testing.T, domain string, notAfter time.Time, curve elliptic.Curve, dnsNames ...string) (caDER, certDER, keyPEM []byte) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test ACME CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err = x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	leafKey, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(dnsNames) == 0 {
		dnsNames = []string{domain, "*." + domain}
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: domain},
		DNSNames:     dnsNames,
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	certDER, err = x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return caDER, certDER, keyPEM
}

func generateTestCAAndLeaf(t *testing.T, domain string, notAfter time.Time) (caDER, certDER, keyPEM []byte) {
	return generateTestCAAndLeafCurve(t, domain, notAfter, elliptic.P384())
}

func startFakeACMEServer(t *testing.T, domain string) *httptest.Server {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(10),
		Subject:               pkix.Name{CommonName: "Fake Let's Encrypt"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)

	var mu sync.Mutex
	acceptedApex := false
	acceptedWildcard := false
	var issuedPEM []byte
	var srv *httptest.Server

	decodeJWSPayload := func(r *http.Request) ([]byte, error) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		var env struct {
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil, err
		}
		if env.Payload == "" {
			return nil, nil
		}
		return base64.RawURLEncoding.DecodeString(env.Payload)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/directory", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"newNonce":   srv.URL + "/new-nonce",
			"newAccount": srv.URL + "/new-account",
			"newOrder":   srv.URL + "/new-order",
		})
	})
	mux.HandleFunc("/new-nonce", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Replay-Nonce", "nonce-1")
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/new-account", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Replay-Nonce", "nonce-2")
		w.Header().Set("Location", srv.URL+"/acct/1")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"valid"}`))
	})
	mux.HandleFunc("/new-order", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Replay-Nonce", "nonce-3")
		w.Header().Set("Location", srv.URL+"/order/1")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "pending",
			"identifiers": []map[string]string{
				{"type": "dns", "value": domain},
				{"type": "dns", "value": "*." + domain},
			},
			"authorizations": []string{srv.URL + "/authz/1", srv.URL + "/authz/2"},
			"finalize":       srv.URL + "/order/1/finalize",
		})
	})
	mux.HandleFunc("/authz/1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		st := "pending"
		if acceptedApex {
			st = "valid"
		}
		mu.Unlock()
		w.Header().Set("Replay-Nonce", "nonce-4")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":     st,
			"identifier": map[string]string{"type": "dns", "value": domain},
			"challenges": []map[string]any{
				{"type": "dns-01", "url": srv.URL + "/chal/1", "status": st, "token": "dns-token-123"},
			},
		})
	})
	mux.HandleFunc("/authz/2", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		st := "pending"
		if acceptedWildcard {
			st = "valid"
		}
		mu.Unlock()
		w.Header().Set("Replay-Nonce", "nonce-4b")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":     st,
			"identifier": map[string]string{"type": "dns", "value": "*." + domain},
			"challenges": []map[string]any{
				{"type": "dns-01", "url": srv.URL + "/chal/2", "status": st, "token": "dns-token-456"},
			},
		})
	})
	mux.HandleFunc("/chal/1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		acceptedApex = true
		mu.Unlock()
		w.Header().Set("Replay-Nonce", "nonce-5")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"dns-01","status":"valid","token":"dns-token-123"}`))
	})
	mux.HandleFunc("/chal/2", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		acceptedWildcard = true
		mu.Unlock()
		w.Header().Set("Replay-Nonce", "nonce-5b")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"dns-01","status":"valid","token":"dns-token-456"}`))
	})
	mux.HandleFunc("/order/1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		st := "ready"
		var certURL string
		if len(issuedPEM) > 0 {
			st = "valid"
			certURL = srv.URL + "/cert/1"
		}
		mu.Unlock()
		w.Header().Set("Replay-Nonce", "nonce-6")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": st,
			"identifiers": []map[string]string{
				{"type": "dns", "value": domain},
				{"type": "dns", "value": "*." + domain},
			},
			"authorizations": []string{srv.URL + "/authz/1", srv.URL + "/authz/2"},
			"finalize":       srv.URL + "/order/1/finalize",
			"certificate":    certURL,
		})
	})
	mux.HandleFunc("/order/1/finalize", func(w http.ResponseWriter, r *http.Request) {
		payload, err := decodeJWSPayload(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var req struct {
			CSR string `json:"csr"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		csrDER, err := base64.RawURLEncoding.DecodeString(req.CSR)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		csr, err := x509.ParseCertificateRequest(csrDER)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		leafTmpl := &x509.Certificate{
			SerialNumber: big.NewInt(99),
			Subject:      pkix.Name{CommonName: domain},
			DNSNames:     csr.DNSNames,
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(90 * 24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, csr.PublicKey, caKey)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		var pemBuf bytes.Buffer
		_ = pem.Encode(&pemBuf, &pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
		_ = pem.Encode(&pemBuf, &pem.Block{Type: "CERTIFICATE", Bytes: caDER})
		mu.Lock()
		issuedPEM = pemBuf.Bytes()
		mu.Unlock()

		w.Header().Set("Replay-Nonce", "nonce-7")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":      "valid",
			"certificate": srv.URL + "/cert/1",
		})
	})
	mux.HandleFunc("/cert/1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		out := issuedPEM
		mu.Unlock()
		w.Header().Set("Replay-Nonce", "nonce-8")
		w.Header().Set("Content-Type", "application/pem-certificate-chain")
		_, _ = w.Write(out)
	})

	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestEnsureCertACMEDNS01Lifecycle(t *testing.T) {
	domain := "fleet.example.com"
	srv := startFakeACMEServer(t, domain)
	stateDir := t.TempDir()
	tlsDir := filepath.Join(stateDir, "tls")

	var mu sync.Mutex
	var txtRecords []string
	var actions []string

	deps := ACMEDeps{
		DirectoryURL: srv.URL + "/directory",
		HTTPClient:   srv.Client(),
		AWSBin:       "/opt/homebrew/bin/aws",
		PollInterval: time.Millisecond,
		RunCmd: func(_ string, args ...string) (string, string, error) {
			mu.Lock()
			defer mu.Unlock()
			if len(args) >= 2 && args[1] == "get-change" {
				return `{"ChangeInfo":{"Id":"/change/C1","Status":"INSYNC"}}`, "", nil
			}
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "--change-batch" {
					var batch struct {
						Changes []struct {
							Action            string `json:"Action"`
							ResourceRecordSet struct {
								ResourceRecords []struct {
									Value string `json:"Value"`
								} `json:"ResourceRecords"`
							} `json:"ResourceRecordSet"`
						} `json:"Changes"`
					}
					if err := json.Unmarshal([]byte(args[i+1]), &batch); err == nil && len(batch.Changes) > 0 {
						act := batch.Changes[0].Action
						actions = append(actions, act)
						if act == "UPSERT" {
							txtRecords = txtRecords[:0]
							for _, rr := range batch.Changes[0].ResourceRecordSet.ResourceRecords {
								txtRecords = append(txtRecords, rr.Value)
							}
						}
						if act == "DELETE" {
							txtRecords = nil
						}
					}
				}
			}
			return `{"ChangeInfo":{"Id":"/change/C1","Status":"PENDING"}}`, "", nil
		},
		Dig: func(...string) ([]string, error) {
			mu.Lock()
			defer mu.Unlock()
			if len(txtRecords) == 0 {
				return nil, nil
			}
			return slices.Clone(txtRecords), nil
		},
	}

	cfg := Config{
		Domain:      domain,
		ZoneID:      "Z0123ABC",
		Profile:     "fleet-ddns",
		Email:       "ops@example.com",
		Nameservers: []string{"ns-1.awsdns.com"},
		PublicA:     true,
		PrivateDNS:  true,
	}

	renewed, status, err := EnsureCert(context.Background(), tlsDir, cfg, false, deps)
	if err != nil {
		t.Fatalf("EnsureCert failed: %v", err)
	}
	if !renewed || !status.Exists || status.NeedsRenewal || status.Domain != domain {
		t.Fatalf("unexpected issued status: renewed=%v status=%+v", renewed, status)
	}
	if !slices.Contains(status.SANs, "*."+domain) || !slices.Contains(status.SANs, domain) {
		t.Fatalf("expected wildcard SAN %q in cert SANs %+v", "*."+domain, status.SANs)
	}
	if len(actions) != 2 || actions[0] != "UPSERT" || actions[1] != "DELETE" {
		t.Fatalf("expected UPSERT then DELETE TXT cleanup, got %v", actions)
	}
	if len(txtRecords) != 0 {
		t.Fatalf("expected TXT records cleaned up, still %v", txtRecords)
	}

	// Second call skips renewal when cert is fresh.
	renewed2, _, err := EnsureCert(context.Background(), tlsDir, cfg, false, deps)
	if err != nil || renewed2 {
		t.Fatalf("expected second EnsureCert to skip, renewed=%v err=%v", renewed2, err)
	}

	// CertLoader hot-reloads updated fullchain + privkey.
	loader := NewCertLoader(stateDir)
	c1, err := loader.GetCertificate(nil)
	if err != nil || c1 == nil {
		t.Fatalf("GetCertificate initial failed: %v", err)
	}
	caDER, certDER, keyPEM := generateTestCAAndLeaf(t, domain, time.Now().Add(60*24*time.Hour))
	var chainBuf bytes.Buffer
	_ = pem.Encode(&chainBuf, &pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	_ = pem.Encode(&chainBuf, &pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	if err := os.WriteFile(filepath.Join(tlsDir, "fullchain.pem"), chainBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "privkey.pem"), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(10 * time.Second)
	_ = os.Chtimes(filepath.Join(tlsDir, "fullchain.pem"), future, future)
	loader.mu.Lock()
	loader.lastChecked = time.Time{}
	loader.mu.Unlock()
	c2, err := loader.GetCertificate(nil)
	if err != nil || bytes.Equal(c1.Certificate[0], c2.Certificate[0]) {
		t.Fatalf("expected CertLoader to reload updated certificate, err=%v", err)
	}
}

func buildDNSQueryPacket(t *testing.T, qname string, qtype dnsmessage.Type) []byte {
	t.Helper()
	n, err := dnsmessage.NewName(qname)
	if err != nil {
		t.Fatal(err)
	}
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 0x1234, RecursionDesired: true})
	if err := b.StartQuestions(); err != nil {
		t.Fatal(err)
	}
	if err := b.Question(dnsmessage.Question{Name: n, Type: qtype, Class: dnsmessage.ClassINET}); err != nil {
		t.Fatal(err)
	}
	out, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDNSServerQueriesAndTCPUDP(t *testing.T) {
	snap := DNSSnapshot{
		Domain:       "fleet.example.com",
		Enabled:      true,
		LighthouseIP: "10.213.0.1",
		Records: map[string]string{
			"fleet.example.com":        "10.213.0.1",
			"laptop.fleet.example.com": "10.213.0.2",
		},
	}

	// A query for device.
	rep, err := HandleQuery(buildDNSQueryPacket(t, "LAPTOP.fleet.example.com.", dnsmessage.TypeA), snap)
	if err != nil {
		t.Fatal(err)
	}
	var p dnsmessage.Parser
	hdr, err := p.Start(rep)
	if err != nil || hdr.RCode != dnsmessage.RCodeSuccess || !hdr.Authoritative {
		t.Fatalf("unexpected A reply header: %+v err=%v", hdr, err)
	}
	_ = p.SkipAllQuestions()
	ah, err := p.AnswerHeader()
	if err != nil || ah.Type != dnsmessage.TypeA {
		t.Fatalf("expected A answer, got %+v err=%v", ah, err)
	}
	aRes, err := p.AResource()
	if err != nil || net.IP(aRes.A[:]).String() != "10.213.0.2" {
		t.Fatalf("unexpected A IP: %v err=%v", aRes, err)
	}

	// AAAA on existing name returns NOERROR (NODATA) + SOA.
	repAAAA, err := HandleQuery(buildDNSQueryPacket(t, "fleet.example.com.", dnsmessage.TypeAAAA), snap)
	if err != nil {
		t.Fatal(err)
	}
	hdrAAAA, _ := p.Start(repAAAA)
	if hdrAAAA.RCode != dnsmessage.RCodeSuccess {
		t.Fatalf("expected NOERROR NODATA for AAAA, got %v", hdrAAAA.RCode)
	}

	// Unknown name in zone returns NXDOMAIN.
	repNX, err := HandleQuery(buildDNSQueryPacket(t, "ghost.fleet.example.com.", dnsmessage.TypeA), snap)
	if err != nil {
		t.Fatal(err)
	}
	hdrNX, _ := p.Start(repNX)
	if hdrNX.RCode != dnsmessage.RCodeNameError {
		t.Fatalf("expected NXDOMAIN, got %v", hdrNX.RCode)
	}

	// Out-of-zone returns REFUSED.
	repRef, err := HandleQuery(buildDNSQueryPacket(t, "example.org.", dnsmessage.TypeA), snap)
	if err != nil {
		t.Fatal(err)
	}
	hdrRef, _ := p.Start(repRef)
	if hdrRef.RCode != dnsmessage.RCodeRefused {
		t.Fatalf("expected REFUSED, got %v", hdrRef.RCode)
	}

	// Peer IP filter rejects public IP and accepts loopback + 10.213.x.
	if IsAllowedDNSPeer(&net.UDPAddr{IP: net.ParseIP("8.8.8.8"), Port: 5353}) {
		t.Fatal("expected public IP to be rejected")
	}
	if !IsAllowedDNSPeer(&net.UDPAddr{IP: net.ParseIP("10.213.0.4"), Port: 5353}) {
		t.Fatal("expected Nebula mesh IP to be allowed")
	}

	// Live UDP + TCP round-trip on loopback.
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	ctx := t.Context()
	prov := func(context.Context) (DNSSnapshot, error) { return snap, nil }
	go serveDNSPacketConn(ctx, pc, prov)
	go func() {
		for {
			c, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			go handleDNSTCPConn(ctx, c, prov)
		}
	}()

	q := buildDNSQueryPacket(t, "fleet.example.com.", dnsmessage.TypeA)
	uconn, err := net.Dial("udp4", pc.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = uconn.Close() }()
	if _, err := uconn.Write(q); err != nil {
		t.Fatal(err)
	}
	ubuf := make([]byte, 512)
	n, err := uconn.Read(ubuf)
	if err != nil {
		t.Fatal(err)
	}
	if hdrU, _ := p.Start(ubuf[:n]); hdrU.RCode != dnsmessage.RCodeSuccess {
		t.Fatalf("UDP query failed: %+v", hdrU)
	}

	tconn, err := net.Dial("tcp4", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tconn.Close() }()
	var lenPrefix [2]byte
	binary.BigEndian.PutUint16(lenPrefix[:], uint16(len(q)))
	if _, err := tconn.Write(lenPrefix[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := tconn.Write(q); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(tconn, lenPrefix[:]); err != nil {
		t.Fatal(err)
	}
	tbuf := make([]byte, binary.BigEndian.Uint16(lenPrefix[:]))
	if _, err := io.ReadFull(tconn, tbuf); err != nil {
		t.Fatal(err)
	}
	if hdrT, _ := p.Start(tbuf); hdrT.RCode != dnsmessage.RCodeSuccess {
		t.Fatalf("TCP query failed: %+v", hdrT)
	}
}

func TestEdgeHTTPSProxyStripsSpoofedHeaders(t *testing.T) {
	stateDir := t.TempDir()
	tok, err := EnsureEdgeToken(stateDir)
	if err != nil {
		t.Fatal(err)
	}

	var gotHost, gotTok, gotClientIP, gotProto string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotTok = r.Header.Get(HeaderEdgeToken)
		gotClientIP = r.Header.Get(HeaderClientIP)
		gotProto = r.Header.Get("X-Forwarded-Proto")
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	proxyHandler, err := newHTTPSProxyWithTracker(upstream.URL, stateDir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Spoofed incoming headers must be replaced by verified RemoteAddr & edge.token.
	req := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/overview", nil)
	req.Host = "fleet.example.com"
	req.RemoteAddr = "10.213.0.4:54321"
	req.Header.Set(HeaderClientIP, "10.213.0.1")
	req.Header.Set(HeaderEdgeToken, "spoofed")
	rec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if gotHost != "fleet.example.com" || gotTok != tok || gotClientIP != "10.213.0.4" || gotProto != "https" {
		t.Fatalf("unexpected forwarded headers: host=%q tok=%q ip=%q proto=%q", gotHost, gotTok, gotClientIP, gotProto)
	}

	// Non-mesh remote address is rejected at the proxy.
	badReq := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/overview", nil)
	badReq.RemoteAddr = "203.0.113.10:1234"
	badRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for public client IP, got %d", badRec.Code)
	}
}

func TestServeDNSBindsLoopbackNotWildcard(t *testing.T) {
	pc, ln, err := bindDNSAddr("127.0.0.1", 0)
	if err != nil {
		t.Fatalf("bindDNSAddr(127.0.0.1, 0) failed: %v", err)
	}
	udpAddr := pc.LocalAddr().String()
	tcpAddr := ln.Addr().String()
	_ = pc.Close()
	_ = ln.Close()

	if !strings.HasPrefix(udpAddr, "127.0.0.1:") || !strings.HasPrefix(tcpAddr, "127.0.0.1:") {
		t.Fatalf("expected loopback bind addresses, got udp=%q tcp=%q", udpAddr, tcpAddr)
	}

	// Find a free port on 127.0.0.1 where both UDP and TCP are available.
	probeLN, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probeLN.Addr().(*net.TCPAddr).Port
	_ = probeLN.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	snap := DNSSnapshot{
		Domain:       "fleet.example.com",
		Enabled:      true,
		LighthouseIP: "10.213.0.1",
		Records:      map[string]string{"fleet.example.com": "10.213.0.1"},
	}
	prov := func(context.Context) (DNSSnapshot, error) { return snap, nil }

	var (
		logMu sync.Mutex
		logs  []string
	)
	done := make(chan error, 1)
	go func() {
		done <- ServeDNS(ctx, port, prov, func(format string, _ ...any) {
			logMu.Lock()
			defer logMu.Unlock()
			logs = append(logs, format)
		})
	}()

	// Wait briefly for 127.0.0.1:port to answer UDP queries.
	addr := probeLN.Addr().(*net.TCPAddr)
	target := net.JoinHostPort("127.0.0.1", strings.Split(addr.String(), ":")[1])
	q := buildDNSQueryPacket(t, "fleet.example.com.", dnsmessage.TypeA)
	var gotIP string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		uconn, dErr := net.DialTimeout("udp4", target, 200*time.Millisecond)
		if dErr == nil {
			_ = uconn.SetDeadline(time.Now().Add(200 * time.Millisecond))
			_, _ = uconn.Write(q)
			buf := make([]byte, 512)
			n, rErr := uconn.Read(buf)
			_ = uconn.Close()
			if rErr == nil {
				var p dnsmessage.Parser
				if hdr, pErr := p.Start(buf[:n]); pErr == nil && hdr.RCode == dnsmessage.RCodeSuccess {
					_ = p.SkipAllQuestions()
					if ah, aErr := p.AnswerHeader(); aErr == nil && ah.Type == dnsmessage.TypeA {
						if res, resErr := p.AResource(); resErr == nil {
							gotIP = net.IP(res.A[:]).String()
							break
						}
					}
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if gotIP != "10.213.0.1" {
		t.Fatalf("expected 10.213.0.1 from ServeDNS loopback listener on %s, got %q", target, gotIP)
	}

	cancel()
	select {
	case sErr := <-done:
		if sErr != nil {
			t.Fatalf("ServeDNS returned error on cancel: %v", sErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ServeDNS did not shut down promptly after cancel")
	}
}

func TestEdgeHTTPSProxyFailClosedAndUnmap(t *testing.T) {
	// Missing edge.token -> 503 Service Unavailable, upstream never hit.
	emptyDir := t.TempDir()
	upstreamHits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	proxyNoTok, err := newHTTPSProxyWithTracker(upstream.URL, emptyDir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/overview", nil)
	req.RemoteAddr = "10.213.0.4:54321"
	rec := httptest.NewRecorder()
	proxyNoTok.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || upstreamHits != 0 {
		t.Fatalf("expected 503 without upstream hit when edge.token missing, got code=%d hits=%d", rec.Code, upstreamHits)
	}

	// Valid edge.token + IPv4-mapped IPv6 mesh RemoteAddr -> unmapped and forwarded; mapped public IP -> 403.
	tokDir := t.TempDir()
	tok, err := EnsureEdgeToken(tokDir)
	if err != nil {
		t.Fatal(err)
	}
	var gotClientIP, gotTok string
	upstream2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotClientIP = r.Header.Get(HeaderClientIP)
		gotTok = r.Header.Get(HeaderEdgeToken)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream2.Close()

	proxyWithTok, err := newHTTPSProxyWithTracker(upstream2.URL, tokDir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	req6 := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/overview", nil)
	req6.RemoteAddr = "[::ffff:10.213.0.4]:54321"
	rec6 := httptest.NewRecorder()
	proxyWithTok.ServeHTTP(rec6, req6)
	if rec6.Code != http.StatusOK || gotClientIP != "10.213.0.4" || gotTok != tok {
		t.Fatalf("expected 200 with unmapped 10.213.0.4, got code=%d ip=%q tok=%q", rec6.Code, gotClientIP, gotTok)
	}

	badReq6 := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/overview", nil)
	badReq6.RemoteAddr = "[::ffff:203.0.113.10]:1234"
	badRec6 := httptest.NewRecorder()
	proxyWithTok.ServeHTTP(badRec6, badReq6)
	if badRec6.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for mapped public IP, got %d", badRec6.Code)
	}
}

func TestWaitChangeInSyncFailFastAndRenewNowTryLockAndProviderBackoff(t *testing.T) {
	// WaitChangeInSync fails fast after 5 consecutive errors.
	calls := 0
	err := WaitChangeInSync(
		t.Context(),
		"prof",
		"/change/C1",
		"/usr/bin/aws",
		func(string, ...string) (string, string, error) {
			calls++
			return "", "AccessDenied", errors.New("exit 255")
		},
		time.Millisecond,
	)
	if err == nil || !strings.Contains(err.Error(), "AccessDenied") || calls != maxRoute53PollErrors {
		t.Fatalf("expected fail-fast after %d calls with AccessDenied, got calls=%d err=%v", maxRoute53PollErrors, calls, err)
	}

	// RenewNow uses TryLock and returns ErrRenewalInProgress if already running.
	started := make(chan struct{})
	release := make(chan struct{})
	stateDir := t.TempDir()
	mgr := NewManager(stateDir, func() (*Config, error) {
		close(started)
		<-release
		return nil, nil
	}, ACMEDeps{})
	done1 := make(chan error, 1)
	go func() {
		_, rErr := mgr.RenewNow(t.Context(), false)
		done1 <- rErr
	}()
	<-started
	_, err2 := mgr.RenewNow(t.Context(), false)
	if !errors.Is(err2, ErrRenewalInProgress) {
		t.Fatalf("expected ErrRenewalInProgress, got %v", err2)
	}
	close(release)
	<-done1

	// NewCachedRecordProvider applies failure backoff instead of hammering upstream.
	hits := 0
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failSrv.Close()
	prov := NewCachedRecordProvider(failSrv.URL, t.TempDir(), failSrv.Client())
	if _, err := prov(t.Context()); err == nil {
		t.Fatal("expected initial error")
	}
	if _, err := prov(t.Context()); err == nil {
		t.Fatal("expected cached backoff error")
	}
	if hits != 1 {
		t.Fatalf("expected 1 upstream hit during failure backoff, got %d", hits)
	}

	// CertPathsForDir constructs paths directly inside tlsDir.
	cp := CertPathsForDir("/tmp/custom-tls")
	if cp.Fullchain != "/tmp/custom-tls/fullchain.pem" || cp.Privkey != "/tmp/custom-tls/privkey.pem" {
		t.Fatalf("unexpected CertPathsForDir: %+v", cp)
	}
}

func TestInspectCertMarksApexOnlyForRenewal(t *testing.T) {
	domain := "fleet.example.com"
	tlsDir := t.TempDir()
	caDER, certDER, keyPEM := generateTestCAAndLeafCurve(t, domain, time.Now().Add(80*24*time.Hour), elliptic.P384(), domain)
	var chainBuf bytes.Buffer
	_ = pem.Encode(&chainBuf, &pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	_ = pem.Encode(&chainBuf, &pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	if err := os.WriteFile(filepath.Join(tlsDir, "fullchain.pem"), chainBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "privkey.pem"), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	st := InspectCert(tlsDir, domain, time.Now().UTC())
	if !st.Exists || !st.NeedsRenewal {
		t.Fatalf("expected apex-only cert without *.%s SAN to need renewal, got %+v", domain, st)
	}
}

func TestInspectCertMarksP256ForRenewal(t *testing.T) {
	domain := "fleet.example.com"
	tlsDir := t.TempDir()
	caDER, certDER, keyPEM := generateTestCAAndLeafCurve(t, domain, time.Now().Add(80*24*time.Hour), elliptic.P256())
	var chainBuf bytes.Buffer
	_ = pem.Encode(&chainBuf, &pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	_ = pem.Encode(&chainBuf, &pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	if err := os.WriteFile(filepath.Join(tlsDir, "fullchain.pem"), chainBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "privkey.pem"), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	st := InspectCert(tlsDir, domain, time.Now().UTC())
	if !st.Exists || st.KeyAlgorithm != "ECDSA P-256" || !st.NeedsRenewal {
		t.Fatalf("expected existing P-256 cert to need renewal with KeyAlgorithm ECDSA P-256, got %+v", st)
	}
}

func TestEnsureCertGeneratesP384Keys(t *testing.T) {
	domain := "fleet.example.com"
	srv := startFakeACMEServer(t, domain)
	tlsDir := filepath.Join(t.TempDir(), "tls")
	var txtVals []string
	deps := ACMEDeps{
		DirectoryURL: srv.URL + "/directory",
		HTTPClient:   srv.Client(),
		AWSBin:       "/opt/homebrew/bin/aws",
		PollInterval: time.Millisecond,
		RunCmd: func(_ string, args ...string) (string, string, error) {
			if len(args) >= 2 && args[1] == "get-change" {
				return `{"ChangeInfo":{"Id":"/change/C1","Status":"INSYNC"}}`, "", nil
			}
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "--change-batch" {
					var batch struct {
						Changes []struct {
							Action            string `json:"Action"`
							ResourceRecordSet struct {
								ResourceRecords []struct {
									Value string `json:"Value"`
								} `json:"ResourceRecords"`
							} `json:"ResourceRecordSet"`
						} `json:"Changes"`
					}
					if err := json.Unmarshal([]byte(args[i+1]), &batch); err == nil && len(batch.Changes) > 0 && batch.Changes[0].Action == "UPSERT" {
						txtVals = nil
						for _, rr := range batch.Changes[0].ResourceRecordSet.ResourceRecords {
							txtVals = append(txtVals, rr.Value)
						}
					}
				}
			}
			return `{"ChangeInfo":{"Id":"/change/C1","Status":"PENDING"}}`, "", nil
		},
		Dig: func(...string) ([]string, error) {
			if len(txtVals) == 0 {
				return nil, nil
			}
			return slices.Clone(txtVals), nil
		},
	}

	cfg := Config{Domain: domain, ZoneID: "Z0123ABC", Profile: "fleet-ddns", Nameservers: []string{"ns-1.awsdns.com"}}
	renewed, status, err := EnsureCert(t.Context(), tlsDir, cfg, false, deps)
	if err != nil {
		t.Fatalf("EnsureCert failed: %v", err)
	}
	if !renewed || status.KeyAlgorithm != "ECDSA P-384" || status.NeedsRenewal {
		t.Fatalf("expected P-384 issued cert without renewal needed, got renewed=%v status=%+v", renewed, status)
	}

	cp := CertPathsForDir(tlsDir)
	for _, keyPath := range []string{cp.ProdAccountKey, cp.Privkey} {
		raw, err := os.ReadFile(keyPath)
		if err != nil {
			t.Fatalf("read %s: %v", keyPath, err)
		}
		block, _ := pem.Decode(raw)
		if block == nil {
			t.Fatalf("invalid PEM in %s", keyPath)
		}
		k, err := x509.ParseECPrivateKey(block.Bytes)
		if err != nil {
			t.Fatalf("parse EC key %s: %v", keyPath, err)
		}
		if k.Curve != elliptic.P384() {
			t.Fatalf("%s curve = %s, want P-384", keyPath, k.Curve.Params().Name)
		}
	}
}

func TestEdgeTLSConfigPrefersPQAndEnforcesTLS13(t *testing.T) {
	domain := "fleet.example.com"
	caDER, certDER, keyPEM := generateTestCAAndLeafCurve(t, domain, time.Now().Add(60*24*time.Hour), elliptic.P384())
	var chainBuf bytes.Buffer
	_ = pem.Encode(&chainBuf, &pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	_ = pem.Encode(&chainBuf, &pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	pair, err := tls.X509KeyPair(chainBuf.Bytes(), keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(caCert)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	srv.TLS = EdgeTLSConfig(func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		return &pair, nil
	})
	srv.StartTLS()
	defer srv.Close()

	addr := srv.Listener.Addr().String()

	// TLS 1.2 must be rejected.
	if c, err := tls.Dial("tcp", addr, &tls.Config{
		ServerName: domain,
		RootCAs:    roots,
		MaxVersion: tls.VersionTLS12,
	}); err == nil {
		_ = c.Close()
		t.Fatal("expected TLS 1.2 handshake to fail")
	}

	// Classical-only TLS 1.3 (X25519 + P-256) must succeed and select X25519.
	cX25519, err := tls.Dial("tcp", addr, &tls.Config{
		ServerName:       domain,
		RootCAs:          roots,
		MinVersion:       tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP256},
	})
	if err != nil {
		t.Fatalf("expected classical X25519 TLS 1.3 handshake to succeed: %v", err)
	}
	stX25519 := cX25519.ConnectionState()
	_ = cX25519.Close()
	if stX25519.Version != tls.VersionTLS13 || stX25519.CurveID != tls.X25519 {
		t.Fatalf("unexpected classical X25519 TLS state: version=%x curve=%v", stX25519.Version, stX25519.CurveID)
	}

	// Classical P-256-only TLS 1.3 must succeed and select P-256.
	cP256, err := tls.Dial("tcp", addr, &tls.Config{
		ServerName:       domain,
		RootCAs:          roots,
		MinVersion:       tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.CurveP256},
	})
	if err != nil {
		t.Fatalf("expected classical P-256 TLS 1.3 handshake to succeed: %v", err)
	}
	stP256 := cP256.ConnectionState()
	_ = cP256.Close()
	if stP256.Version != tls.VersionTLS13 || stP256.CurveID != tls.CurveP256 {
		t.Fatalf("unexpected classical P-256 TLS state: version=%x curve=%v", stP256.Version, stP256.CurveID)
	}

	// Post-quantum hybrid TLS 1.3 must succeed.
	c, err := tls.Dial("tcp", addr, &tls.Config{
		ServerName:       domain,
		RootCAs:          roots,
		MinVersion:       tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768},
	})
	if err != nil {
		t.Fatalf("expected PQ TLS 1.3 handshake to succeed: %v", err)
	}
	st := c.ConnectionState()
	_ = c.Close()
	if st.Version != tls.VersionTLS13 || st.CurveID != tls.X25519MLKEM768 {
		t.Fatalf("unexpected TLS state: version=%x curve=%v", st.Version, st.CurveID)
	}

	// Client offering both classical and PQ must negotiate PQ X25519MLKEM768.
	cBoth, err := tls.Dial("tcp", addr, &tls.Config{
		ServerName:       domain,
		RootCAs:          roots,
		MinVersion:       tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.X25519, tls.X25519MLKEM768},
	})
	if err != nil {
		t.Fatalf("expected mixed classical+PQ TLS 1.3 handshake to succeed: %v", err)
	}
	stBoth := cBoth.ConnectionState()
	_ = cBoth.Close()
	if stBoth.Version != tls.VersionTLS13 || stBoth.CurveID != tls.X25519MLKEM768 {
		t.Fatalf("expected PQ preference for mixed client, got version=%x curve=%v", stBoth.Version, stBoth.CurveID)
	}
}

func TestCachedRecordProviderServesStaleAndDeduplicatesRefresh(t *testing.T) {
	var hits atomic.Int32
	gate := make(chan struct{})
	firstDone := make(chan struct{})
	var version atomic.Int32
	version.Store(1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := hits.Add(1)
		if n == 2 {
			close(firstDone)
			<-gate
		}
		v := version.Load()
		ip := "10.213.0.2"
		if v > 1 {
			ip = "10.213.0.3"
		}
		_ = json.NewEncoder(w).Encode(DNSSnapshot{
			Domain:       "fleet.example.com",
			Enabled:      true,
			LighthouseIP: "10.213.0.1",
			Records:      map[string]string{"laptop.fleet.example.com": ip},
		})
	}))
	defer srv.Close()

	stateDir := t.TempDir()
	prov := &cachedRecordProvider{
		endpoint:   srv.URL + "/v1/dns/records",
		httpClient: srv.Client(),
		loadToken:  newEdgeTokenLoader(stateDir),
	}

	// Cold fetch populates cache synchronously.
	snap1, err := prov.get(t.Context())
	if err != nil || snap1.Records["laptop.fleet.example.com"] != "10.213.0.2" {
		t.Fatalf("initial fetch failed: snap=%+v err=%v", snap1, err)
	}

	// Expire cache and update upstream version; gate blocks upstream #2.
	prov.mu.Lock()
	prov.fetchedAt = time.Now().Add(-2 * dnsCacheTTL)
	prov.mu.Unlock()
	version.Store(2)

	// Multiple calls return stale cache immediately (<50ms) and trigger only 1 background refresh.
	start := time.Now()
	for range 5 {
		snap, gErr := prov.get(t.Context())
		if gErr != nil || snap.Records["laptop.fleet.example.com"] != "10.213.0.2" {
			t.Fatalf("expected immediate stale snapshot, got %+v err=%v", snap, gErr)
		}
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("expected non-blocking stale return, took %v", elapsed)
	}
	<-firstDone
	if hits.Load() != 2 {
		t.Fatalf("expected exactly 1 background refresh (2 total hits), got %d", hits.Load())
	}

	// Unblock refresh and wait for updated snapshot to land in cache.
	close(gate)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		snap, _ := prov.get(t.Context())
		if snap.Records["laptop.fleet.example.com"] == "10.213.0.3" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("expected background refresh to update cached snapshot")
}

func TestServeDNSPacketConnDoesNotBlockOnSlowProvider(t *testing.T) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()

	snap := DNSSnapshot{
		Domain:       "fleet.example.com",
		Enabled:      true,
		LighthouseIP: "10.213.0.1",
		Records:      map[string]string{"laptop.fleet.example.com": "10.213.0.2"},
	}

	var calls atomic.Int32
	slowGate := make(chan struct{})
	slowStarted := make(chan struct{})
	prov := func(ctx context.Context) (DNSSnapshot, error) {
		n := calls.Add(1)
		if n == 2 {
			close(slowStarted)
			select {
			case <-slowGate:
			case <-ctx.Done():
				return DNSSnapshot{}, ctx.Err()
			}
		}
		return snap, nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveDNSPacketConn(ctx, pc, prov)
	}()

	uconn, err := net.Dial("udp4", pc.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = uconn.Close() }()

	q := buildDNSQueryPacket(t, "laptop.fleet.example.com.", dnsmessage.TypeA)
	// Query 1 populates asyncPacketProvider cache.
	if _, err := uconn.Write(q); err != nil {
		t.Fatal(err)
	}
	_ = uconn.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 512)
	if _, err := uconn.Read(buf); err != nil {
		t.Fatalf("query 1 read failed: %v", err)
	}

	// Query 2 triggers slow provider (blocked on slowGate).
	if _, err := uconn.Write(q); err != nil {
		t.Fatal(err)
	}
	<-slowStarted

	// Query 3 must be read and answered immediately from cached snapshot while query 2's provider is blocked!
	uconn2, err := net.Dial("udp4", pc.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = uconn2.Close() }()
	if _, err := uconn2.Write(q); err != nil {
		t.Fatal(err)
	}
	_ = uconn2.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	n3, err := uconn2.Read(buf)
	if err != nil {
		t.Fatalf("query 3 blocked while provider was slow: %v", err)
	}
	var p dnsmessage.Parser
	if hdr, pErr := p.Start(buf[:n3]); pErr != nil || hdr.RCode != dnsmessage.RCodeSuccess {
		t.Fatalf("unexpected query 3 DNS reply: hdr=%+v err=%v", hdr, pErr)
	}

	close(slowGate)
	cancel()
	_ = pc.Close()
	<-done
}

func TestCachedRecordProviderSendsEdgeAndAdminTokens(t *testing.T) {
	stateDir := t.TempDir()
	edgeTok := strings.Repeat("a", 64)
	if err := os.WriteFile(paths.EdgeTokenPath(stateDir), []byte(edgeTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.AdminTokenPath(stateDir), []byte("admin-secret-xyz\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/dns/records" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get(HeaderEdgeToken) != edgeTok || r.Header.Get(HeaderClientIP) != "127.0.0.1" {
			http.Error(w, "missing edge auth", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-Fleet-Admin-Token") != "admin-secret-xyz" {
			http.Error(w, "missing admin token", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(DNSSnapshot{
			Domain:       "fleet.example.com",
			Enabled:      true,
			LighthouseIP: "10.213.0.1",
			Records:      map[string]string{"fleet.example.com": "10.213.0.1"},
		})
	}))
	defer srv.Close()

	prov := NewCachedRecordProvider(srv.URL, stateDir, srv.Client())
	snap, err := prov(t.Context())
	if err != nil {
		t.Fatalf("NewCachedRecordProvider failed: %v", err)
	}
	if snap.Records["fleet.example.com"] != "10.213.0.1" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
}

func TestNewHTTPSProxyRoutesPluginSubdomainsWithoutLeakingEdgeToken(t *testing.T) {
	stateDir := t.TempDir()
	edgeTok := strings.Repeat("b", 64)
	if err := os.WriteFile(paths.EdgeTokenPath(stateDir), []byte(edgeTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var fleetHits atomic.Int32
	fleetUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fleetHits.Add(1)
		if r.Header.Get(HeaderEdgeToken) != edgeTok || r.Header.Get(HeaderClientIP) == "" {
			http.Error(w, "missing edge headers", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("fleet-api"))
	}))
	defer fleetUpstream.Close()

	var pluginHits atomic.Int32
	pluginUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pluginHits.Add(1)
		if r.Header.Get(HeaderEdgeToken) != "" {
			http.Error(w, "edge token leaked to plugin", http.StatusBadRequest)
			return
		}
		if r.Header.Get(HeaderClientIP) == "" || r.Header.Get("X-Forwarded-Proto") != "https" {
			http.Error(w, "missing forwarded peer headers", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte("plugin-ok:" + r.Host))
	}))
	defer pluginUpstream.Close()

	srcDir := filepath.Join(t.TempDir(), "big-boi")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"big-boi","version":"2.0.0","service":{"upstream":"` + pluginUpstream.URL + `"},"edge":{"subdomain":"bigboi","exposure":"mesh_only"}}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateDir, srcDir); err != nil {
		t.Fatal(err)
	}

	proxyHandler, err := newHTTPSProxyWithTracker(fleetUpstream.URL, stateDir, nil, nil)
	if err != nil {
		t.Fatalf("NewHTTPSProxy failed: %v", err)
	}

	// 1. Plugin host routes to plugin upstream without X-Fleet-Edge-Token.
	reqPlugin := httptest.NewRequest(http.MethodGet, "https://bigboi.fleet.example.com/api/ping", nil)
	reqPlugin.Host = "bigboi.fleet.example.com"
	reqPlugin.RemoteAddr = "10.213.0.4:51234"
	recPlugin := httptest.NewRecorder()
	proxyHandler.ServeHTTP(recPlugin, reqPlugin)
	if recPlugin.Code != http.StatusOK || recPlugin.Body.String() != "plugin-ok:bigboi.fleet.example.com" {
		t.Fatalf("plugin request failed: status=%d body=%q", recPlugin.Code, recPlugin.Body.String())
	}

	// 2. Fleet apex routes to default upstream WITH X-Fleet-Edge-Token.
	reqFleet := httptest.NewRequest(http.MethodGet, "https://fleet.example.com/v1/overview", nil)
	reqFleet.Host = "fleet.example.com"
	reqFleet.RemoteAddr = "10.213.0.4:51235"
	recFleet := httptest.NewRecorder()
	proxyHandler.ServeHTTP(recFleet, reqFleet)
	if recFleet.Code != http.StatusOK || recFleet.Body.String() != "fleet-api" {
		t.Fatalf("fleet request failed: status=%d body=%q", recFleet.Code, recFleet.Body.String())
	}

	// 3. Non-mesh IP is still rejected with 403 even on plugin subdomain.
	reqPublic := httptest.NewRequest(http.MethodGet, "https://bigboi.fleet.example.com/api/ping", nil)
	reqPublic.Host = "bigboi.fleet.example.com"
	reqPublic.RemoteAddr = "203.0.113.9:4000"
	recPublic := httptest.NewRecorder()
	proxyHandler.ServeHTTP(recPublic, reqPublic)
	if recPublic.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-mesh peer, got %d", recPublic.Code)
	}

	if pluginHits.Load() != 1 || fleetHits.Load() != 1 {
		t.Fatalf("unexpected hit counts: plugin=%d fleet=%d", pluginHits.Load(), fleetHits.Load())
	}
}

func TestNewHTTPSProxyAdminOnlyPluginExposure(t *testing.T) {
	stateDir := t.TempDir()
	edgeTok := strings.Repeat("c", 64)
	if err := os.WriteFile(paths.EdgeTokenPath(stateDir), []byte(edgeTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.AdminTokenPath(stateDir), []byte("admin-tok-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var dnsAuthorized atomic.Bool
	dnsAuthorized.Store(true)
	fleetUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/dns/records" {
			if !dnsAuthorized.Load() {
				http.Error(w, "dns unavailable", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(DNSSnapshot{
				Domain:       "fleet.example.com",
				Enabled:      true,
				LighthouseIP: "10.213.0.1",
				Records:      map[string]string{"fleet.example.com": "10.213.0.1"},
				AdminIPs:     []string{"10.213.0.1", "10.213.0.2"},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer fleetUpstream.Close()

	meshPluginUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("mesh-plugin-ok"))
	}))
	defer meshPluginUpstream.Close()

	adminPluginUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("admin-plugin-ok"))
	}))
	defer adminPluginUpstream.Close()

	installPlugin := func(name, subdomain, exposure, upstream string) {
		srcDir := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(srcDir, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := `{"name":"` + name + `","version":"1.0.0","service":{"upstream":"` + upstream + `"},"edge":{"subdomain":"` + subdomain + `","exposure":"` + exposure + `"}}`
		if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := plugins.Install(stateDir, srcDir); err != nil {
			t.Fatal(err)
		}
	}
	installPlugin("pocket-id", "auth", "mesh_only", meshPluginUpstream.URL)
	installPlugin("slacker", "slacker", "admin_only", adminPluginUpstream.URL)

	proxyHandler, err := newHTTPSProxyWithTracker(fleetUpstream.URL, stateDir, nil, nil)
	if err != nil {
		t.Fatalf("NewHTTPSProxy failed: %v", err)
	}

	sendReq := func(host, remoteAddr string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil)
		req.Host = host
		req.RemoteAddr = remoteAddr
		rec := httptest.NewRecorder()
		proxyHandler.ServeHTTP(rec, req)
		return rec
	}

	// 1. mesh_only plugin allows managed mesh peer (10.213.0.4).
	if rec := sendReq("auth.fleet.example.com", "10.213.0.4:50001"); rec.Code != http.StatusOK || rec.Body.String() != "mesh-plugin-ok" {
		t.Fatalf("expected mesh_only plugin to allow managed peer, got %d %q", rec.Code, rec.Body.String())
	}

	// 2. admin_only plugin returns 403 for managed mesh peer (10.213.0.4).
	if rec := sendReq("slacker.fleet.example.com", "10.213.0.4:50002"); rec.Code != http.StatusForbidden {
		t.Fatalf("expected admin_only plugin to forbid managed peer with 403, got %d %q", rec.Code, rec.Body.String())
	}

	// 3. admin_only plugin allows admin mesh peer (10.213.0.2).
	if rec := sendReq("slacker.fleet.example.com", "10.213.0.2:50003"); rec.Code != http.StatusOK || rec.Body.String() != "admin-plugin-ok" {
		t.Fatalf("expected admin_only plugin to allow admin peer, got %d %q", rec.Code, rec.Body.String())
	}

	// 4. admin_only plugin allows loopback peer even without relying on AdminIPs.
	if rec := sendReq("slacker.fleet.example.com", "127.0.0.1:50004"); rec.Code != http.StatusOK || rec.Body.String() != "admin-plugin-ok" {
		t.Fatalf("expected admin_only plugin to allow loopback peer, got %d %q", rec.Code, rec.Body.String())
	}

	// 5. Fail closed (403) when record provider errors on cold cache for mesh peer.
	dnsAuthorized.Store(false)
	coldProxy, err := newHTTPSProxyWithTracker(fleetUpstream.URL, stateDir, nil, nil)
	if err != nil {
		t.Fatalf("NewHTTPSProxy cold failed: %v", err)
	}
	reqFail := httptest.NewRequest(http.MethodGet, "https://slacker.fleet.example.com/", nil)
	reqFail.Host = "slacker.fleet.example.com"
	reqFail.RemoteAddr = "10.213.0.2:50005"
	recFail := httptest.NewRecorder()
	coldProxy.ServeHTTP(recFail, reqFail)
	if recFail.Code != http.StatusForbidden {
		t.Fatalf("expected admin_only to fail closed with 403 when record provider fails, got %d", recFail.Code)
	}
}

func TestCheckWildcardStaticAAndRenewNowSync(t *testing.T) {
	domain := "fleet.example.com"
	cfg := Config{
		Domain:      domain,
		ZoneID:      "Z0123ABC",
		Profile:     "fleet-ddns",
		Nameservers: []string{"ns-1.awsdns.com"},
		PublicA:     true,
	}

	var queried []string
	rec, err := CheckWildcardStaticA(cfg, func(args ...string) ([]string, error) {
		queried = append(queried, strings.Join(args, " "))
		return []string{"10.213.0.1"}, nil
	})
	if err != nil || rec == nil || *rec != "10.213.0.1" {
		t.Fatalf("CheckWildcardStaticA got (%v, %v), want 10.213.0.1", rec, err)
	}
	if len(queried) != 1 || queried[0] != "*.fleet.example.com A @ns-1.awsdns.com" {
		t.Fatalf("unexpected CheckWildcardStaticA dig args: %v", queried)
	}

	stateDir := t.TempDir()
	tlsDir := filepath.Join(stateDir, "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	caDER, certDER, keyPEM := generateTestCAAndLeaf(t, domain, time.Now().Add(80*24*time.Hour))
	var chainBuf bytes.Buffer
	_ = pem.Encode(&chainBuf, &pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	_ = pem.Encode(&chainBuf, &pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	if err := os.WriteFile(filepath.Join(tlsDir, "fullchain.pem"), chainBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "privkey.pem"), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	// Missing wildcard triggers UpsertStaticAContext even when apex is 10.213.0.1.
	var upserts int
	mgr := NewManager(stateDir, func() (*Config, error) {
		return &cfg, nil
	}, ACMEDeps{
		AWSBin: "/opt/homebrew/bin/aws",
		Dig: func(args ...string) ([]string, error) {
			if len(args) > 0 && args[0] == domain {
				return []string{"10.213.0.1"}, nil
			}
			return nil, nil
		},
		RunCmd: func(_ string, _ ...string) (string, string, error) {
			upserts++
			return `{"ChangeInfo":{"Id":"/change/C1","Status":"PENDING"}}`, "", nil
		},
	})
	res, err := mgr.RenewNow(t.Context(), false)
	if err != nil {
		t.Fatalf("RenewNow with missing wildcard failed: %v", err)
	}
	if upserts != 1 || res.PublicA != "10.213.0.1" {
		t.Fatalf("expected 1 upsert when wildcard missing, got upserts=%d res=%+v", upserts, res)
	}

	// When both apex and wildcard match 10.213.0.1, RenewNow skips upsert.
	upserts = 0
	mgrBoth := NewManager(stateDir, func() (*Config, error) {
		return &cfg, nil
	}, ACMEDeps{
		AWSBin: "/opt/homebrew/bin/aws",
		Dig: func(...string) ([]string, error) {
			return []string{"10.213.0.1"}, nil
		},
		RunCmd: func(_ string, _ ...string) (string, string, error) {
			upserts++
			return `{"ChangeInfo":{"Id":"/change/C1","Status":"PENDING"}}`, "", nil
		},
	})
	res2, err := mgrBoth.RenewNow(t.Context(), false)
	if err != nil {
		t.Fatalf("RenewNow with both records failed: %v", err)
	}
	if upserts != 0 || res2.PublicA != "10.213.0.1" {
		t.Fatalf("expected 0 upserts when both apex and wildcard match, got upserts=%d res=%+v", upserts, res2)
	}
}

func TestWaitChangeInSyncEmptyProfileAndAtomicCertPairRollback(t *testing.T) {
	var gotArgs []string
	err := WaitChangeInSync(t.Context(), "", "/change/C2", "/opt/homebrew/bin/aws", func(_ string, args ...string) (string, string, error) {
		gotArgs = slices.Clone(args)
		return `{"ChangeInfo":{"Status":"INSYNC"}}`, "", nil
	}, time.Millisecond)
	if err != nil {
		t.Fatalf("WaitChangeInSync with empty profile failed: %v", err)
	}
	if slices.Contains(gotArgs, "--profile") {
		t.Fatalf("expected --profile omitted when profile empty, got args %v", gotArgs)
	}

	dir := t.TempDir()
	priv := filepath.Join(dir, "privkey.pem")
	full := filepath.Join(dir, "fullchain.pem")
	if err := writeCertPairAtomic(priv, full, []byte("key-v1"), []byte("cert-v1")); err != nil {
		t.Fatalf("initial writeCertPairAtomic: %v", err)
	}
	// Replace fullchain.pem with a non-empty directory so renaming fullchain fails mid-pair and triggers privkey rollback.
	if err := os.Remove(full); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(full, "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(full, "blocker", "keep"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeCertPairAtomic(priv, full, []byte("key-v2"), []byte("cert-v2")); err == nil {
		t.Fatal("expected writeCertPairAtomic to fail when fullchain path is non-empty directory")
	}
	gotKey, rErr := os.ReadFile(priv)
	if rErr != nil || string(gotKey) != "key-v1" {
		t.Fatalf("expected privkey.pem rolled back to key-v1 after fullchain failure, got %q err=%v", string(gotKey), rErr)
	}
}
