package auth

import "testing"

func TestMintAndVerify(t *testing.T) {
	key := []byte("k")
	token := Mint(key, "u000001")
	if user, ok := Verify(key, token); !ok || user != "u000001" {
		t.Fatalf("Verify = %q, %v", user, ok)
	}
	sig := token[len("u000001"):]
	for name, bad := range map[string]string{
		"empty":          "",
		"no signature":   "u000001",
		"empty sig":      "u000001.",
		"another user":   "u000002" + sig,
		"not base64":     "u000001.***",
		"empty user":     sig,
		"wrong key":      Mint([]byte("other"), "u000001"),
		"truncated":      token[:len(token)-4],
		"trailing bytes": token + ".x",
	} {
		if _, ok := Verify(key, bad); ok {
			t.Errorf("%s: token accepted", name)
		}
	}
}
