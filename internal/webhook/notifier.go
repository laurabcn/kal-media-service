// Package webhook tells the Python backend when a media item reaches a final state.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"kal/internal/media"
)

// SignatureHeader carries "sha256=<hex>", an HMAC-SHA256 of the raw body keyed
// with the shared secret. The receiver must verify it before trusting the call.
const SignatureHeader = "X-Kal-Signature"

type Notifier struct {
	url    string
	secret []byte
	client *http.Client
}

// New returns a notifier; with an empty url it does nothing.
func New(url, secret string) *Notifier {
	return &Notifier{url: url, secret: []byte(secret), client: &http.Client{Timeout: 10 * time.Second}}
}

type payload struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	State string `json:"status"`
	Error string `json:"error,omitempty"`
}

func (n *Notifier) Notify(ctx context.Context, m media.Media) error {
	if n.url == "" {
		return nil
	}
	body, err := json.Marshal(payload{ID: m.ID, Kind: string(m.Kind), State: string(m.Status), Error: m.LastError})
	if err != nil {
		return err
	}

	mac := hmac.New(sha256.New, n.secret)
	mac.Write(body)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(SignatureHeader, "sha256="+hex.EncodeToString(mac.Sum(nil)))

	resp, err := n.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook answered %s", resp.Status)
	}
	return nil
}
