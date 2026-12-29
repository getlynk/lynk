//go:build linux

package main

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const control = "https://controlplane.tailscale.com"

// device is a machine as the coordination server knows it.
type device struct {
	Key, ID, Name, IP, IP6, LAN string
	Seen                        time.Time
}
type network struct {
	Devices       []device
	HTTPS, Funnel bool
}

const suffix = "tail0test.ts.net"

type authority struct {
	cert *x509.Certificate
	key  crypto.Signer
}

func readAuthority(dir string) (authority, error) {
	pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key"))
	if err != nil {
		return authority{}, err
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	return authority{cert, pair.PrivateKey.(crypto.Signer)}, err
}

// sign gives a key and a certificate in the order of Tailscale's local API.
func (a authority) sign(names ...string) ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	leaf := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: names[0]}, DNSNames: names, NotBefore: time.Now().Add(-48 * time.Hour),
		NotAfter: time.Now().Add(90 * 24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, a.cert, &key.PublicKey, a.key)
	if err != nil {
		return nil, err
	}
	raw, _ := x509.MarshalECPrivateKey(key)
	return append(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: raw}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...), nil
}

const tailscaleInstall = `#!/bin/sh
set -eu
sudo=; [ "$(id -u)" = 0 ] || sudo=sudo
echo "Installing Tailscale"
t=$(mktemp); curl -fsSL https://tailscale.com/standin -o "$t"
$sudo install -m 755 "$t" /usr/bin/tailscale
$sudo install -m 755 "$t" /usr/sbin/tailscaled
rm "$t"
printf '[Unit]\nDescription=Tailscale node agent\nAfter=network-pre.target\n[Service]\nType=notify\nExecStart=/usr/sbin/tailscaled\nRestart=on-failure\n[Install]\nWantedBy=multi-user.target\n' | $sudo tee /etc/systemd/system/tailscaled.service >/dev/null
$sudo systemctl daemon-reload
$sudo systemctl enable --now tailscaled
echo "Installation complete! Log in to start using Tailscale by running:"
echo
echo "$sudo tailscale up"
`

const t3Install = `#!/bin/sh
set -eu
d=$HOME/.t3/runtime/versions/0.1.18
mkdir -p "$d" "$HOME/.local/bin"
curl -fsSL https://t3.codes/standin -o "$d/t3.new"
chmod 755 "$d/t3.new"; mv "$d/t3.new" "$d/t3"
ln -sf "$d/t3" "$HOME/.local/bin/t3"
echo "t3 v0.1.18 is installed"
`

func internet() error {
	ca, err := readAuthority("/ca")
	if err != nil {
		return err
	}
	pair, err := ca.sign("github.com", "tailscale.com", "login.tailscale.com", "controlplane.tailscale.com", "t3.codes")
	if err != nil {
		return err
	}
	cut := strings.Index(string(pair), "-----BEGIN CERTIFICATE")
	cert, err := tls.X509KeyPair(pair[cut:], pair[:cut])
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	self := func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, os.Args[0]) }
	text := func(s string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, s) }
	}
	mux.HandleFunc("tailscale.com/install.sh", text(tailscaleInstall))
	mux.HandleFunc("tailscale.com/standin", self)
	mux.HandleFunc("t3.codes/install.sh", text(t3Install))
	mux.HandleFunc("t3.codes/standin", self)
	mux.HandleFunc("github.com/getlynk/lynk/releases/latest/download/{file}", func(w http.ResponseWriter, r *http.Request) {
		v, _ := os.ReadFile("/releases/latest")
		http.Redirect(w, r, "/getlynk/lynk/releases/download/"+strings.TrimSpace(string(v))+"/"+r.PathValue("file"), 302)
	})
	mux.Handle("github.com/getlynk/lynk/releases/download/", http.StripPrefix("/getlynk/lynk/releases/download/", http.FileServer(http.Dir("/releases"))))
	mux.Handle("github.com/you/", http.FileServer(http.Dir("/releases/repos"))) // repositories, to be cloned only
	coordination(mux, ca)
	return (&http.Server{Addr: ":443", Handler: mux, TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}}}).ListenAndServeTLS("", "")
}

func coordination(mux *http.ServeMux, ca authority) {
	const state = "/state/tailnet.json"
	var mu sync.Mutex
	var net network
	load(state, &net)
	// A device calls this to sign in and then every second.
	mux.HandleFunc("controlplane.tailscale.com/map", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var d device
		if json.NewDecoder(r.Body).Decode(&d) != nil || d.Key == "" {
			http.Error(w, "bad request", 400)
			return
		}
		at := -1
		taken := map[string]bool{}
		for i, x := range net.Devices {
			if x.Key == d.Key {
				at = i
			}
			taken[x.Name] = true
		}
		if at < 0 {
			name := d.Name
			for i := 1; taken[name]; i++ { // as Tailscale does
				name = fmt.Sprintf("%s-%d", d.Name, i)
			}
			n := len(net.Devices) + 11
			net.Devices = append(net.Devices, device{Key: d.Key, ID: fmt.Sprintf("nTEST%dCNTRL", n), Name: name, IP: fmt.Sprintf("100.99.7.%d", n), IP6: fmt.Sprintf("fd7a:115c:a1e0::%x", n)})
			at = len(net.Devices) - 1
		}
		net.Devices[at].LAN, net.Devices[at].Seen = d.LAN, time.Now()
		_ = save(state, net)
		out := net
		out.Devices = append([]device{net.Devices[at]}, net.Devices...) // the first one is the one that asks
		for i := range out.Devices[1:] {
			out.Devices[i+1].Key = ""
		}
		reply(w, out)
	})
	mux.HandleFunc("controlplane.tailscale.com/cert/{name}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		on := net.HTTPS
		mu.Unlock()
		if !on {
			http.Error(w, "your Tailscale account does not support getting TLS certs", 500)
			return
		}
		b, err := ca.sign(r.PathValue("name"))
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		_, _ = w.Write(b)
	})
	// The switch on the admin page.
	mux.HandleFunc("login.tailscale.com/admin/dns/https", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		net.HTTPS = true
		_ = save(state, net)
	})
	mux.HandleFunc("login.tailscale.com/f/funnel", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		net.Funnel = true
		_ = save(state, net)
	})
}
