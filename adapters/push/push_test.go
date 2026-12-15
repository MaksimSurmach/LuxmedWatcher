package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	webpush "github.com/marknefedov/go-webpush/v2"
)

type provider struct {
	t      *testing.T
	status int
}

func (f provider) Do(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") || r.Header.Get("Content-Encoding") != "aes128gcm" || strings.Contains(string(b), "update") || len(b) < 100 {
		f.t.Fatal("invalid encrypted push payload")
	}
	return &http.Response{StatusCode: f.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
}
func TestPushRoundTrip(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	pub, _ := key.PublicKey.ECDH()
	raw := fmt.Sprintf(`{"endpoint":"https://fcm.googleapis.com/fcm/send/browser","keys":{"p256dh":%q,"auth":%q}}`, base64.RawURLEncoding.EncodeToString(pub.Bytes()), base64.RawURLEncoding.EncodeToString(make([]byte, 16)))
	expired := false
	s, e := New(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), "tester@example.org", func(context.Context, delivery.Destination) (Subscription, error) {
		return Subscription{Raw: raw, OnGone: func(context.Context) { expired = true }}, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	resolve := s.subscription
	s.subscription = func(context.Context, delivery.Destination) (Subscription, error) {
		return Subscription{}, context.DeadlineExceeded
	}
	if got := s.Deliver(t.Context(), delivery.Destination{}, delivery.Message{}); got.Outcome != delivery.ProvenUnsent {
		t.Fatal("failed lookup must be safe to retry")
	}
	s.subscription = resolve
	for status, outcome := range map[int]delivery.Outcome{201: delivery.Accepted, 410: delivery.Rejected, 401: delivery.Rejected, 429: delivery.ProvenUnsent, 500: delivery.Unknown} {
		expired = false
		s.client = webpush.NewClient(webpush.Config{HTTPClient: provider{t, status}})
		if got := s.Deliver(t.Context(), delivery.Destination{}, delivery.Message{}); got.Outcome != outcome {
			t.Fatalf("status %d got %+v", status, got)
		}
		if expired != (status == http.StatusGone) {
			t.Fatalf("status %d expired=%v", status, expired)
		}
	}
}
