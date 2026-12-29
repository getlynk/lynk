package hook

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Do the same work for every name and way in, including a missing second
// key. Decide which proof counts only after checking them all.
func proof(method string, s Secret, token string, header http.Header, body []byte, now time.Time) bool {
	id := header.Get("Webhook-Id")
	stamp := header.Get("Webhook-Timestamp")
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	fresh := err == nil && seconds >= now.Unix()-300 && seconds <= now.Unix()+300
	signatures := strings.Fields(strings.Join(header.Values("Webhook-Signature"), " "))
	github, prefix := strings.CutPrefix(header.Get("X-Hub-Signature-256"), "sha256=")
	digest, err := hex.DecodeString(github)
	githubOK := prefix && err == nil && len(header.Values("X-Hub-Signature-256")) == 1
	got := sha256.Sum256([]byte(token))
	valid := false
	keys := append([]Old{{s.Current, now.Add(time.Second)}}, s.Old...)
	if len(keys) == 1 {
		keys = append(keys, Old{})
	}
	for _, k := range keys {
		key := k.Key
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(key, "whsec_"))
		standard := hmac.New(sha256.New, decoded)
		standard.Write([]byte(id + "." + stamp + "."))
		standard.Write(body)
		want := standard.Sum(nil)
		signed := 0
		for _, sig := range signatures {
			if raw, ok := strings.CutPrefix(sig, "v1,"); ok {
				if b, err := base64.StdEncoding.DecodeString(raw); err == nil {
					signed |= subtle.ConstantTimeCompare(want, b)
				}
			}
		}
		hub := hmac.New(sha256.New, []byte(key))
		hub.Write(body)
		matches := hmac.Equal(hub.Sum(nil), digest)
		urlKey := sha256.Sum256([]byte(key))
		same := hmac.Equal(urlKey[:], got[:])
		if key == "" || !now.Before(k.Until) {
			continue
		}
		switch method {
		case "standard":
			valid = valid || (signed == 1 && err == nil && len(decoded) >= 24 && fresh && id != "" && len(header.Values("Webhook-Id")) == 1 && len(header.Values("Webhook-Timestamp")) == 1)
		case "github":
			valid = valid || (matches && githubOK)
		case "url":
			valid = valid || same
		}
	}
	return valid
}

// A header is data for the command, never part of the request to the
// daemon. Restrict spelling too: dashes become underscores in HOOK_*.
func approvedHeader(header http.Header, verify string) map[string]string {
	skip := map[string]bool{
		"host": true, "cookie": true, "cookie2": true, "set-cookie": true, "set-cookie2": true,
		"connection": true, "keep-alive": true, "te": true, "trailer": true, "transfer-encoding": true, "upgrade": true,
		"content-length": true, "expect": true, "forwarded": true, "x-real-ip": true, "via": true,
		"proxy": true, "x-forwarded": true, "x-lynk": true, "tailscale": true, "http2-settings": true,
	}
	for k, values := range header {
		if strings.EqualFold(k, "Connection") || strings.EqualFold(k, "Proxy-Connection") {
			for _, line := range values {
				for name := range strings.SplitSeq(line, ",") {
					skip[strings.ToLower(strings.TrimSpace(name))] = true
				}
			}
		}
	}
	out := make(map[string]string)
	for key, values := range header {
		k := strings.ToLower(key)
		if k == "" || skip[k] || strings.Trim(k, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" ||
			strings.HasPrefix(k, "proxy-") || strings.HasPrefix(k, "x-proxy-") || strings.HasPrefix(k, "tailscale-") ||
			strings.HasPrefix(k, "x-tailscale-") || strings.HasPrefix(k, "x-forwarded-") || strings.HasPrefix(k, "cf-") ||
			strings.HasPrefix(k, "x-lynk-") || verify != "url" && (strings.Contains(k, "signature") || strings.Contains(k, "authorization")) {
			continue
		}
		out[k] = strings.Join(values, ", ")
	}
	return out
}
