package encrypt

import "testing"

// GenerateLinkHash is HMAC-SHA256(signingKey, fileHash+pubkey) in hex. Test values are placeholders.
func TestGenerateLinkHash(t *testing.T) {
	const want = "f2e6a1f0830d6a0c207c8e2f9893ea4a3b164623cd80b63f8a55dca58296c07d"

	if got := GenerateLinkHash("47921bbd8e435607", "33e738622b5e4193", "sk-5235f07ed76f"); got != want {
		t.Fatalf("GenerateLinkHash = %s, want %s", got, want)
	}
}
