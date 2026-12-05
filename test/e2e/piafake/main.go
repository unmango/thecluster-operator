// Command piafake answers the PIA API calls the WireGuard config generator
// makes, so the e2e suite never reaches the real, rate-limited API.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"flag"
	"log"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	token  = "piafake-token"
	wgHost = "piafake-wg"
)

var hosts = []string{"www.privateinternetaccess.com", "serverlist.piaservers.net", wgHost}

func main() {
	certs := flag.String("certs", "", "write a CA and a serving certificate to this directory, then exit")
	flag.Parse()
	if *certs != "" {
		if err := writeCerts(*certs); err != nil {
			log.Fatal(err)
		}
		return
	}

	// Kubernetes sets it because the Service exists before the pod.
	serverIP := os.Getenv("PIAFAKE_SERVICE_HOST")
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/client/v2/token", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("username") != os.Getenv("PIA_USER") || r.FormValue("password") != os.Getenv("PIA_PASS") {
			http.Error(w, "bad credentials", http.StatusUnauthorized)
			return
		}
		writeJSON(w, map[string]string{"token": token})
	})
	mux.HandleFunc("GET /vpninfo/servers/v6", func(w http.ResponseWriter, _ *http.Request) {
		server := []map[string]string{{"ip": serverIP, "cn": wgHost}}
		writeJSON(w, map[string]any{
			"regions": []map[string]any{{
				"id": "piafake", "name": "piafake", "geo": false, "port_forward": false,
				"servers": map[string]any{"meta": server, "wg": server},
			}},
			// The generator treats a list under 1000 bytes as a failed download.
			"padding": strings.Repeat("x", 1000),
		})
	})
	mux.HandleFunc("GET /addKey", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("pt") != token || r.FormValue("pubkey") == "" {
			http.Error(w, "bad token or key", http.StatusUnauthorized)
			return
		}
		// The generator exits once it writes the config, and the e2e spec has to
		// see its container ready first, as it does against the real API.
		time.Sleep(5 * time.Second)
		key := make([]byte, 32)
		_, _ = rand.Read(key)
		writeJSON(w, map[string]any{
			"status": "OK", "server_key": base64.StdEncoding.EncodeToString(key), "server_port": 1337,
			"server_ip": serverIP, "server_vip": "10.0.0.1", "peer_ip": "10.0.0.2", "dns_servers": []string{"10.0.0.1"},
		})
	})

	errs := make(chan error)
	for _, addr := range []string{":443", ":1337"} {
		go func() { errs <- http.ListenAndServeTLS(addr, "/piafake/tls.crt", "/piafake/tls.key", mux) }()
	}
	log.Fatal(<-errs)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeCerts(dir string) error {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "piafake CA"},
		NotBefore:    time.Now().Add(-time.Hour),
		// Docker caches the layer that mints these.
		NotAfter:              time.Now().AddDate(10, 0, 0),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: wgHost},
		DNSNames:     hosts,
		NotBefore:    ca.NotBefore,
		NotAfter:     ca.NotAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	for name, block := range map[string]*pem.Block{
		"ca.crt":  {Type: "CERTIFICATE", Bytes: caDER},
		"tls.crt": {Type: "CERTIFICATE", Bytes: leafDER},
		"tls.key": {Type: "EC PRIVATE KEY", Bytes: keyDER},
	} {
		if err := os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(block), 0o644); err != nil {
			return err
		}
	}
	return nil
}
