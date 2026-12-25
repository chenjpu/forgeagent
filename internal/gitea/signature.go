package gitea

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// VerifySignature validates a Gitea webhook HMAC-SHA256 signature over the
// exact raw request body. Gitea sends the hex digest in X-Gitea-Signature.
// GitHub-style "sha256=<hex>" (X-Hub-Signature-256) is also accepted.
func VerifySignature(secret string, body []byte, signature string) bool {
	if secret == "" {
		return false
	}
	sig := strings.TrimSpace(signature)
	sig = strings.TrimPrefix(sig, "sha256=")
	got, err := hex.DecodeString(sig)
	if err != nil || len(got) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// Sign returns the lowercase hex HMAC-SHA256 used by Gitea webhooks. It is
// exported for tests and local tooling.
func Sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}
