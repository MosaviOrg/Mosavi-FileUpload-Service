package encrypt

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

func GenerateLinkHash(fileHash, pubkey, signingKey string) string {
	h := hmac.New(sha256.New, []byte(signingKey))
	h.Write([]byte(fileHash + pubkey))
	return hex.EncodeToString(h.Sum(nil))
}
