package hook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
)

func senderHeader(method, key, body string, at time.Time) http.Header {
	h := http.Header{}
	mac := hmac.New(sha256.New, []byte(key))
	switch method {
	case "standard":
		stamp := strconv.FormatInt(at.Unix(), 10)
		h.Set("Webhook-Id", "evt")
		h.Set("Webhook-Timestamp", stamp)
		mac.Write([]byte("evt." + stamp + "." + body))
		h.Set("Webhook-Signature", "v2,invalid v1,invalid v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	case "github":
		mac.Write([]byte(body))
		h.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		h.Set("X-GitHub-Delivery", "evt")
	}
	return h
}

func TestHookProof(t *testing.T) {
	t.Parallel()
	now := time.Now()
	body := "{ \"a\": 1 }\n"
	raw := node.NewKey()
	for _, method := range []string{"standard", "github", "url"} {
		h := senderHeader(method, raw, body, now)
		key, token := raw, ""
		if method == "standard" {
			key = base64.StdEncoding.EncodeToString([]byte(raw))
		}
		if method == "url" {
			token = key
		}
		s := Secret{Current: key}
		if !proof(method, s, token, h, []byte(body), now) {
			t.Fatal(method, "current key")
		}
		if method == "standard" {
			s.Current = "whsec_" + key
			for _, sec := range []int{-301, -300, 0, 300, 301} {
				stamp := now.Add(time.Duration(sec) * time.Second)
				got := proof(method, s, "", senderHeader(method, raw, body, stamp), []byte(body), now)
				if got != (sec >= -300 && sec <= 300) {
					t.Fatal("timestamp", sec)
				}
			}
			other := h.Clone()
			other.Set("Webhook-Id", "other")
			if proof(method, s, "", other, []byte(body), now) {
				t.Fatal("changed id")
			}
		}
		if method != "url" && proof(method, s, "", h, []byte(body[:len(body)-1]), now) {
			t.Fatal(method, "changed bytes")
		}
		end := now.Add(time.Second)
		s = Secret{Current: node.NewKey(), Old: []Old{{node.NewKey(), now.Add(time.Hour)}, {key, end}}}
		if !proof(method, s, token, h, []byte(body), now) || proof(method, s, token, h, []byte(body), end) || proof(method, s, token, h, []byte(body), end.Add(time.Second)) {
			t.Fatal(method, "rotation")
		}
	}

	// Only approved headers may reach the command.
	h := http.Header{}
	for _, k := range []string{"Host", "Cookie", "Set-Cookie", "Proxy-Authorization", "Proxy-Connection", "Forwarded", "X-Forwarded-Host", "X-Real-IP", "X_Lynk_Site", "X-Lynk-Site", "X-Lynk", "Tailscale-User-Login", "CF-Connecting-IP", "CF-Ray", "Keep-Alive", "Te", "Upgrade", "Transfer-Encoding", "Trailer", "X-A", "X-B", "X-C", "X-Hub-Signature-256", "Stripe-Signature", "Authorization", "Webhook-Signature", "X-GitHub-Event"} {
		h.Add(k, "test")
	}
	h.Add("Connection", "X-A, x-b")
	h.Add("Connection", "X-C")
	for _, via := range []string{"standard", "github", "url"} {
		got := approvedHeader(h, via)
		want := 1
		if via == "url" {
			want = 5
		}
		if len(got) != want || got["x-github-event"] != "test" || (got["authorization"] == "test") != (via == "url") || (got["stripe-signature"] == "test") != (via == "url") {
			t.Fatal("unsafe headers for", via)
		}
	}
}
