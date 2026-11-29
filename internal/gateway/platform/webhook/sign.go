package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const signatureAlgorithm = "sha256"

// signature computes HMAC-SHA256 over "timestamp\nrequestURI\nbody". Binding
// the request URI prevents a valid signature from being replayed against a
// different route or query string.
func signature(secret []byte, timestamp, requestURI string, body []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestamp))
	mac.Write([]byte("\n"))
	mac.Write([]byte(requestURI))
	mac.Write([]byte("\n"))
	mac.Write(body)
	return mac.Sum(nil)
}

func encodeSignature(raw []byte) string {
	return signatureAlgorithm + "=" + hex.EncodeToString(raw)
}

func decodeSignature(value string) ([]byte, bool) {
	algorithm, encoded, ok := strings.Cut(strings.TrimSpace(value), "=")
	if !ok || !strings.EqualFold(strings.TrimSpace(algorithm), signatureAlgorithm) {
		return nil, false
	}
	raw, err := hex.DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(raw) != sha256.Size {
		return nil, false
	}
	return raw, true
}
